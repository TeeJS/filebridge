package transfer

import (
	"errors"
	"fmt"
	"os"
	"path"

	"golang.org/x/sys/unix"
)

// Seams for the capability fallback tests. Production uses the real calls.
var (
	renameat2 = unix.Renameat2
	linkat    = unix.Linkat
	unlinkat  = unix.Unlinkat
)

// Open the parent through os.Root first, then pass only basenames to the
// directory-relative calls. A moved or substituted parent cannot redirect the
// operation outside the root.
//
// renameat2(RENAME_NOREPLACE) is preferred. Some filesystems do not offer it:
// Unraid's user shares (/mnt/user, the shfs FUSE layer) answer EINVAL, as does
// any FUSE filesystem without rename2. There the name is given with linkat,
// which also refuses an existing name (EEXIST), and the old name is then
// removed. Either way an existing file at next is never replaced.
//
// A crash between the link and the unlink leaves both names on one inode. The
// writer's recovery already treats a final name whose digest matches the intent
// as committed and removes the stage; for a preserved prior file it keeps both
// names and asks for review. Nothing is lost.
func renameNoReplace(root *os.Root, old, next string) error {
	if path.Dir(old) != path.Dir(next) {
		return errors.New("safe publication must stay in one directory")
	}
	directory, err := root.Open(path.Dir(old))
	if err != nil {
		return err
	}
	defer directory.Close()
	fd := int(directory.Fd())
	from, to := path.Base(old), path.Base(next)
	err = renameat2(fd, from, fd, to, unix.RENAME_NOREPLACE)
	if err == nil || !rename2Unsupported(err) {
		return err
	}
	return linkThenUnlink(fd, from, to, err)
}

// Only "this filesystem cannot do it" falls back. EEXIST, ENOENT, EACCES and
// the rest are real answers and are returned as they are.
func rename2Unsupported(err error) bool {
	return errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) ||
		errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOTSUP)
}

func linkThenUnlink(fd int, from, to string, renameErr error) error {
	// flags 0: a symlink at from is linked as itself, never followed.
	if err := linkat(fd, from, fd, to, 0); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return &os.LinkError{Op: "link", Old: from, New: to, Err: err}
		}
		return fmt.Errorf("no-replace rename is not supported here (%v) and a hard link was refused (%w); "+
			"on Unraid, turn on Settings > Global Share Settings > Tunable (support Hard Links)", renameErr, err)
	}
	if err := unlinkat(fd, from, 0); err != nil {
		return fmt.Errorf("published by hard link, but the temporary name %s could not be removed: %w", from, err)
	}
	return nil
}
