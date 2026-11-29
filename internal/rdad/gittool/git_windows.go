// Package gittool selects the Git executable for RDAD host operations.
package gittool

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// Installed selects the system Git installation without consulting PATH.
func Installed() string {
	programs, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil || !filepath.IsAbs(programs) {
		return ""
	}
	return filepath.Join(programs, "Git", "cmd", "git.exe")
}

// SearchPath limits subprocess lookup for the native Git adapter.
func SearchPath() string {
	executable := Installed()
	if executable == "" {
		return ""
	}
	return filepath.Dir(executable)
}

// CommandName preserves Unix PATH lookup for registered transports. On Windows
// it selects the system installation so a workspace cannot supply git.exe.
func CommandName() string { return Installed() }
