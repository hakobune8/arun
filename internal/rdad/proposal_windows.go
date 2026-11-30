package rdad

import (
	"errors"
	"os"
	"syscall"
)

// The inbox belongs to the Builder. Inspect the opened leaf itself so a replaced
// link cannot redirect the read; disallow concurrent writers on that handle.
func openProposal(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil,
		syscall.OPEN_EXISTING, syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &info); err != nil {
		f.Close()
		return nil, err
	}
	kind, err := syscall.GetFileType(h)
	if err != nil {
		f.Close()
		return nil, err
	}
	if kind != syscall.FILE_TYPE_DISK || info.FileAttributes&(syscall.FILE_ATTRIBUTE_REPARSE_POINT|syscall.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		f.Close()
		return nil, errors.New("proposal must be a regular file")
	}
	return f, nil
}
