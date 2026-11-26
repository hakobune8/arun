//go:build !darwin && !linux && !windows

package rdad

import (
	"errors"
	"os"
)

func lockWriter(string) (*os.File, error) {
	return nil, errors.New("RDAD durable writer unavailable on this OS")
}
func syncDirectory(string) error { return errors.New("RDAD directory sync unavailable on this OS") }
