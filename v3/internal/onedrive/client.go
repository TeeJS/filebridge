package onedrive

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/drive"
)

const defaultBase = "https://graph.microsoft.com/v1.0"

// Client implements drive.Source, so a OneDrive folder is planned, compared, approved
// and downloaded exactly like a Google Drive folder.
type Client struct {
	// HTTP talks to Microsoft and follows its redirects to the download servers.
	HTTP       *http.Client
	Token      func(context.Context) (string, error)
	ForceToken func(context.Context) (string, error)
	BaseURL    string
	Sleep      func(context.Context, time.Duration) error
}

type entry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size *int64 `json:"size"`
	// Present or not is all that matters of these three.
	Folder   *struct{} `json:"folder"`
	Package  *struct{} `json:"package"`
	Deleted  *struct{} `json:"deleted"`
	Modified string    `json:"lastModifiedDateTime"`
	File     *struct {
		Hashes struct {
			QuickXor string `json:"quickXorHash"`
		} `json:"hashes"`
	} `json:"file"`
	FileSystem struct {
		Modified string `json:"lastModifiedDateTime"`
	} `json:"fileSystemInfo"`
	Parent struct {
		DriveID string `json:"driveId"`
	} `json:"parentReference"`
	// Remote is set for someone else's folder that was added to this OneDrive.
	Remote *entry `json:"remoteItem"`
}

const fields = "id,name,size,folder,package,deleted,file,lastModifiedDateTime,fileSystemInfo,parentReference,remoteItem"

// file translates an item. fallback is the drive it was listed in.
func (item entry) file(fallback string) (drive.File, error) {
	name := item.Name
	if item.Remote != nil {
		item = *item.Remote
		fallback = ""
	}
	if name == "" {
		name = item.Name
	}
	holder := item.Parent.DriveID
	if holder == "" {
		holder = fallback
	}
	if !plain(item.ID) || !plain(holder) || name == "" {
		return drive.File{}, errors.New("OneDrive returned incomplete item details")
	}
	out := drive.File{ID: itemID(holder, item.ID), Name: name, MIME: "application/octet-stream", Modified: item.FileSystem.Modified}
	if out.Modified == "" {
		out.Modified = item.Modified
	}
	switch {
	case item.Package != nil:
		out.MIME = drive.OnlineOnlyMIME
	case item.Folder != nil:
		out.MIME = drive.FolderMIME
	case item.File == nil:
		out.MIME = drive.OnlineOnlyMIME
	default:
		if item.Size != nil {
			out.Size = strconv.FormatInt(*item.Size, 10)
		}
		out.QuickXor = item.File.Hashes.QuickXor
	}
	return out, nil
}

func (c *Client) base() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return defaultBase
}

// address is where an item is found in Graph.
func (c *Client) address(id string) (string, error) {
	kind, rest, _ := strings.Cut(id, separator)
	switch kind {
	case "item":
		holder, item, _ := strings.Cut(rest, separator)
		if plain(holder) && plain(item) {
			return c.base() + "/drives/" + url.PathEscape(holder) + "/items/" + url.PathEscape(item), nil
		}
	case "share":
		if len(rest) <= 4000 && plainText(rest) {
			return c.base() + "/shares/" + url.PathEscape(rest) + "/driveItem", nil
		}
	case "path":
		parts := strings.Split(rest, "/")
		for i, part := range parts {
			if part == "" || part == "." || part == ".." {
				return "", errors.New("invalid OneDrive folder path")
			}
			parts[i] = url.PathEscape(part)
		}
		return c.base() + "/me/drive/root:/" + strings.Join(parts, "/") + ":", nil
	}
	return "", errors.New("invalid OneDrive item ID")
}

func (c *Client) Metadata(ctx context.Context, id, _ string) (drive.File, error) {
	target, err := c.address(id)
	if err != nil {
		return drive.File{}, err
	}
	target = strings.TrimSuffix(target, ":")
	response, err := c.get(ctx, target+"?"+url.Values{"$select": {fields}}.Encode(), strings.HasPrefix(id, "share"))
	if err != nil {
		return drive.File{}, err
	}
	defer response.Body.Close()
	var item entry
	if err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&item); err != nil {
		return drive.File{}, errors.New("OneDrive returned unreadable item details")
	}
	if item.Deleted != nil {
		return drive.File{}, &drive.Error{Code: "not_found", Message: "The OneDrive folder was deleted."}
	}
	return item.file("")
}

func (c *Client) Children(ctx context.Context, id, _ string) ([]drive.File, error) {
	target, err := c.address(id)
	if err != nil {
		return nil, err
	}
	holder, _, _ := strings.Cut(strings.TrimPrefix(id, "item"+separator), separator)
	next := target + "/children?" + url.Values{"$select": {fields}, "$top": {"200"}}.Encode()
	all, pages := []drive.File{}, map[string]bool{}
	for next != "" {
		// The address of the next page comes from the reply, and the token goes with it.
		if pages[next] || !strings.HasPrefix(next, c.base()+"/") {
			return nil, errors.New("OneDrive returned an unexpected next page")
		}
		pages[next] = true
		response, err := c.get(ctx, next, false)
		if err != nil {
			return nil, err
		}
		var page struct {
			Items []entry `json:"value"`
			Next  string  `json:"@odata.nextLink"`
		}
		err = json.NewDecoder(io.LimitReader(response.Body, 16<<20)).Decode(&page)
		response.Body.Close()
		if err != nil {
			return nil, errors.New("OneDrive returned an unreadable folder listing")
		}
		for _, item := range page.Items {
			if item.Deleted != nil {
				continue
			}
			file, err := item.file(holder)
			if err != nil {
				return nil, err
			}
			all = append(all, file)
		}
		if len(all) > 100000 {
			return nil, errors.New("OneDrive folder exceeds the 100,000-item planning limit")
		}
		next = page.Next
	}
	return all, nil
}

func (c *Client) Open(ctx context.Context, file drive.File) (io.ReadCloser, error) {
	target, err := c.address(file.ID)
	if err != nil {
		return nil, err
	}
	response, err := c.get(ctx, target+"/content", false)
	if err != nil {
		return nil, err
	}
	return drive.WatchIdle(response.Body, 2*time.Minute), nil
}

// get asks Graph, waits when Microsoft says to, and renews the sign-in once.
func (c *Client) get(ctx context.Context, target string, redeem bool) (*http.Response, error) {
	getToken, renewed := c.Token, false
	for attempt := 0; ; attempt++ {
		token, err := getToken(ctx)
		if err != nil {
			return nil, err
		}
		getToken = c.Token
		if token == "" {
			return nil, &drive.Error{Code: "needs_login", Message: "Connect OneDrive in Accounts."}
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, errors.New("invalid OneDrive request")
		}
		request.Header.Set("Authorization", "Bearer "+token)
		if redeem {
			// Opening a sharing link once is what lets this account read inside it.
			request.Header.Set("Prefer", "redeemSharingLinkIfNecessary")
		}
		response, err := c.HTTP.Do(request)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, &drive.Error{Code: "unavailable", Message: "OneDrive could not be reached."}
		}
		if response.StatusCode == http.StatusOK {
			return response, nil
		}
		wait := response.Header.Get("Retry-After")
		io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		response.Body.Close()
		status := response.StatusCode
		if status == http.StatusUnauthorized && !renewed && c.ForceToken != nil {
			getToken, renewed = c.ForceToken, true
			continue
		}
		if (status == http.StatusTooManyRequests || status >= 500) && attempt < 4 {
			delay := time.Second << attempt
			if seconds, err := strconv.Atoi(wait); err == nil && seconds > 0 {
				delay = time.Duration(seconds) * time.Second
			}
			if delay > 2*time.Minute {
				return nil, &drive.Error{Code: "unavailable", Message: "OneDrive asked for a long pause. Run the job again later.", Status: status}
			}
			sleep := c.Sleep
			if sleep == nil {
				sleep = pause
			}
			if err := sleep(ctx, delay); err != nil {
				return nil, err
			}
			continue
		}
		code, message := "unavailable", "OneDrive returned a service error."
		switch status {
		case http.StatusUnauthorized:
			code, message = "needs_login", "The OneDrive sign-in expired. Reconnect in Accounts."
		case http.StatusForbidden:
			code, message = "forbidden", "OneDrive denied access. The folder may not be shared with the connected account."
		case http.StatusNotFound, http.StatusGone:
			code, message = "not_found", "The OneDrive item is missing or the connected account cannot open it."
		}
		return nil, &drive.Error{Code: code, Message: message, Status: status}
	}
}

func pause(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
