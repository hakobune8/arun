//go:build !darwin && !linux

package publish

import "errors"

func privateID(string) (string, error) {
	return "", errors.New("local publication fencing unavailable on this host")
}
