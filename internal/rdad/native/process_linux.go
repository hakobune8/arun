package native

import (
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const bubblewrap = "/usr/bin/bwrap"

func platformAvailable() bool {
	// Only the distribution-supplied, non-setuid rootless executable is eligible.
	if os.Geteuid() == 0 {
		return false
	}
	for _, name := range []string{"/", "/usr", "/usr/bin", bubblewrap} {
		f, err := os.Lstat(name)
		if err != nil {
			return false
		}
		st, ok := f.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 || f.Mode()&(os.ModeSymlink|os.ModeSetuid|os.ModeSetgid|0o022) != 0 {
			return false
		}
		if name == bubblewrap && (!f.Mode().IsRegular() || f.Mode()&0o111 == 0) {
			return false
		}
	}
	return true
}

func namespaces() (string, error) {
	var ids []string
	for _, name := range []string{"user", "mnt", "pid", "net"} {
		id, err := os.Readlink("/proc/self/ns/" + name)
		if err != nil {
			return "", err
		}
		ids = append(ids, id)
	}
	return strings.Join(ids, ","), nil
}

func workerCommand(ctx context.Context, exe, scratch, tree, canary string) (*exec.Cmd, error) {
	if !platformAvailable() {
		return nil, ErrIsolation
	}
	image, err := elf.Open(exe)
	if err != nil {
		return nil, err
	}
	defer image.Close()
	for _, prog := range image.Progs {
		if prog.Type == elf.PT_INTERP {
			return nil, errors.New("worker binary must be statically linked for Linux isolation")
		}
	}
	parent, err := namespaces()
	if err != nil {
		return nil, err
	}
	// No host library, repository, credentials or control state is mounted. The
	// controller binary provides the internal worker; even its filesystem is read-only.
	cmd := exec.CommandContext(ctx, bubblewrap, "--unshare-all", "--unshare-user", "--disable-userns", "--die-with-parent", "--new-session",
		"--cap-drop", "ALL", "--clearenv", "--ro-bind", exe, "/native", "--bind", scratch, "/work",
		"--proc", "/proc", "--remount-ro", "/proc", "--dev", "/dev", "--remount-ro", "/",
		"--chdir", "/work/files", "--setenv", "HOME", "/work", "--setenv", "TMPDIR", "/work",
		"--setenv", "ARUN_HOME", "/work/state", "--setenv", "PWD", "/work/files", "--setenv", "PATH", "/nonexistent",
		"--setenv", "LC_ALL", "C", "--setenv", "GOMAXPROCS", "2", "--setenv", "ARUN_RDAD_BOUNDARY", canary,
		"--setenv", "ARUN_RDAD_PARENT_NS", parent, "--", "/native", WorkerArg)
	cmd.Dir = tree
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	return cmd, nil
}

func workerBoundary(canary string) error {
	parent := strings.Split(os.Getenv("ARUN_RDAD_PARENT_NS"), ",")
	raw, err := namespaces()
	if err != nil {
		return err
	}
	own := strings.Split(raw, ",")
	if len(parent) != len(own) {
		return errors.New("missing namespace binding")
	}
	for i := range own {
		if parent[i] == "" || parent[i] == own[i] {
			return errors.New("worker shares a controller namespace")
		}
	}
	if !filepath.IsAbs(canary) {
		return errors.New("missing file boundary")
	}
	if _, err := os.Lstat(canary); !os.IsNotExist(err) {
		return errors.New("controller file visible or unavailable for probe")
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback == 0 {
			return errors.New("worker has an external network interface")
		}
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	lines := string(status)
	for _, key := range []string{"CapEff", "CapPrm"} {
		if !strings.Contains(lines, "\n"+key+":\t0000000000000000\n") {
			return fmt.Errorf("worker %s not empty", key)
		}
	}
	if !strings.Contains(lines, "\nNoNewPrivs:\t1\n") {
		return errors.New("worker can gain privileges")
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		return err
	}
	if st.Flags&1 == 0 {
		return errors.New("worker root is writable")
	}
	return nil
}
