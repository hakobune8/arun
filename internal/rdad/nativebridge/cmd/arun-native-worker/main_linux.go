// arun-native-worker handles one registered deterministic job in an isolated Linux container.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/codexbridge"
	"github.com/hakobune8/arun/internal/rdad/native"
)

func checkBoundary() error {
	if os.Geteuid() == 0 {
		return errors.New("native worker requires an unprivileged user")
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil || st.Flags&1 == 0 {
		return errors.New("native worker requires a read-only root")
	}
	if _, err := os.Stat("/var/run/secrets/kubernetes.io/serviceaccount"); !errors.Is(err, os.ErrNotExist) {
		return errors.New("service account identity visible")
	}
	proc, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	for _, v := range []string{"CapEff:\t0000000000000000", "CapPrm:\t0000000000000000", "NoNewPrivs:\t1", "Seccomp:\t2"} {
		if !strings.Contains(string(proc), "\n"+v+"\n") {
			return errors.New("native worker isolation unavailable")
		}
	}
	// A networkless namespace or a filter denying creation of IP sockets is required.
	for _, family := range []int{syscall.AF_INET, syscall.AF_INET6} {
		fd, err := syscall.Socket(family, syscall.SOCK_STREAM, 0)
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EAFNOSUPPORT) {
			continue
		}
		if err != nil {
			return err
		}
		syscall.Close(fd)
		ifaces, err := net.Interfaces()
		if err != nil {
			return err
		}
		for _, i := range ifaces {
			if i.Flags&net.FlagLoopback == 0 {
				return errors.New("native worker network is unrestricted")
			}
		}
	}
	return nil
}
func run() error {
	worker := flag.String("worker", "", "registered worker identity")
	flag.Parse()
	if *worker == "" || flag.NArg() != 0 {
		return errors.New("assigned worker identity required")
	}
	if err := checkBoundary(); err != nil {
		return err
	}
	executable, err := os.Open("/proc/self/exe")
	if err != nil {
		return err
	}
	defer executable.Close()
	h := sha256.New()
	if _, err = io.Copy(h, executable); err != nil {
		return err
	}
	binary := hex.EncodeToString(h.Sum(nil))
	const limit = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, limit+1))
	if err != nil || len(raw) > limit {
		return errors.New("invalid Native job size")
	}
	var job rdad.Dispatch
	if json.Unmarshal(raw, &job) != nil || job.Protocol != 1 || job.Engine != "native" || job.TargetOS != "linux" || job.Request.ExecutionID == "" || job.Request.Attempt < 1 || job.Generation < 1 || !time.Now().Before(job.Expires) || !slices.Contains(job.Capabilities, "worker:"+*worker) || !slices.Contains(job.Capabilities, "binary:"+binary) {
		return errors.New("native job does not match assignment")
	}
	root, err := os.MkdirTemp("", "arun-native-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	if err := os.Setenv("ARUN_HOME", filepath.Join(root, "state")); err != nil {
		return err
	}
	edits, err := native.ApplyRegistered(root, job.Request)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(codexbridge.Output{Native: &codexbridge.NativeIdentity{Worker: *worker, OS: "linux", BinarySHA256: binary}, ExecutionID: job.Request.ExecutionID, JobSHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), Edits: edits})
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
