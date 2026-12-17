// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"github.com/hakobune8/arun/internal/rdad/rdadtest"

	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

// The production CLI passes this argument to its isolated Native subprocess.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == native.WorkerArg {
		if err := native.MainWorker(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const recoveryWP = "WP-01"
const recoveryContent = "worker result\n"

func recoveryConfig(t *testing.T) (grant rdadConfig, path string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(rdadtest.PrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo, store := filepath.Join(root, "repo"), filepath.Join(root, "store")
	for _, d := range []string{repo, store} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		// #nosec G204 -- this fixture creates its own repository and supplies fixed Git operations.
		cmd := exec.Command("git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "-C", repo}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("commit", "--allow-empty", "-qm", "base")
	base := git("rev-parse", "HEAD")
	condition := verify.Condition{
		ID: "fixed-source", Path: "result.txt", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(recoveryContent))),
	}
	pkg := rdad.Package{
		ID: recoveryWP, BaseSHA: base,
		Contract: verify.Contract{Version: "v1", TargetOS: runtime.GOOS, Conditions: []verify.Condition{condition}},
		Attempts: []rdad.Revision{{Units: 1, Edits: []native.Edit{{Path: condition.Path, Content: recoveryContent}}}},
	}
	cfg := rdadConfig{
		Directory: store, Repository: repo, StartKey: "auto-start",
		Plan: rdad.Plan{
			Goal: "restart", Phase: "pilot", Version: "v1", Owner: "owner",
			Expires: time.Now().Add(time.Hour), Operations: []string{"build", "verify", "decide"},
			Budget: 3, Packages: []rdad.Package{pkg},
		},
	}
	configPath := filepath.Join(root, "grant.json")
	return cfg, configPath
}

func saveRecoveryJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	// Publish receipts exactly as the independent local broker does.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".record-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err != nil {
		tmp.Close()
		t.Fatal(err)
	}
	if err = tmp.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		t.Fatal(err)
	}
}

func TestRDADRestartCollectsCompletedWorkerOnce(t *testing.T) {
	if !native.Supported() {
		t.Skip("Native worker isolation unavailable")
	}
	cfg, configPath := recoveryConfig(t)
	if runtime.GOOS != "linux" {
		useLinuxFixture(t, &cfg)
	}
	saveRecoveryJSON(t, configPath, cfg)
	const wp = recoveryWP
	var err error
	s := &Server{rdadPath: configPath}
	if _, err = readRDADConfig(configPath); err != nil {
		t.Fatal(err)
	}
	adapter := native.Adapter{SourceRepo: cfg.Repository, StoreDir: filepath.Join(cfg.Directory, "native")}
	ctx := context.Background()
	if _, err = s.rdadController(cfg); err != nil {
		t.Fatal(err)
	}
	// Complete the real worker operation, then lose its reply before the
	// controller can verify the commit or settle the outstanding reservation.
	var candidate string
	seed, err := rdad.Open(filepath.Join(cfg.Directory, "controller"), &cfg.Plan, func(ctx context.Context, req native.Request) (string, error) {
		candidate, err = adapter.Build(ctx, req)
		if err != nil {
			t.Fatalf("worker: %v", err)
		}
		return "", errors.New("worker reply interrupted")
	}, func(context.Context, verify.Contract, verify.Request) (verify.Result, error) {
		t.Fatal("verification before result delivery")
		return verify.Result{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if v := cfg.IndependentVerifier; v != nil {
		seed.IndependentVerifierKey = v.PublicKey
		seed.IndependentVerifierOS = v.TargetOS
	}
	seed.Reconcile = func(_ context.Context, _ string, a rdad.Attempt) (rdad.WorkerObservation, error) {
		return rdad.WorkerObservation{ExecutionID: a.ID, Generation: a.Generation}, nil
	}
	before, startErr := startRDAD(ctx, &cfg, seed, cfg.StartKey)
	if before == nil {
		t.Fatalf("seed: %v", startErr)
	}
	if len(before.Work[wp].Attempts) != 1 || before.Work[wp].Attempts[0].Spent != nil || before.Ledger.Reserved != 1 || before.Ledger.Spent != 0 || len(before.Requests) != 0 || candidate == "" {
		t.Fatalf("expected pending result, got %+v, %v", before.Work[wp], startErr)
	}
	stopped, _ := startRecoveryServer(t, configPath)
	until := time.Now().Add(8 * time.Second)
	var after *rdad.State
	for time.Now().Before(until) {
		select {
		case startErr := <-stopped:
			stopped <- startErr
			t.Fatalf("normal server exited before recovery: %v", startErr)
		default:
		}
		after, err = seed.Snapshot()
		if err == nil && len(after.Requests) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if after == nil || len(after.Requests) != 1 {
		t.Fatalf("worker did not reach gate: state=%+v, err=%v", after, err)
	}
	if len(after.Work[wp].Attempts) != 1 {
		t.Fatal("recovery dispatched another attempt")
	}
	a := after.Work[wp].Attempts[0]
	if a.Verification == nil || a.Verification.Status != verify.Pass || a.Verification.ManifestSHA256 == "" {
		t.Fatalf("missing verification: %+v", a.Verification)
	}
	if a.CandidateSHA != candidate || !a.Terminated || a.Spent == nil || *a.Spent != 1 || after.Ledger.Spent != 1 || after.Ledger.Reserved != 0 {
		t.Fatalf("unsettled result: %+v, ledger %+v", a, after.Ledger)
	}
	// An expired personal decision grant leaves the verified gate open for
	// its owner while this delegate continues to hold view permission.
	grant := cfg.Plan
	now := time.Now()
	grant.Delegates = []rdad.Delegation{
		{Actor: "reader", WP: wp, Operations: []string{"view"}, Expires: grant.Expires},
		{Actor: "reader", WP: wp, Operations: []string{"decide"}, Expires: now.Add(-time.Second)},
	}
	var row projectProgress
	row.summarize(after, &grant, &authUser{Login: "reader", ExpiresAt: grant.Expires})
	gate := plannedGate(&grant, &grant.Packages[0], after, now)
	if row.Status != "decision_required" || len(row.Decisions) != 0 || gate.Trigger != "awaiting_decision" || gate.RequestID != after.Work[wp].RequestID {
		t.Fatalf("expired personal authorization changed global gate: row=%+v gate=%+v", row, gate)
	}
	// Another visible WP is waiting for an owner to approve its revision.
	// The earlier candidate stays selected, but the whole list must refresh.
	grant.Packages = []rdad.Package{grant.Packages[0], {ID: "next"}}
	grant.Delegates = append(grant.Delegates, rdad.Delegation{Actor: "reader", WP: "next", Operations: []string{"view"}, Expires: grant.Expires})
	view := *after
	view.Work = map[string]*rdad.Work{wp: after.Work[wp], "next": {ID: "next", State: "blocked", PlanRevision: &rdad.PlanRevision{WP: "next", Status: "ready", Expires: grant.Expires}}}
	var waiting projectProgress
	waiting.summarize(&view, &grant, &authUser{Login: "reader", ExpiresAt: grant.Expires})
	if row.HasPendingRecovery || waiting.CurrentWP != wp || !waiting.HasPendingRecovery || len(waiting.PlanApprovals) != 0 {
		t.Fatalf("read-only plan wait behind current candidate: %+v", waiting)
	}
	replay, err := s.rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// A committed gate can be visible to Snapshot just before the startup
	// controller releases its writer lock. Retry only that documented conflict.
	waitForRDADWriter(t, func() (*rdad.State, error) { return replay.Pump(ctx) })
	stable, err := replay.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, stable) {
		t.Fatal("replaying the protected result changed persisted state")
	}
	obs, err := replay.Reconcile(ctx, wp, a)
	if err != nil {
		t.Fatal(err)
	}
	var previous *rdad.State
	for i := 0; i < 2; i++ {
		delivered := waitForRDADWriter(t, func() (*rdad.State, error) { return replay.Observe(ctx, "same-receipt", wp, obs) })
		if !reflect.DeepEqual(after.Work, delivered.Work) || !reflect.DeepEqual(after.Requests, delivered.Requests) || after.Ledger != delivered.Ledger {
			t.Fatal("redelivery changed work, gate or ledger")
		}
		if previous != nil && !reflect.DeepEqual(previous, delivered) {
			t.Fatal("duplicate delivery changed persisted events or operations")
		}
		previous = delivered
	}
}

func waitForRDADWriter(t *testing.T, op func() (*rdad.State, error)) *rdad.State {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		state, err := op()
		if err == nil {
			return state
		}
		if !errors.Is(err, rdad.ErrBusy) || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startRecoveryServer(t *testing.T, configPath string) (done chan error, stop func()) {
	t.Helper()
	t.Setenv("ARUN_RDAD_CONFIG", configPath)
	t.Setenv("ARUN_AUTH_REQUIRED", "true")
	t.Setenv("ARUN_SESSION_SECRET", strings.Repeat("test", 12))
	server := NewServer(0)
	stopped := make(chan error, 1)
	go func() { stopped <- server.Start() }()
	shutdown := sync.OnceFunc(func() {
		timeout, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := server.Shutdown(timeout); err != nil {
			t.Error(err)
		}
		select {
		case <-stopped:
		case <-timeout.Done():
			t.Error("server shutdown timed out")
		}
	})
	t.Cleanup(shutdown)
	return stopped, shutdown
}
