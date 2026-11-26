//go:build !linux && !darwin

package rdad

import (
	"errors"
	"os"
)

func openProposal(name string) (*os.File, error) {
	return nil, errors.New("proposal isolation unavailable on this host")
}
