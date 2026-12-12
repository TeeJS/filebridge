// Package secrets creates installation secrets exclusively, with owner-only Unix
// mode or a protected owner/SYSTEM Windows DACL. It never prints secret bytes.
package secrets

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

func Create(filename string, value []byte) error {
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		return err
	}
	file, err := createPrivate(filename)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(value)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
func Read(filename string, max int) ([]byte, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("secret must be a regular file")
	}
	value, err := io.ReadAll(io.LimitReader(file, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(value) > max {
		return nil, errors.New("secret file exceeds the supported size")
	}
	return value, nil
}
