package transfer

import (
	"errors"
	"os"
	"path"
	"unsafe"

	"golang.org/x/sys/windows"
)

type renameInformation struct {
	Flags          uint32
	RootDirectory  windows.Handle
	FileNameLength uint32
	FileName       [1]uint16
}

// NT's handle-relative rename works on filesystems that have no hard links.
// Flags=0 deliberately omits REPLACE_IF_EXISTS. Both names are basenames under
// a parent opened through os.Root, and reparse-point source handles are refused.
func renameNoReplace(root *os.Root, old, next string) error {
	if path.Dir(old) != path.Dir(next) {
		return errors.New("safe publication must stay in one directory")
	}
	directory, err := root.Open(path.Dir(old))
	if err != nil {
		return err
	}
	defer directory.Close()
	name, err := windows.NewNTUnicodeString(path.Base(old))
	if err != nil {
		return err
	}
	oa := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(directory.Fd()), ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var handle windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&handle, windows.DELETE|windows.SYNCHRONIZE|windows.FILE_READ_ATTRIBUTES, &oa, &status, nil, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN, windows.FILE_OPEN_REPARSE_POINT|windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("refusing a reparse-point file at the publication boundary")
	}
	filename, err := windows.UTF16FromString(path.Base(next))
	if err != nil {
		return err
	}
	n := len(filename) - 1
	var header renameInformation
	size := int(unsafe.Offsetof(header.FileName)) + n*2
	buffer := make([]byte, size)
	value := (*renameInformation)(unsafe.Pointer(&buffer[0]))
	value.RootDirectory = windows.Handle(directory.Fd())
	value.FileNameLength = uint32(n * 2)
	copy(unsafe.Slice(&value.FileName[0], n), filename[:n])
	return windows.NtSetInformationFile(handle, &status, &buffer[0], uint32(size), windows.FileRenameInformation)
}
