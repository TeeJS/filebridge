package transfer

import (
	"errors"
	"fmt"
	"os"
	"path"

	"golang.org/x/sys/unix"
)

// Seams for the capability tests. Production uses the real calls.
var (
	renameat2 = unix.Renameat2
	linkat    = unix.Linkat
	unlinkat  = unix.Unlinkat
)

// Open the parent through os.Root first, then pass only basenames to the
// directory-relative calls. A moved or substituted parent cannot redirect the
// operation outside the root.
//
// FileBridge 3 runs on Unraid, where destinations are user shares (/mnt/user,
// the shfs FUSE layer). shfs has hard links but no renameat2(RENAME_NOREPLACE),
// so the name is given with linkat first: it refuses an existing name (EEXIST),
// and the temporary name is then removed. Only a file system without hard
// links falls back to renameat2(RENAME_NOREPLACE). Either way an existing file
// at next is never replaced.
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

	// flags 0: a symlink at from is linked as itself, never followed.
	linkErr := linkat(fd, from, fd, to, 0)
	if linkErr == nil {
		if err := unlinkat(fd, from, 0); err != nil {
			return fmt.Errorf("published by hard link, but the temporary name %s could not be removed: %w", from, err)
		}
		return nil
	}
	if errors.Is(linkErr, unix.EEXIST) || !hardLinkUnsupported(linkErr) {
		return &os.LinkError{Op: "link", Old: from, New: to, Err: linkErr}
	}

	renameErr := renameat2(fd, from, fd, to, unix.RENAME_NOREPLACE)
	if renameErr != nil && rename2Unsupported(renameErr) {
		return fmt.Errorf("this file system refused a hard link (%v) and has no no-replace rename (%w); "+
			"on Unraid, turn on Settings > Global Share Settings > Tunable (support Hard Links)", linkErr, renameErr)
	}
	return renameErr
}

// The answers linkat gives when the file system has no hard links for us.
// Anything else (EEXIST, ENOENT, EACCES, ...) is a real answer and is returned.
func hardLinkUnsupported(err error) bool {
	return errors.Is(err, unix.EPERM) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOTSUP) ||
		errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EXDEV) || errors.Is(err, unix.EMLINK)
}

// The answers renameat2 gives when the file system cannot do RENAME_NOREPLACE.
func rename2Unsupported(err error) bool {
	return errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) ||
		errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOTSUP)
}
