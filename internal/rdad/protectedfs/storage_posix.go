//go:build !windows

package protectedfs

import (
	"os"
	"path/filepath"
)

func protected(_ string, info os.FileInfo, private bool) bool {
	mask := os.FileMode(0o022)
	if private {
		mask = 0o077
	}
	return info != nil && info.Mode().Perm()&mask == 0
}

func install(temp, target string) error { return os.Link(temp, target) }

func claimDirectory(_ string, path string) error {
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	return SyncParent(path)
}

// SyncParent persists the directory entry for a newly installed object.
func SyncParent(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
