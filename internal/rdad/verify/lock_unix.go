//go:build darwin || linux

package verify

import (
	"errors"
	"os"
	"syscall"
)

// A kernel-owned lease is released even if the writer is killed mid-publication.
func lockStore(path string) (func(), error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o077 != 0 {
		f.Close()
		return nil, errors.New("invalid verifier writer lock")
	}
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("verifier store writer unavailable")
	}
	return func() { f.Close() }, nil
}
