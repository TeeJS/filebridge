package store

import (
	"errors"
	"syscall"
)

func localFilesystem(directory string) error {
	var info syscall.Statfs_t
	if err := syscall.Statfs(directory, &info); err != nil {
		return err
	}
	switch uint64(info.Type) {
	// NFS, SMB/CIFS and 9p: file locking there cannot be trusted with a database.
	// FUSE is allowed: an Unraid user share (/mnt/user/appdata) is FUSE and is
	// where every container on such a server keeps its data.
	case 0x6969, 0xff534d42, 0xfe534d42, 0x01021997, 0x517b:
		return errors.New("the database cannot live on a network share (NFS or SMB); use a folder on the server itself")
	}
	return nil
}
