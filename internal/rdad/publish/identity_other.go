//go:build !darwin && !linux

package publish

import (
	"errors"
	"fmt"
)

func privateID(string) (string, error) {
	return "", fmt.Errorf("local publication fencing unavailable on this host: %w", errors.ErrUnsupported)
}
