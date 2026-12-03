// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin || linux

package verifylink

import (
	"os"
	"syscall"
)

func lockEvidence(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }
