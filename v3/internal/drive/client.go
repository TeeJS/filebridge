// Package drive implements the read-only Google Drive source. It has no timers
// and never writes a destination or deletes a remote object.
package drive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const FolderMIME = "application/vnd.google-apps.folder"
const ShortcutMIME = "application/vnd.google-apps.shortcut"

// OnlineOnlyMIME marks something of another provider that has no file to download, as a
// Google document has none.
const OnlineOnlyMIME = "application/vnd.google-apps.online-only"

type File struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	MIME        string `json:"mimeType"`
	Size        string `json:"size"`
	MD5         string `json:"md5Checksum"`
	SHA256      string `json:"sha256Checksum"`
	QuickXor    string `json:"quickXorHash,omitempty"` // OneDrive's checksum
	Modified    string `json:"modifiedTime"`
	ResourceKey string `json:"resourceKey"`
	Export      string `json:"exportAs,omitempty"` // the type a Google document is saved as
	Trashed     bool   `json:"trashed"`
	Shortcut    struct {
		TargetID          string `json:"targetId"`
		TargetResourceKey string `json:"targetResourceKey"`
	} `json:"shortcutDetails"`
	Capabilities *struct {
		CanDownload bool `json:"canDownload"`
	} `json:"capabilities,omitempty"`
}

func (f File) ByteSize() (*int64, error) {
	if f.Size == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(f.Size, 10, 64)
	if err != nil || n < 0 {
		return nil, errors.New("Drive returned an invalid file size")
	}
	return &n, nil
}
func (f File) ModifiedAt() time.Time {
	value, _ := time.Parse(time.RFC3339Nano, f.Modified)
	return value
}

type Source interface {
	Metadata(context.Context, string, string) (File, error)
	Children(context.Context, string, string) ([]File, error)
	Open(context.Context, File) (io.ReadCloser, error)
}
type Error struct {
	Code, Message string
	Status        int
}

func (e *Error) Error() string { return e.Message }

type Client struct {
	HTTP         *http.Client
	Token        func(context.Context) (string, error)
	BaseURL      string
	Sleep        func(context.Context, time.Duration) error
	ForceToken   func(context.Context) (string, error)
	StallTimeout time.Duration
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

const fields = "id,name,mimeType,size,md5Checksum,sha256Checksum,modifiedTime,resourceKey,trashed,shortcutDetails,capabilities(canDownload)"

func (c *Client) get(ctx context.Context, id, key string, query url.Values) (*http.Response, error) {
	return c.getResource(ctx, id, "", id, key, query)
}
func (c *Client) getResource(ctx context.Context, id, action, resourceID, key string, query url.Values) (*http.Response, error) {
	if id != "" && !idPattern.MatchString(id) {
		return nil, errors.New("invalid Drive item ID")
	}
	if key != "" && !idPattern.MatchString(key) {
		return nil, errors.New("invalid Drive resource key")
	}
	base := c.BaseURL
	if base == "" {
		base = "https://www.googleapis.com/drive/v3/files"
	}
	target := strings.TrimRight(base, "/")
	if id != "" {
		target += "/" + url.PathEscape(id) + action
	}
	target += "?" + query.Encode()
	forceToken, didForce := false, false
	for attempt := 0; attempt < 5; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		getToken := c.Token
		if forceToken && c.ForceToken != nil {
			getToken = c.ForceToken
			forceToken = false
		}
		token, err := getToken(ctx)
		if err != nil {
			return nil, err
		}
		if token == "" {
			return nil, &Error{Code: "needs_login", Message: "Connect Google Drive in Accounts."}
		}
		req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
		if err != nil {
			return nil, errors.New("invalid Drive request")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if key != "" {
			req.Header.Set("X-Goog-Drive-Resource-Keys", resourceID+"/"+key)
		}
		response, err := c.HTTP.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, &Error{Code: "unavailable", Message: "Google Drive could not be reached."}
		}
		if response.StatusCode == 200 {
			return response, nil
		}
		body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		response.Body.Close()
		if response.StatusCode == 401 && !didForce && c.ForceToken != nil {
			forceToken = true
			didForce = true
			continue
		}
		retry := response.StatusCode == 429 || response.StatusCode >= 500
		var payload struct {
			Error struct {
				Errors []struct {
					Reason string `json:"reason"`
				} `json:"errors"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &payload)
		if response.StatusCode == 403 {
			for _, entry := range payload.Error.Errors {
				if entry.Reason == "rateLimitExceeded" || entry.Reason == "userRateLimitExceeded" {
					retry = true
				}
				if entry.Reason == "exportSizeLimitExceeded" {
					return nil, &Error{Code: ExportTooLarge, Message: "Google does not export documents larger than 10 MB. Open this one in Google Drive and download it there.", Status: response.StatusCode}
				}
			}
		}
		if retry && attempt < 4 {
			delay := time.Second * time.Duration(1<<attempt)
			requested := response.Header.Get("Retry-After")
			if seconds, err := strconv.Atoi(requested); err == nil && seconds > 0 {
				if seconds > 30 {
					return nil, &Error{Code: "unavailable", Message: "Google Drive requested a longer retry delay. Retry the job later.", Status: response.StatusCode}
				}
				delay = time.Duration(seconds) * time.Second
			} else if date, err := http.ParseTime(requested); err == nil && time.Until(date) > 0 {
				delay = time.Until(date)
			}
			if delay > 30*time.Second {
				return nil, &Error{Code: "unavailable", Message: "Google Drive requested a longer retry delay. Retry the job later.", Status: response.StatusCode}
			}
			sleep := c.Sleep
			if sleep == nil {
				sleep = wait
			}
			if err = sleep(ctx, delay); err != nil {
				return nil, err
			}
			continue
		}
		code, message := "unavailable", "Google Drive returned a service error."
		switch response.StatusCode {
		case 401:
			code, message = "needs_login", "Google Drive sign-in expired. Reconnect in Accounts."
		case 403:
			code, message = "forbidden", "Google Drive denied access or the download quota was reached."
		case 404:
			code, message = "not_found", "The Drive item is missing or this account cannot access it."
		}
		return nil, &Error{Code: code, Message: message, Status: response.StatusCode}
	}
	return nil, errors.New("Drive request retries exhausted")
}
func wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func (c *Client) Metadata(ctx context.Context, id, key string) (File, error) {
	r, err := c.get(ctx, id, key, url.Values{"supportsAllDrives": {"true"}, "fields": {fields}})
	if err != nil {
		return File{}, err
	}
	defer r.Body.Close()
	var item File
	if err = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&item); err != nil {
		return item, errors.New("Drive returned invalid item metadata")
	}
	if item.ID != id || item.Name == "" || item.MIME == "" || item.Trashed {
		return item, errors.New("Drive item metadata is incomplete or the item was trashed")
	}
	return item, nil
}
func (c *Client) Children(ctx context.Context, id, key string) ([]File, error) {
	if !idPattern.MatchString(id) {
		return nil, errors.New("invalid Drive folder ID")
	}
	all := []File{}
	seenPages := map[string]bool{}
	pageToken := ""
	for {
		q := url.Values{"q": {"'" + id + "' in parents and trashed=false"}, "supportsAllDrives": {"true"}, "includeItemsFromAllDrives": {"true"}, "pageSize": {"1000"}, "fields": {"nextPageToken,files(" + fields + ")"}}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		r, err := c.getResource(ctx, "", "", id, key, q)
		if err != nil {
			return nil, err
		}
		var page struct {
			Files []File `json:"files"`
			Next  string `json:"nextPageToken"`
		}
		err = json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&page)
		r.Body.Close()
		if err != nil {
			return nil, errors.New("Drive returned an invalid folder listing")
		}
		for _, item := range page.Files {
			if !idPattern.MatchString(item.ID) || item.Name == "" || item.MIME == "" {
				return nil, errors.New("Drive returned an incomplete folder listing")
			}
			if !item.Trashed {
				all = append(all, item)
			}
		}
		if len(all) > 100000 {
			return nil, errors.New("Drive folder exceeds the 100,000-item planning limit")
		}
		if page.Next == "" {
			return all, nil
		}
		if seenPages[page.Next] {
			return nil, errors.New("Drive repeated a pagination token")
		}
		seenPages[page.Next] = true
		pageToken = page.Next
	}
}
func (c *Client) Open(ctx context.Context, file File) (io.ReadCloser, error) {
	if file.Capabilities != nil && !file.Capabilities.CanDownload {
		return nil, &Error{Code: "forbidden", Message: "Google Drive does not permit downloading this item."}
	}
	action, query := "", url.Values{"alt": {"media"}, "supportsAllDrives": {"true"}}
	if file.Export != "" {
		action, query = "/export", url.Values{"mimeType": {file.Export}}
	}
	r, err := c.getResource(ctx, file.ID, action, file.ID, file.ResourceKey, query)
	if err != nil {
		return nil, err
	}
	if file.MIME != "text/html" && strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "text/html") {
		r.Body.Close()
		return nil, fmt.Errorf("Drive returned an HTML page instead of file bytes")
	}
	timeout := c.StallTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	return watchIdle(r.Body, timeout), nil
}
