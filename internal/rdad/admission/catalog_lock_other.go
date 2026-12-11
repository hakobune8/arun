// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !linux && !darwin

package admission

import "os"

func lockCatalog(string) (*os.File, error) { return nil, ErrDenied }
