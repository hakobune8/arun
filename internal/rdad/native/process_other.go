//go:build !darwin && !linux

package native

import (
	"context"
	"os/exec"
)

func platformAvailable() bool { return false }
func workerCommand(context.Context, string, string, string, string) (*exec.Cmd, error) {
	return nil, ErrIsolation
}
func workerBoundary(string) error { return ErrIsolation }
