//go:build !linux && !darwin

package verify

import "errors"

func freeSpace(dir string) (int64, error) {
	return 0, errors.New("storage capacity observation unavailable")
}
