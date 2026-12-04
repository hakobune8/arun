// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package admission

import (
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
	"golang.org/x/sys/unix"
	"os"
)

func lockCatalog(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !protectedfs.Private(path, info) {
		_ = f.Close()
		return nil, ErrDenied
	}
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
