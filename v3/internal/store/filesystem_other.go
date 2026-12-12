//go:build !linux && !windows

package store

import "errors"

func localFilesystem(string) error {
	return errors.New("this build has not validated local SQLite storage on this platform")
}
