package native

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// Keep the same installation boundary as /usr/bin/git on Unix.
func gitBinary() string {
	programs, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil || !filepath.IsAbs(programs) {
		return ""
	}
	return filepath.Join(programs, "Git", "cmd", "git.exe")
}

func gitSearchPath() string {
	executable := gitBinary()
	if executable == "" {
		return ""
	}
	return filepath.Dir(executable)
}
