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
	a, m := syscall.NsecToFiletime(access.UnixNano()), syscall.NsecToFiletime(modified.UnixNano())
	return syscall.SetFileTime(syscall.Handle(f.Fd()), nil, &a, &m)
}
