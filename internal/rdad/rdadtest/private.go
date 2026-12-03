// Package rdadtest creates isolated storage for RDAD tests.
package rdadtest

import "testing"

// PrivateTempDir creates a temporary root whose children inherit private access.
func PrivateTempDir(t testing.TB) string {
	t.Helper()
	root := t.TempDir()
	if err := protectRoot(root); err != nil {
		t.Fatal(err)
	}
	return root
}
