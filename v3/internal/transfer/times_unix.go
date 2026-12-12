//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package transfer

import (
	"os"
	"syscall"
	"time"
)

func setTimes(root *os.Root, name string, access, modified time.Time) error {
	f, err := root.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return syscall.Futimes(int(f.Fd()), []syscall.Timeval{syscall.NsecToTimeval(access.UnixNano()), syscall.NsecToTimeval(modified.UnixNano())})
}
