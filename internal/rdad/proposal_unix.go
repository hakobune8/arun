//go:build linux || darwin

package rdad

import (
	"os"
	"syscall"
)

// A Builder can supply the leaf entry. Refuse links and avoid blocking on a pipe.
func openProposal(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
