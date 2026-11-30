// Package protectedfs checks RDAD storage permissions and durably publishes
// immutable records in an operator-controlled directory.
package protectedfs

import (
	"os"
	"path/filepath"
)

// Private reports whether the file or directory excludes other users.
func Private(path string, info os.FileInfo) bool { return protected(path, info, true) }

// WriteProtected allows other users to read but not modify the object.
func WriteProtected(path string, info os.FileInfo) bool { return protected(path, info, false) }

// Publish installs a closed, synced temporary file without replacing any
// existing record. The caller is responsible for removing the temporary name.
func Publish(temp, target string) error {
	if err := install(temp, target); err != nil {
		return err
	}
	return SyncParent(target)
}

// ClaimDirectory creates an exclusive, durable operation claim. Only the
// caller that gets a nil error may perform the claimed operation.
func ClaimDirectory(path string) error {
	return claimDirectory(filepath.Dir(path), path)
}
