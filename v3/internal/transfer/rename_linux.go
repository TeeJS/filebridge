package transfer

import (
	"errors"
	"os"
	"path"

	"golang.org/x/sys/unix"
)

// Open the parent through os.Root first, then pass only basenames to renameat2.
// A moved or substituted parent cannot redirect the operation outside the root.
func renameNoReplace(root *os.Root, old, next string) error {
	if path.Dir(old) != path.Dir(next) {
		return errors.New("safe publication must stay in one directory")
	}
	directory, err := root.Open(path.Dir(old))
	if err != nil {
		return err
	}
	defer directory.Close()
	return unix.Renameat2(int(directory.Fd()), path.Base(old), int(directory.Fd()), path.Base(next), unix.RENAME_NOREPLACE)
}
