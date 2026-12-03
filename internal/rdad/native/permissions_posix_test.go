//go:build !windows

package native

import (
	"os"
	"testing"
)

func setOtherStoreAccess(t *testing.T, path string, writable bool) {
	t.Helper()
	mode := os.FileMode(0o755)
	if writable {
		mode |= 0o020
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}
