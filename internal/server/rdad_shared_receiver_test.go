// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/codexbridge"
)

func TestWP07SharedReceiver(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix socket")
	}
	dir, err := os.MkdirTemp("/tmp", "arun-q-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socketDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(socketDir, "worker.sock")
	f := newSharedGitea(t)
	f.login(true)
	remote := f.link(10, "first")
	f.call("POST", remote+"/issues/read", issueInput{Generation: 1, OperationID: "first", Issue: "1"}, 200)
	fixture := issueFixture{s: f.s, t: t}
	fixture.driveRFCs()
	f.call("POST", remote+"/rfc/decide", map[string]any{"generation": 1, "version": fixture.rfc(10).Version, "action": "adopt"}, 200)
	cfg, path, worker := registeredNativeFixture(t, notificationHash("worker"))
	cfg.SharedNativeQueue = &sharedNativeQueue{Socket: socket, Worker: worker.Worker, BinarySHA256: worker.BinarySHA256}
	cfg.StartKey = ""
	cfg.ExecutionEnvironment = "fixture"
	saveRecoveryJSON(t, filepath.Join(cfg.NativeDirectory, "worker.json"), worker)
	saveRecoveryJSON(t, path, &cfg)
	checkGiteaGates(t, f, remote, path, true)
	jobs := filepath.Join(cfg.NativeDirectory, "jobs")
	files, err := os.ReadDir(jobs)
	if err != nil || len(files) != 1 {
		t.Fatalf("jobs=%d err=%v", len(files), err)
	}
	var job rdad.Dispatch
	if err := decodeProjectFile(filepath.Join(jobs, files[0].Name()), &job); err != nil {
		t.Fatal(err)
	}

	defer f.s.rdadCancel()
	if _, err := NativeReceiver(path, worker.Worker, worker.BinarySHA256); !errors.Is(err, rdad.ErrForbidden) {
		t.Fatal("standalone receiver permitted", err)
	}
	reg, err := f.s.projects.registered(f.s.projects.phaseSpec("phase"))
	if err != nil {
		t.Fatal(err)
	}
	phase := f.s.phaseServer(reg)
	withoutQueue := cfg
	withoutQueue.SharedNativeQueue = nil
	unconfigured, err := phase.rdadController(withoutQueue)
	if err != nil || unconfigured.Adapters["native"] != nil {
		t.Fatal("unconfigured shared delivery enabled", err)
	}
	receiver, err := phase.nativeReceiver(&cfg, worker.Worker, worker.BinarySHA256)
	if err != nil {
		t.Fatal(err)
	}
	if err := receiver.Authorize(context.Background(), job); err != nil {
		t.Fatalf("shared job authorization: %v", err)
	}
	changed := job
	changed.Generation++
	if receiver.Authorize(context.Background(), changed) == nil {
		t.Fatal("altered job authorized")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err = os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = listener.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(jobs, files[0].Name()))
	if err != nil || !bytes.Equal(original, raw) {
		t.Fatal("worker received unexpected data")
	}
	out := codexbridge.Output{Native: &codexbridge.NativeIdentity{Worker: worker.Worker, OS: job.TargetOS, BinarySHA256: worker.BinarySHA256}, JobSHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), ExecutionID: job.Request.ExecutionID, Edits: job.Request.Edits}
	if err = json.NewEncoder(conn).Encode(out); err != nil {
		t.Fatal(err)
	}
	if err = conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	c, err := phase.rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	state := waitForDispatchState(t, c, func(st *rdad.State) bool {
		w := st.Work[recoveryWP]
		return len(w.Attempts) == 1 && w.Attempts[0].Terminated
	})
	if state.Ledger.Spent != 1 || state.Ledger.Reserved != 0 || receiver.Authorize(context.Background(), job) == nil {
		t.Fatal("incorrect settlement or replay")
	}
	if _, err = os.Stat(filepath.Join(cfg.Directory, "controller", "phase.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("local fallback")
	}
	cfg.SharedNativeQueue.Socket += ".other"
	saveRecoveryJSON(t, path, &cfg)
	if _, err = phase.readPhaseConfig(); err == nil {
		t.Fatal("socket substitution accepted")
	}
}
