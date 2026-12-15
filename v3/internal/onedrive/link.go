// Package onedrive reads folders of a personal OneDrive through Microsoft Graph. It has
// no call that changes anything there.
package onedrive

import "github.com/TeeJS/filebridge/v3/internal/onedrivelink"

const separator = onedrivelink.Separator

var (
	FolderID  = onedrivelink.FolderID
	itemID    = onedrivelink.ItemID
	plain     = onedrivelink.Plain
	plainText = onedrivelink.PlainText
)
