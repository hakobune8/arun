// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/rdadtest/signedfixture"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func TestRDADNativeAssignmentLinux(t *testing.T) {
	if !native.Supported() {
		t.Skip("Native isolation unavailable")
	}
	cfg, path := recoveryConfig(t)
	useLinuxFixture(t, &cfg)
	saveRecoveryJSON(t, path, &cfg)
	c, err := (&Server{rdadPath: path}).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := startRDAD(ctx, &cfg, c, "start")
	if err != nil {
		t.Fatal(err)
	}
	w := st.Work[recoveryWP]
	if w.State != "awaiting_acceptance" || len(w.Attempts) != 1 || st.Ledger.Spent != 1 || st.Ledger.Reserved != 0 || len(st.Requests) != 1 {
		t.Fatalf("unexpected outcome: %+v", w)
	}
	a := &w.Attempts[0]
	wp := &cfg.Plan.Packages[0]
	if !a.Terminated || a.BaseSHA != wp.BaseSHA || a.CandidateSHA == "" || a.Verification == nil || a.Verification.Status != verify.Pass {
		t.Fatal("missing verified candidate")
	}
	events := map[string]int{}
	for i := range st.Events {
		e := &st.Events[i]
		if e.WP == w.ID {
			events[e.Action]++
		}
	}
	for _, name := range []string{"reserve_and_dispatch", "worker_terminal", "verified"} {
		if events[name] != 1 {
			t.Fatalf("events %v", events)
		}
	}
	req := verify.Request{Commit: a.CandidateSHA, ExecutionID: a.ID, AttemptID: a.ID}
	if err = c.CheckEvidence(ctx, wp.Contract, req, a.Verification.ManifestSHA256); err != nil {
		t.Fatal(err)
	}
	t.Logf("Linux contract %s, assignments=1 settled=1 verified=1 candidate=%s manifest=%s", wp.Contract.Version, a.CandidateSHA, a.Verification.ManifestSHA256)
}

func TestRDADNativeAssignmentStaleGeneration(t *testing.T) {
	f := newIssueFixture(t)
	cfg, path, r := registeredNativeFixture(t, strings.Repeat("b", 64))
	cfg.IndependentVerifier = signedfixture.Config(t)
	wp := &cfg.Plan.Packages[0]
	wp.Capabilities = append(wp.Capabilities, "verifier:"+cfg.IndependentVerifier.PublicKey)
	cfg.Archive = &archiveConfig{Endpoint: "fixture.invalid", Region: "local", Bucket: "original", RestoreBucket: "restored", Generation: 2, RepositoryID: 10, RetentionDays: 1, Operator: "owner"}
	saveRecoveryJSON(t, path, &cfg)
	saveRecoveryJSON(t, filepath.Join(cfg.NativeDirectory, "worker.json"), r)
	binding := bindingFor(&projectSpec{projectName: projectName{ID: "phase"}, Config: path, PlanningOnly: true}, &cfg)
	rec, err := f.s.readRemoteRecord(10)
	if err != nil {
		t.Fatal(err)
	}
	project := &rec.Generations[0]
	project.LegacyProjectID = binding.ID
	if err = f.s.saveRemoteProject(project); err != nil {
		t.Fatal(err)
	}
	c, err := f.s.phaseServer(&binding).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st, err := c.Start(context.Background(), "start")
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := os.ReadDir(filepath.Join(cfg.NativeDirectory, "jobs"))
	w := st.Work[recoveryWP]
	if err != nil || len(jobs) != 0 || len(w.Attempts) != 0 || st.Ledger.Reserved != 0 || !strings.Contains(w.Reason, "project generation") {
		t.Fatalf("stale generation: %+v, %v", w, err)
	}
}
