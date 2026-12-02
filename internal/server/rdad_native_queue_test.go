// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

func TestRDADNativeQueueWaitsForProjectRegistration(t *testing.T) {
	f := newIssueFixture(t)
	cfg, path, worker := registeredNativeFixture(t, notificationHash("worker"))
	saveRecoveryJSON(t, path, cfg)
	catalog, err := f.s.currentRemoteCatalog()
	if err != nil {
		t.Fatal(err)
	}
	catalog.Projects = []projectSpec{{projectName: projectName{ID: "unregistered", Name: "Unregistered"}, Config: path}}
	saveRecoveryJSON(t, catalog.path, catalog)
	if _, err := NativeReceiver(path, worker.Worker, worker.BinarySHA256); !errors.Is(err, errProjectNotRegistered) {
		t.Fatalf("expected pending registration, got %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := RunRegisteredNativeQueue(ctx, path, worker.Worker, worker.BinarySHA256, filepath.Join(cfg.Directory, "unused.sock"), time.Second); err != nil {
		t.Fatalf("idle queue exited with an error: %v", err)
	}
}

func TestRDADNativeQueueFromInitialGates(t *testing.T) {
	nativeSocket, nativeSHA := os.Getenv("ARUN_TEST_NATIVE_QUEUE_SOCKET"), os.Getenv("ARUN_TEST_NATIVE_SHA256")
	verifySocket, verifyKey := os.Getenv("ARUN_TEST_VERIFIER_SOCKET"), os.Getenv("ARUN_TEST_VERIFIER_PUBLIC_KEY")
	verifyClient := os.Getenv("ARUN_TEST_VERIFY_SOCKET_CLIENT")
	if nativeSocket == "" || nativeSHA == "" || verifySocket == "" || verifyKey == "" || verifyClient == "" {
		t.Skip("requires isolated Native and independent verifier sockets supplied by the operator")
	}
	const ownerID = 44
	const remote = "/remotes/github-10"
	f := newIssueFixture(t)
	f.bindRFC(10, "fixture-native")
	f.grantRFC(10, 1)
	f.call("POST", "/github-10/issues/read", "owner", issueInput{Generation: 2, OperationID: "fixture-native", Issue: "1"}, 200)
	cfg, path, worker := registeredNativeFixture(t, nativeSHA)
	cfg.StartKey, cfg.ExecutionEnvironment = "", "isolated-test"
	cfg.IndependentVerifier = &verifylink.Config{Executable: verifyClient, Args: []string{"-connect", verifySocket}, PublicKey: verifyKey, TargetOS: "linux"}
	cfg.Plan.Packages[0].Capabilities = append(cfg.Plan.Packages[0].Capabilities, "verifier:"+verifyKey)
	saveRecoveryJSON(t, filepath.Join(cfg.NativeDirectory, "worker.json"), worker)
	saveRecoveryJSON(t, path, cfg)
	_, cfgDigest, err := readRDADConfigSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := f.s.currentRemoteCatalog()
	if err != nil {
		t.Fatal(err)
	}
	drafts := filepath.Join(filepath.Dir(path), "drafts")
	if err := os.Mkdir(drafts, 0o700); err != nil {
		t.Fatal(err)
	}
	spec := projectSpec{projectName: projectName{ID: "initial-native", Name: "Initial Native"}, Config: path, PlanningOnly: true}
	catalog.Projects = []projectSpec{spec}
	grant := &initialPlanningGrant{Generation: 2, Owner: github.ProjectNotificationRecipient{UserID: ownerID, Login: "owner"}, Drafts: drafts, Phase: spec.ID, Expires: time.Now().Add(time.Hour)}
	catalog.RemoteRepositories[0].Planning = grant
	saveRecoveryJSON(t, catalog.path, catalog)
	f.restart()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunRegisteredNativeQueue(ctx, path, worker.Worker, nativeSHA, nativeSocket, 15*time.Second)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	f.s.rfcRunner = func(_ context.Context, req rfcRequest, received func() error) (rfcResult, error) {
		return fixtureRFCResult(&req, 1), received()
	}
	f.driveRFCs()
	initialRequest(t, f.s, "POST", remote+"/rfc/decide", map[string]any{"generation": 2, "version": f.rfc(10).Version, "action": "adopt"}, "owner", ownerID, 200)
	load := func() *remoteProject {
		t.Helper()
		record, err := f.s.readRemoteRecord(10)
		if err != nil {
			t.Fatal(err)
		}
		return &record.Generations[len(record.Generations)-1]
	}
	subject, ok := load().planningSubject(&catalog.RemoteRepositories[0])
	if !ok {
		t.Fatal("adopted RFC did not bind planning")
	}
	parent := ""
	for _, kind := range []initialGateKind{initialContract, initialPlan} {
		draft := initialDraft{Schema: 1, Kind: kind, Subject: subject, Title: string(kind), Summary: "概要", Outcome: "推奨判断",
			Impact: "判断の影響", SelfReview: "確認済み", Evidence: map[string]string{}, Contract: parent}
		for _, field := range initialEvidence[kind] {
			draft.Evidence[field] = field + " を確認"
		}
		if kind == initialPlan {
			draft.PhaseGrant = cfgDigest
			draft.Work = []initialPlanWork{{ID: recoveryWP}}
		}
		saveRecoveryJSON(t, filepath.Join(drafts, string(kind)+".json"), &draft)
		if err := f.s.driveInitialPlanning(ctx, 10); err != nil {
			t.Fatal(err)
		}
		state := load().Planning
		if state == nil {
			t.Fatalf("missing planning state for %s", kind)
		}
		gate := state.Contract
		if kind == initialPlan {
			gate = state.Plan
		}
		if gate == nil {
			t.Fatalf("missing decision request for %s", kind)
		}
		initialRequest(t, f.s, "POST", remote+"/planning/"+string(kind), initialPlanningAction{Generation: 2, RequestID: gate.Request, Version: gate.Version, Action: "approve"}, "owner", ownerID, 200)
		parent = gate.Version
	}
	planning := load().Planning
	grant.Start = &initialStartPolicy{PlanVersion: planning.Plan.Version, Environment: cfg.ExecutionEnvironment, MaxBudget: cfg.Plan.Budget,
		Operations: cfg.Plan.Operations, Expires: time.Now().Add(time.Hour)}
	saveRecoveryJSON(t, catalog.path, catalog)
	initialRequest(t, f.s, "POST", remote+"/planning/start", initialPlanningAction{Generation: 2, RequestID: planning.Plan.Request, Version: planning.Plan.Version}, "owner", ownerID, 200)
	if err := f.s.driveInitialPlanning(ctx, 10); err != nil {
		t.Fatal(err)
	}
	binding, err := f.s.projects.registered(&spec)
	if err != nil {
		t.Fatal(err)
	}
	controller, err := f.s.phaseServer(binding).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	state := waitForDispatchState(t, controller, func(s *rdad.State) bool { return len(s.Requests) == 1 })
	work := state.Work[recoveryWP]
	if len(work.Attempts) != 1 || work.Attempts[0].Verification == nil || work.Attempts[0].Verification.Status != verify.Pass || state.Ledger.Reserved != 0 || state.Ledger.Spent != 1 {
		t.Fatalf("wrong Native execution or verification: %+v, %+v", work, state.Ledger)
	}
	for _, req := range state.Requests {
		answer := rdad.Answer{RequestID: req.ID, Target: req.Target, Action: "approve"}
		initialRequest(t, f.s, "POST", "/initial-native/decide", answer, "owner", ownerID, 200)
		f.restart()
		accepted := waitForDispatchState(t, controller, func(s *rdad.State) bool {
			gate := s.Requests[req.ID]
			return gate != nil && gate.Decision != nil
		})
		if accepted.Requests[req.ID].Decision.Actor != "owner" || len(accepted.Work[recoveryWP].Attempts) != 1 || accepted.Ledger != state.Ledger || f.gh.posts != 0 {
			t.Fatal("approval replay changed work, decision, or ledger")
		}
	}
}
