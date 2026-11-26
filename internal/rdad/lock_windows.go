package rdad

import (
	"errors"
	"os"
	"syscall"
)

// A zero share mode gives this process the writer lease until the handle closes,
// including when the process exits unexpectedly.
func lockWriter(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, syscall.Errno(32)) {
		return nil, ErrBusy
	}
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// Atomic store replacement already flushes the file handle. Directory fsync is
// unavailable through the standard os.File interface on Windows.
func syncDirectory(string) error { return nil }
