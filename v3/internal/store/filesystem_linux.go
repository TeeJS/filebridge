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
	case 0x6969, 0xff534d42, 0xfe534d42, 0x01021997, 0x517b, 0x65735546:
		return errors.New("SQLite state needs a local non-FUSE filesystem; on Unraid select an explicit cache-pool path rather than a network or user-share path")
	}
	return nil
}
