package store

import (
	"errors"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func localFilesystem(directory string) error {
	if strings.HasPrefix(directory, `\\`) {
		return errors.New("SQLite state cannot live on a network share")
	}
	volume := filepath.VolumeName(directory) + `\`
	p, err := windows.UTF16PtrFromString(volume)
	if err != nil {
		return err
	}
	if windows.GetDriveType(p) == windows.DRIVE_REMOTE {
		return errors.New("SQLite state cannot live on a mapped network drive")
	}
	return nil
}
