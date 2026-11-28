//go:build !windows

package rdadtest

// testing.T.TempDir creates the root with mode 0700.
func protectRoot(string) error { return nil }
