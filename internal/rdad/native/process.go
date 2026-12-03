package native

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const workerReady = "arun-native/1 isolated\n"

type prefixBuffer struct{ data bytes.Buffer }

func (b *prefixBuffer) Write(p []byte) (int, error) {
	if left := 2048 - b.data.Len(); left > 0 {
		b.data.Write(p[:min(left, len(p))])
	}
	return len(p), nil
}

func runWorker(ctx context.Context, scratch, tree, canary string, edits []Edit) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}
	in, err := json.Marshal(edits)
	if err != nil {
		return err
	}
	cmd, err := workerCommand(ctx, exe, scratch, tree, canary)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrIsolation, err)
	}
	cmd.Stdin = bytes.NewReader(in)
	var stdout, stderr prefixBuffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if stdout.data.String() != workerReady {
		return fmt.Errorf("%w: no confirmed worker boundary: %v (%s)", ErrIsolation, err, stderr.data.String())
	}
	if err != nil {
		return fmt.Errorf("native runtime failed: %w (%s)", err, stderr.data.String())
	}
	return nil
}

func confirmWorker() error {
	_, err := os.Stdout.WriteString(workerReady)
	return err
}

// Supported checks the boundary of an actual zero-edit worker before dispatch.
func Supported() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return checkSupport(ctx) == nil
}

func checkSupport(ctx context.Context) error {
	if !platformAvailable() {
		return ErrIsolation
	}
	root, err := os.MkdirTemp("", "arun-rdad-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	scratch := filepath.Join(root, "scratch")
	tree := filepath.Join(scratch, "files")
	canary := filepath.Join(root, "protected")
	if err := os.MkdirAll(tree, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(canary, []byte("protected\n"), 0o600); err != nil {
		return err
	}
	return runWorker(ctx, scratch, tree, canary, nil)
}
