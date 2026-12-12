//go:build !windows

package secrets

import "os"

func createPrivate(filename string) (*os.File, error) {
	return os.OpenFile(filename, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
}
