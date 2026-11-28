//go:build !windows

package native

import (
	"os"
	"runtime"
)

func gitBinary() string {
	const clt = "/Library/Developer/CommandLineTools/usr/bin/git"
	if runtime.GOOS == "darwin" {
		if info, err := os.Stat(clt); err == nil && info.Mode().IsRegular() {
			return clt
		}
	}
	return "/usr/bin/git"
}

func gitSearchPath() string { return "/usr/bin:/bin" }
