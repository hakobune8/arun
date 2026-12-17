// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func installDispatchFixture(t *testing.T) (rdadConfig, string, codexRegistration) {
	t.Helper()
	cfg, path := recoveryConfig(t)
	cfg.CodexDirectory = filepath.Join(filepath.Dir(path), "worker")
	for _, dir := range []string{cfg.CodexDirectory, filepath.Join(cfg.CodexDirectory, "jobs"), filepath.Join(cfg.CodexDirectory, "results")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Plan.Packages[0].Capabilities = []string{"engine:codex", "worker:pilot-test", "sdk:go", "gui"}
	r := codexRegistration{Worker: "pilot-test", Protocol: 1, Engine: "codex", OS: runtime.GOOS, Capabilities: []string{"isolated", "sdk:go", "gui"}, Expires: time.Now().Add(time.Hour)}
	return cfg, path, r
}

func waitForDispatchState(t *testing.T, c *rdad.Controller, want func(*rdad.State) bool) *rdad.State {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var st *rdad.State
	var err error
	for time.Now().Before(deadline) {
		st, err = c.Snapshot()
		if err == nil && want(st) {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st != nil {
		t.Fatalf("unexpected work state: %+v; ledger %+v", st.Work[recoveryWP], st.Ledger)
	}
	t.Fatalf("missing phase: %v", err)
	return nil
}

func TestRDADDispatchBindsCodexResult(t *testing.T) {
	cfg, path, reg := installDispatchFixture(t)
	saveRecoveryJSON(t, filepath.Join(cfg.CodexDirectory, "worker.json"), reg)
	saveRecoveryJSON(t, path, cfg)
	observer, err := (&Server{rdadPath: path}).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, shutdown := startRecoveryServer(t, path)
	pending := waitForDispatchState(t, observer, func(st *rdad.State) bool { return st.Work[recoveryWP].State == "reconciling" })
	w := pending.Work[recoveryWP]
	if len(w.Attempts) != 1 || pending.Ledger.Reserved != 1 || pending.Ledger.Spent != 0 {
		t.Fatal("missing single pending dispatch")
	}
	a := w.Attempts[0]
	jobs := filepath.Join(cfg.CodexDirectory, "jobs")
	entries, err := os.ReadDir(jobs)
	if err != nil || len(entries) != 1 {
		t.Fatalf("jobs: %v %v", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(jobs, a.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var job rdad.Dispatch
	if err = json.Unmarshal(data, &job); err != nil {
		t.Fatal(err)
	}
	digest, err := verify.ContractDigest(cfg.Plan.Packages[0].Contract)
	if err != nil {
		t.Fatal(err)
	}
	if job.WP != recoveryWP || job.PlanSHA256 != pending.PlanSHA256 || job.ContractSHA256 != digest || job.Request.BaseSHA != cfg.Plan.Packages[0].BaseSHA || job.Generation != a.Generation || job.Reserved != a.Reserved || !job.Expires.Equal(cfg.Plan.Expires) {
		t.Fatalf("wrong dispatch binding: %+v", job)
	}
	vault := native.Adapter{SourceRepo: cfg.Repository, StoreDir: filepath.Join(cfg.Directory, "native")}
	m := codexMailbox{directory: cfg.CodexDirectory, gitDir: vault.GitDir()}
	if err = m.Start(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	changed := job
	changed.Goal = "different-input"
	if err = m.Start(context.Background(), changed); err == nil {
		t.Fatal("changed job replaced immutable dispatch")
	}
	shutdown()
	// This test broker stages the synthetic candidate, then publishes its measured
	// result. A real model is unnecessary to exercise ARUN's side of the exchange.
	git := func(args ...string) string {
		t.Helper()
		// #nosec G204 -- the test supplies Git arguments for its temporary fixture repository.
		cmd := exec.Command("git", append([]string{"-C", cfg.Repository, "-c", "commit.gpgsign=false", "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err = os.WriteFile(filepath.Join(cfg.Repository, "result.txt"), []byte(recoveryContent), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "result.txt")
	git("commit", "-qm", "candidate")
	sha := git("rev-parse", "HEAD")
	git("push", vault.GitDir(), "HEAD:refs/heads/test-broker-candidate")
	receipt := map[string]any{"jobSHA256": strings.Repeat("0", 64), "terminal": true, "candidateSHA": sha, "units": 1}
	resultPath := filepath.Join(cfg.CodexDirectory, "results", a.ID+".json")
	saveRecoveryJSON(t, resultPath, receipt)
	if _, err = m.Observe(context.Background(), recoveryWP, a); err == nil {
		t.Fatal("foreign result matched this job")
	}
	receipt["jobSHA256"] = fmt.Sprintf("%x", sha256.Sum256(data))
	receipt["candidateSHA"] = job.Request.BaseSHA
	saveRecoveryJSON(t, resultPath, receipt)
	if _, err = m.Observe(context.Background(), recoveryWP, a); err == nil {
		t.Fatal("wrong base lineage accepted")
	}
	git("reset", "--soft", job.Request.BaseSHA)
	if err = os.WriteFile(filepath.Join(cfg.Repository, "other"), []byte("unapproved"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "other")
	git("commit", "-qm", "out-of-scope candidate")
	git("push", vault.GitDir(), "HEAD:refs/heads/test-broker-other")
	receipt["candidateSHA"] = git("rev-parse", "HEAD")
	saveRecoveryJSON(t, resultPath, receipt)
	if _, err = m.Observe(context.Background(), recoveryWP, a); err == nil {
		t.Fatal("out-of-scope edit accepted")
	}
	receipt["candidateSHA"] = sha
	saveRecoveryJSON(t, resultPath, receipt)
	startRecoveryServer(t, path)
	final := waitForDispatchState(t, observer, func(st *rdad.State) bool { return len(st.Requests) == 1 })
	accepted := final.Work[recoveryWP].Attempts
	if len(accepted) != 1 || accepted[0].CandidateSHA != sha || accepted[0].Verification == nil || accepted[0].Verification.Status != verify.Pass || final.Ledger.Spent != 1 || final.Ledger.Reserved != 0 {
		t.Fatal("candidate, verification, or measured usage differs")
	}
}

func TestRDADDispatchGuards(t *testing.T) {
	tests := []struct {
		name, reason string
		change       func(*rdadConfig, *codexRegistration)
	}{
		{"unregistered", "execution adapter unavailable", func(c *rdadConfig, _ *codexRegistration) { c.CodexDirectory = "" }},
		{"unsupported-engine", "execution adapter unavailable", func(c *rdadConfig, _ *codexRegistration) { c.Plan.Packages[0].Capabilities[0] = "engine:unavailable" }},
		{"worker", "worker identity", func(_ *rdadConfig, r *codexRegistration) { r.Worker = "other" }},
		{"os", "worker OS", func(_ *rdadConfig, r *codexRegistration) { r.OS = "another-os" }},
		{"sdk", "lacks sdk", func(_ *rdadConfig, r *codexRegistration) { r.Capabilities = []string{"isolated", "gui"} }},
		{"gui", "lacks gui", func(_ *rdadConfig, r *codexRegistration) { r.Capabilities = []string{"isolated", "sdk:go"} }},
		{"isolation", "isolation unavailable", func(_ *rdadConfig, r *codexRegistration) { r.Capabilities = []string{"sdk:go", "gui"} }},
		{"expired-worker", "expired", func(_ *rdadConfig, r *codexRegistration) { r.Expires = time.Now().Add(-time.Hour) }},
		{"authority", "does not permit build", func(c *rdadConfig, _ *codexRegistration) { c.Plan.Operations = []string{"verify", "decide"} }},
		{"budget", "budget unavailable", func(c *rdadConfig, _ *codexRegistration) { c.Plan.Packages[0].Attempts[0].Units = c.Plan.Budget + 1 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, path, r := installDispatchFixture(t)
			dir := cfg.CodexDirectory
			tc.change(&cfg, &r)
			saveRecoveryJSON(t, filepath.Join(dir, "worker.json"), r)
			saveRecoveryJSON(t, path, cfg)
			c, err := (&Server{rdadPath: path}).rdadController(cfg)
			if err != nil {
				t.Fatal(err)
			}
			startRecoveryServer(t, path)
			st := waitForDispatchState(t, c, func(s *rdad.State) bool { return s.Work[recoveryWP].State == "blocked" })
			w := st.Work[recoveryWP]
			if !strings.Contains(w.Reason, tc.reason) || len(w.Attempts) != 0 || st.Ledger.Reserved != 0 || st.Ledger.Spent != 0 {
				t.Fatalf("wrong hold: %+v", w)
			}
			entries, err := os.ReadDir(filepath.Join(dir, "jobs"))
			if err != nil || len(entries) != 0 {
				t.Fatalf("unexpected dispatch: %v %v", entries, err)
			}
		})
	}
}

func TestRDADDispatchNative(t *testing.T) {
	if !native.Supported() {
		t.Skip("Native worker isolation unavailable")
	}
	cfg, path, r := installDispatchFixture(t)
	cfg.Plan.Packages[0].Capabilities = []string{"engine:native", "isolated", "filesystem"}
	if runtime.GOOS != "linux" {
		useLinuxFixture(t, &cfg)
	}
	saveRecoveryJSON(t, filepath.Join(cfg.CodexDirectory, "worker.json"), r)
	saveRecoveryJSON(t, path, cfg)
	observer, err := (&Server{rdadPath: path}).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	startRecoveryServer(t, path)
	state := waitForDispatchState(t, observer, func(s *rdad.State) bool { return len(s.Requests) == 1 })
	attempts := state.Work[recoveryWP].Attempts
	if len(attempts) != 1 || state.Ledger.Spent != 1 || state.Ledger.Reserved != 0 {
		t.Fatal("expected one settled Native dispatch")
	}
	adapter := native.Adapter{SourceRepo: cfg.Repository, StoreDir: filepath.Join(cfg.Directory, "native")}
	handle, err := adapter.ObserveHandle(context.Background(), attempts[0].ID)
	if err != nil || !handle.Terminal || handle.CandidateSHA == "" || handle.CandidateSHA != attempts[0].CandidateSHA || attempts[0].Verification == nil || attempts[0].Verification.Status != verify.Pass {
		t.Fatalf("Native handle and verified candidate differ: %+v %v", handle, err)
	}
	jobs, err := os.ReadDir(filepath.Join(cfg.CodexDirectory, "jobs"))
	if err != nil || len(jobs) != 0 {
		t.Fatalf("Native request appeared in Codex exchange: %v %v", jobs, err)
	}
}

func TestRDADDispatchExpiredGrant(t *testing.T) {
	cfg, path, r := installDispatchFixture(t)
	cfg.Plan.Expires = time.Now().Add(-time.Second)
	saveRecoveryJSON(t, path, cfg)
	saveRecoveryJSON(t, filepath.Join(cfg.CodexDirectory, "worker.json"), r)
	c, err := (&Server{rdadPath: path}).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = startRDAD(context.Background(), &cfg, c, cfg.StartKey); !errors.Is(err, rdad.ErrForbidden) {
		t.Fatalf("expired phase: %v", err)
	}
	if _, err = c.Snapshot(); !errors.Is(err, rdad.ErrNotStarted) {
		t.Fatalf("expired phase created state: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(cfg.CodexDirectory, "jobs"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("expired grant dispatched: %v %v", entries, err)
	}
}
