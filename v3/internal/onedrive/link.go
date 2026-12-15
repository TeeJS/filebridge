// Package onedrive reads folders of a personal OneDrive through Microsoft Graph. It has
// no call that changes anything there.
package onedrive

import (
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
)

// Every item is named by one text, so that it fits where a Drive item ID goes:
//
//	item|<drive>|<item>  an item in a known drive
//	share|<token>        whatever a sharing link points at
//	path|<folders>       a folder of the signed-in owner, by its path
const separator = "|"

func itemID(drive, item string) string { return "item" + separator + drive + separator + item }

var errLink = errors.New("use a OneDrive folder link: the address of the open folder, or a link made with Share")

// FolderID turns a folder link into the ID to start reading at. It accepts a sharing link
// and the address the browser shows for an open folder, in its old and its new form.
func FolderID(link string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return "", errLink
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "1drv.ms":
		if strings.Trim(u.Path, "/") == "" {
			return "", errLink
		}
	case host == "onedrive.live.com":
		query := u.Query()
		id := query.Get("id")
		if strings.HasPrefix(id, "/personal/") {
			// /personal/<owner>/Documents/<folders>
			parts := strings.SplitN(strings.Trim(id, "/"), "/", 4)
			if len(parts) < 4 || !strings.EqualFold(parts[2], "Documents") || parts[3] == "" {
				return "", errors.New("open the folder itself in OneDrive, then copy its address")
			}
			return "path" + separator + parts[3], nil
		}
		drive := query.Get("cid")
		if drive == "" {
			drive, _, _ = strings.Cut(id, "!")
		}
		if query.Get("authkey") == "" && query.Get("e") == "" && strings.Contains(id, "!") && plain(drive) && plain(id) {
			return itemID(strings.ToLower(drive), id), nil
		}
		if id == "" && query.Get("resid") == "" && !strings.Contains(u.Path, "/:") {
			return "", errors.New("open the folder itself in OneDrive, then copy its address")
		}
	default:
		return "", errLink
	}
	return "share" + separator + "u!" + base64.RawURLEncoding.EncodeToString([]byte(u.String())), nil
}

// plain accepts only characters that occur in Microsoft's IDs, since they go into a URL.
func plain(id string) bool { return len(id) <= 200 && plainText(id) }

func plainText(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || strings.ContainsRune("!._-", r)) {
			return false
		}
	}
	return id != "." && id != ".."
}
