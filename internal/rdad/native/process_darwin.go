package native

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
)

// Seatbelt parameter values are literal paths. No candidate value is interpolated into policy.
const workerProfile = `(version 1)
(deny default)
(import "dyld-support.sb")
(allow mach-bootstrap)
(allow file-read* (literal "/"))
(allow file-read-metadata (literal "/dev"))
(allow file-read* file-map-executable (subpath "/System/Library") (subpath "/usr/lib")
   (subpath "/private/preboot/Cryptexes/OS") (literal (param "WORKER")))
(allow process-exec (literal (param "WORKER")))
(allow file-read* file-write* (subpath (param "SCRATCH")) (literal "/dev/null"))
(allow file-read-data (literal "/dev/urandom"))
(allow sysctl-read)
(allow signal (target self))
`

func platformAvailable() bool {
	_, err := os.Stat("/usr/bin/sandbox-exec")
	return err == nil
}

func workerCommand(ctx context.Context, exe, scratch, tree, canary string) (*exec.Cmd, error) {
	// #nosec G204 -- the fixed sandbox runs this executable with a fixed profile and a broker-created scratch directory.
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", "-D", "WORKER="+exe, "-D", "SCRATCH="+scratch, "-p", workerProfile, exe, WorkerArg)
	cmd.Dir = tree
	cmd.Env = []string{"HOME=" + scratch, "TMPDIR=" + scratch, "ARUN_HOME=" + filepath.Join(scratch, "state"),
		"PWD=" + tree, "ARUN_RDAD_BOUNDARY=" + canary, "PATH=/nonexistent", "LC_ALL=C", "GOMAXPROCS=2"}
	return cmd, nil
}

func workerBoundary(canary string) error {
	for _, flag := range []int{os.O_RDONLY, os.O_WRONLY} {
		f, err := os.OpenFile(canary, flag, 0)
		if err == nil {
			f.Close()
			return errors.New("worker can access protected file")
		}
		if !errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("cannot verify file boundary: %w", err)
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err == nil {
		l.Close()
		return errors.New("worker has network access")
	}
	if !errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("cannot verify network boundary: %w", err)
	}
	return nil
}
