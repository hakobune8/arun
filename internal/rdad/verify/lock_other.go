//go:build !darwin && !linux && !windows

package verify

import "errors"

// Only workers with a supported protected store can publish an observation.
func lockStore(path string) (func(), error) {
	return nil, errors.New("protected verifier store unavailable on this platform")
}
