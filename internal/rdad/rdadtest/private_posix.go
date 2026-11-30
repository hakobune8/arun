//go:build !windows

package rdadtest

import "os"

func protectRoot(root string) error { return os.Chmod(root, 0o700) }
