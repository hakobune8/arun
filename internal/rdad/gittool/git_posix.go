//go:build !windows

// Package gittool selects the Git executable for RDAD host operations.
package gittool

import (
	"os"
	"runtime"
)

// Installed selects the system Git installation without consulting PATH.
func Installed() string {
	const clt = "/Library/Developer/CommandLineTools/usr/bin/git"
	if runtime.GOOS == "darwin" {
		if info, err := os.Stat(clt); err == nil && info.Mode().IsRegular() {
			return clt
		}
	}
	return "/usr/bin/git"
}

// SearchPath limits subprocess lookup for the native Git adapter.
func SearchPath() string { return "/usr/bin:/bin" }

// CommandName preserves Unix PATH lookup for registered transports. On Windows
// it selects the system installation so a workspace cannot supply git.exe.
func CommandName() string { return "git" }
