package transfer

import (
	"errors"
	"os"
	"path"
	"strings"
)

// What FileBridge makes belongs to its own user, while the owner comes in over the
// network as someone else. These are the rights Unraid's own tools set on a share: who
// gets in is decided by the share's settings, and whoever does can change the files.
const (
	FolderMode os.FileMode = 0777
	FileMode   os.FileMode = 0666
)

// MakeFolders creates the missing folders of a path with exactly this mode, which a
// process umask would otherwise cut down. Folders that exist keep the rights they have.
func MakeFolders(root *os.Root, folder string, mode os.FileMode) error {
	if folder == "." {
		return nil // the root itself
	}
	at := ""
	for _, part := range strings.Split(folder, "/") {
		at = path.Join(at, part)
		err := root.Mkdir(at, mode)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		// Some file systems keep no such rights. The folder is usable all the same.
		_ = root.Chmod(at, mode)
	}
	return nil
}
