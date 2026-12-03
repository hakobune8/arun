package verify

import (
	"errors"
	"os"

	"github.com/hakobune8/arun/internal/rdad/protectedfs"
	"golang.org/x/sys/windows"
)

// A writer needs write access. Denying shared write and delete makes this
// handle the exclusive lease until its owner closes it or its process exits.
func lockStore(path string) (func(), error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ,
		nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "acquire verifier writer lock", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(h), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !protectedfs.Private(path, info) {
		file.Close()
		return nil, errors.New("invalid verifier writer lock")
	}
	return func() { file.Close() }, nil
}
