//go:build !linux && !darwin && !windows

package verify

import "errors"

// AvailableBytes reports filesystem capacity available to the verifier, capped at MaxInt64 bytes.
func AvailableBytes(dir string) (int64, error) {
	return 0, errors.New("storage capacity observation unavailable")
}
