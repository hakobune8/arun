// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin || linux

package verifylink

import (
	"os"
	"syscall"
)

func lockEvidence(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }

func freeBytes(path string) (int64, error) {
	var stat syscall.Statfs_t
	err := syscall.Statfs(path, &stat)
	return int64(stat.Bavail) * int64(stat.Bsize), err
}
