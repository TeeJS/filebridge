// Package onedrivelink turns OneDrive folder links into the IDs the OneDrive client reads
// from. It stands alone so that job validation can use it too.
package onedrivelink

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
const Separator = "|"

func ItemID(drive, item string) string { return "item" + Separator + drive + Separator + item }

var errLink = errors.New("Use a OneDrive folder link: the address of the open folder, or a link made with Share.")
var errOpenFolder = errors.New("Open the folder itself in OneDrive, then copy its address.")

// FolderID turns a folder link into the ID to start reading at. It accepts a sharing link
// and the address the browser shows for an open folder, in its old and its new form.
func FolderID(link string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return "", errLink
	}
	switch strings.ToLower(u.Hostname()) {
	case "1drv.ms":
		if strings.Trim(u.Path, "/") == "" {
			return "", errLink
		}
	case "onedrive.live.com":
		query := u.Query()
		id := query.Get("id")
		if strings.HasPrefix(id, "/personal/") {
			// /personal/<owner>/Documents/<folders>
			parts := strings.SplitN(strings.Trim(id, "/"), "/", 4)
			if len(parts) < 4 || !strings.EqualFold(parts[2], "Documents") || parts[3] == "" {
				return "", errOpenFolder
			}
			return "path" + Separator + parts[3], nil
		}
		drive := query.Get("cid")
		if drive == "" {
			drive, _, _ = strings.Cut(id, "!")
		}
		if query.Get("authkey") == "" && query.Get("e") == "" && strings.Contains(id, "!") && Plain(drive) && Plain(id) {
			return ItemID(strings.ToLower(drive), id), nil
		}
		if id == "" && query.Get("resid") == "" && !strings.Contains(u.Path, "/:") {
			return "", errOpenFolder
		}
	default:
		return "", errLink
	}
	return "share" + Separator + "u!" + base64.RawURLEncoding.EncodeToString([]byte(u.String())), nil
}

// Plain accepts only what occurs in Microsoft's IDs, since they go into an address.
func Plain(id string) bool { return len(id) <= 200 && PlainText(id) }

// PlainText is Plain without the length limit, for the longer sharing tokens.
func PlainText(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || strings.ContainsRune("!._-", r)) {
			return false
		}
	}
	return true
}
