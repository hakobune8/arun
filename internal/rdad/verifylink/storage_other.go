// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !darwin && !linux

package verifylink

import (
	"errors"
	"os"
)

var errUnsupported = errors.New("independent evidence storage requires Linux or macOS")

func lockEvidence(*os.File) error     { return errUnsupported }
func freeBytes(string) (int64, error) { return 0, errUnsupported }
