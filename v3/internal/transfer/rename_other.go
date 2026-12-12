//go:build !linux && !windows

package transfer

import (
	"errors"
	"os"
)

func renameNoReplace(*os.Root, string, string) error {
	return errors.New("safe no-replace publication is not implemented on this platform")
}
