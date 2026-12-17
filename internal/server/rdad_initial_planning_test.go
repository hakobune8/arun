// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
)

func initialRequest(t *testing.T, s *Server, method, path string, data any, login string, id int64, expected int) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, "http://localhost/api/rdad/projects"+path, bytes.NewReader(body))
	session, err := json.Marshal(authUser{Login: login, GitHubID: id, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(signedCookie(sessionCookieName, string(session), time.Hour, s.auth.SessionSecret))
	out := httptest.NewRecorder()
	s.server.Handler.ServeHTTP(out, req)
	if out.Code != expected {
		t.Fatalf("%s %s as %s (%d): got %d %s, want %d", method, path, login, id, out.Code, out.Body, expected)
	}
	return out
}

func TestInitialPlanningRoutesAndLaunch(t *testing.T)  { exerciseInitialLaunch(t, "linux") }
func TestRDADNativeAssignmentStartDenied(t *testing.T) { exerciseInitialLaunch(t, "windows") }

func exerciseInitialLaunch(t *testing.T, target string) {
	const ownerID, readerID = 44, 45
	const remote = "/remotes/github-10"
	ctx := context.Background()
	f := newIssueFixture(t)
	f.bindRFC(10, "start")
	f.bindRFC(20, "other")
	f.grantRFC(10, 1)
	f.grantRFC(20, 1)
	f.call("POST", "/github-10/issues/read", "owner", issueInput{Generation: 2, OperationID: "start", Issue: "1"}, 200)
	f.call("POST", "/github-20/issues/read", "owner", issueInput{Generation: 2, OperationID: "other", Issue: "1"}, 200)

	cfg, path := recoveryConfig(t)
	cfg.StartKey = ""
	cfg.Plan.Packages[0].Contract.TargetOS = target
	cfg.ExecutionEnvironment = "隔離環境"
	saveRecoveryJSON(t, path, &cfg)
	_, cfgDigest, err := readRDADConfigSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	drafts := filepath.Join(filepath.Dir(path), "drafts")
	if err := os.Mkdir(drafts, 0o700); err != nil {
		t.Fatal(err)
	}
	catalog, err := f.s.currentRemoteCatalog()
	if err != nil {
		t.Fatal(err)
	}
	spec := projectSpec{projectName: projectName{ID: "initial-phase", Name: "Initial phase"}, Config: path, PlanningOnly: true}
	catalog.Projects = []projectSpec{spec}
	catalog.RemoteRepositories[0].Actors = []string{"owner", "reader"}
	owner := github.ProjectNotificationRecipient{UserID: ownerID, Login: "owner"}
	grant := &initialPlanningGrant{Generation: 2, Owner: owner, Drafts: drafts, Phase: spec.ID, Expires: time.Now().Add(time.Hour),
		Reviewers: []initialReviewer{{ProjectNotificationRecipient: github.ProjectNotificationRecipient{UserID: readerID, Login: "reader"},
			Versions: map[initialGateKind]string{initialContract: notificationHash("unassigned")}, Expires: time.Now().Add(time.Hour)}}}
	catalog.RemoteRepositories[0].Planning = grant
	save := func() { saveRecoveryJSON(t, catalog.path, catalog) }
	save()
	f.restart()
	f.s.rfcRunner = func(_ context.Context, req rfcRequest, received func() error) (rfcResult, error) {
		return fixtureRFCResult(&req, 1), received()
	}
	f.driveRFCs()
	otherRFC := f.rfc(20)
	rfc := f.rfc(10)
	rfcDecision := map[string]any{"generation": 2, "version": rfc.Version, "action": "adopt"}
	initialRequest(t, f.s, "POST", remote+"/rfc/decide", rfcDecision, "owner", 41, 403)
	initialRequest(t, f.s, "POST", remote+"/rfc/decide", rfcDecision, "owner", ownerID, 200)

	load := func() *remoteProject {
		t.Helper()
		rec, err := f.s.readRemoteRecord(10)
		if err != nil {
			t.Fatal(err)
		}
		return &rec.Generations[len(rec.Generations)-1]
	}
	drive := func() {
		t.Helper()
		if err := f.s.driveInitialPlanning(ctx, 10); err != nil {
			t.Fatal(err)
		}
	}
	project := load()
	originalGrant := &catalog.RemoteRepositories[0]
	subject, ok := project.planningSubject(originalGrant)
	if !ok {
		t.Fatal("missing adopted, repository-scoped subject")
	}
	writeDraft := func(kind initialGateKind, title, parent string, blockers []string) string {
		t.Helper()
		d := initialDraft{Schema: 1, Kind: kind, Subject: subject, Title: title,
			Summary: "概要", Outcome: "推奨判断", Impact: "判断の影響", SelfReview: "対象版と受入条件を点検済み", Blockers: blockers,
			Evidence: map[string]string{}, Contract: parent}
		for _, field := range initialEvidence[kind] {
			d.Evidence[field] = field + " の検証"
		}
		if kind == initialPlan {
			d.PhaseGrant = cfgDigest
			d.Work = []initialPlanWork{{ID: recoveryWP}}
		}
		saveRecoveryJSON(t, filepath.Join(drafts, string(kind)+".json"), &d)
		_, actual := loadInitialDraft(grant, kind, subject, parent)
		return actual
	}
	action := func(gate *initialGateRecord, decision string) initialPlanningAction {
		return initialPlanningAction{Generation: 2, RequestID: gate.Request, Version: gate.Version, Action: decision}
	}
	post := func(gate string, input initialPlanningAction, login string, id int64, expected int) {
		t.Helper()
		initialRequest(t, f.s, "POST", remote+"/planning/"+gate, input, login, id, expected)
	}
	notStarted := func() {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(cfg.Directory, "controller", "phase.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("controller opened before start: %v", err)
		}
		initialRequest(t, f.s, "GET", "/initial-phase/state", nil, "owner", ownerID, 404)
	}

	version := writeDraft(initialContract, "設計案", "", []string{"復旧条件の未確定"})
	writeDraft(initialPlan, "実装計画", version, nil)
	drive()
	first := load().Planning
	if first.Plan != nil || first.Contract.Version != version {
		t.Fatalf("preview bypassed Contract Gate: %+v", first)
	}
	post("contract", action(first.Contract, "approve"), "owner", ownerID, 409)
	requests, err := f.s.notificationRequests(ctx, load(), originalGrant, owner, time.Now())
	if err != nil || len(requests) != 1 || requests[0].ID != first.Contract.Request || requests[0].Kind != "initial_contract" {
		t.Fatalf("wrong pending request: %+v (%v)", requests, err)
	}
	version = writeDraft(initialContract, "設計改訂案", "", nil)
	planVersion := writeDraft(initialPlan, "実装改訂案", version, nil)
	drive()
	contract := load().Planning.Contract
	post("contract", action(contract, "approve"), "reader", readerID, 403)
	grant.Reviewers[0].Versions[initialContract] = contract.Version
	save()
	t.Run("delegated draft disappears at the earlier expiry", func(t *testing.T) {
		now := time.Now()
		reviewer := &authUser{Login: "reader", GitHubID: readerID, ExpiresAt: now.Add(time.Hour)}
		delegate := &grant.Reviewers[0]
		originalExpiry := delegate.Expires
		t.Cleanup(func() { delegate.Expires = originalExpiry; save() })
		delegate.Expires = now.Add(7 * time.Second)
		save()
		project := load()
		view := f.s.planningView(project, originalGrant, reviewer, now)
		if view == nil || view.Contract == nil || !view.Contract.CanDecide || view.Contract.Draft == nil ||
			!view.nextRefresh.Equal(delegate.Expires) || !delegate.Expires.Before(view.Contract.Expires) {
			t.Fatalf("delegated decision did not advertise the earlier expiry: %+v", view)
		}
		response := initialRequest(t, f.s, "GET", "/remotes", nil, "reader", readerID, 200)
		var listing struct {
			PlanningRefreshAfterMS int64 `json:"planningRefreshAfterMs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &listing); err != nil ||
			listing.PlanningRefreshAfterMS < 1 || listing.PlanningRefreshAfterMS > 7000 {
			t.Fatalf("listing did not schedule the delegated expiry: %+v (%v)", listing, err)
		}
		if view := f.s.planningView(project, originalGrant, reviewer, delegate.Expires); view != nil {
			t.Fatalf("expired delegation still has a planning view: %+v", view)
		}
	})
	post("contract", action(first.Contract, "approve"), "owner", ownerID, 409)
	post("contract", action(contract, "approve"), "owner", 41, 403)
	post("contract", action(contract, "approve"), "reader", readerID, 200)
	post("contract", action(contract, "approve"), "reader", readerID, 200)
	drive()
	old := load().Planning.Plan
	if old == nil || old.Version != planVersion {
		t.Fatalf("missing current plan: %+v", old)
	}
	version = writeDraft(initialContract, "設計最終案", "", nil)
	planVersion = writeDraft(initialPlan, "実装最終案", version, nil)
	drive()
	post("plan", action(old, "approve"), "owner", ownerID, 409)
	post("contract", action(load().Planning.Contract, "approve"), "owner", ownerID, 200)
	drive()
	state := load().Planning
	if len(state.History) != 3 || state.Plan == nil || state.Plan.Version != planVersion {
		t.Fatalf("missing old decisions or current plan: %+v", state)
	}
	post("plan", action(state.Plan, "approve"), "reader", readerID, 403)
	post("start", action(state.Plan, ""), "owner", ownerID, 409)
	initialRequest(t, f.s, "POST", "", map[string]string{"id": spec.ID}, "owner", ownerID, 403)
	notStarted()
	post("plan", action(state.Plan, "approve"), "owner", ownerID, 200)
	post("start", action(state.Plan, ""), "owner", ownerID, 403)

	grant.Start = &initialStartPolicy{PlanVersion: planVersion, Environment: "隔離環境", MaxBudget: cfg.Plan.Budget - 1,
		Operations: cfg.Plan.Operations, Expires: time.Now().Add(time.Minute)}
	save()
	post("start", action(state.Plan, ""), "owner", ownerID, 409)
	grant.Start.MaxBudget = cfg.Plan.Budget
	save()
	if target != "linux" {
		res := initialRequest(t, f.s, "POST", remote+"/planning/start", action(state.Plan, ""), "owner", ownerID, 409)
		got := load()
		if !bytes.Contains(res.Body.Bytes(), []byte("Linux")) || got.Planning.Start != nil || got.LegacyProjectID != "" {
			t.Fatalf("unsupported start: %s", res.Body)
		}
		notStarted()
		return
	}
	post("start", action(state.Plan, ""), "owner", ownerID, 200)
	notStarted()
	grant.Start.Environment = "changed after authorization"
	save()
	if err := f.s.driveInitialPlanning(ctx, 10); !errors.Is(err, rdad.ErrForbidden) {
		t.Fatalf("changed start authority returned %v", err)
	}
	notStarted()
	t.Run("held start expires without a replacement permission", func(t *testing.T) {
		now := time.Now()
		project := load()
		project.Planning.Start.Expires = now.Add(8 * time.Second)
		originalPolicy := grant.Start
		grant.Start = nil
		t.Cleanup(func() { grant.Start = originalPolicy })
		actor := &authUser{Login: "owner", GitHubID: ownerID, ExpiresAt: now.Add(time.Hour)}
		view := f.s.planningView(project, originalGrant, actor, now)
		if view == nil || view.State != "start_held" || view.Start.CanStart || !view.nextRefresh.Equal(project.Planning.Start.Expires) {
			t.Fatalf("held start did not advertise expiry: %+v", view)
		}
		view = f.s.planningView(project, originalGrant, actor, project.Planning.Start.Expires)
		if view == nil || view.State != "start_expired" || view.Start.CanStart {
			t.Fatalf("held start did not expire: %+v", view)
		}
	})
	grant.Start.Environment = cfg.ExecutionEnvironment
	save()
	expired := load()
	originalExpiry := expired.Planning.Start.Expires
	expired.Planning.Start.Expires = time.Now().Add(-time.Minute)
	if err := f.s.saveRemoteProject(expired); err != nil {
		t.Fatal(err)
	}
	if err := f.s.driveInitialPlanning(ctx, 10); !errors.Is(err, rdad.ErrForbidden) {
		t.Fatalf("expired start authority returned %v", err)
	}
	notStarted()
	expired.Planning.Start.Expires = originalExpiry
	if err := f.s.saveRemoteProject(expired); err != nil {
		t.Fatal(err)
	}
	post("start", action(state.Plan, ""), "owner", ownerID, 200)
	f.restart()
	drive()

	started := load()
	if started.Planning.Start == nil || started.Planning.Start.StartedAt == nil || started.LegacyProjectID != spec.ID {
		t.Fatalf("dropped authorized start after restart: %+v", started.Planning)
	}
	observed := f.rfc(20)
	if observed.State != otherRFC.State || observed.Version != otherRFC.Version || f.gh.posts != 0 {
		t.Fatalf("changed the second project or wrote to GitHub: %+v, %d", observed, f.gh.posts)
	}
	initialRequest(t, f.s, "GET", "/initial-phase/state", nil, "owner", 41, 404)
	initialRequest(t, f.s, "GET", "/initial-phase/state", nil, "owner", ownerID, 200)
	binding, err := f.s.projects.registered(&spec)
	if err != nil {
		t.Fatal(err)
	}
	controller, err := f.s.phaseServer(binding).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := controller.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := snapshot.Operations[started.Planning.Start.Operation]; !ok || len(snapshot.Operations) != 1 || snapshot.Work[recoveryWP] == nil {
		t.Fatalf("wrong start operation or work: %+v", snapshot)
	}

	// Simulate a restart after the controller committed but before the project
	// recorded that start. An expired new start cannot execute; the existing
	// operation must remain visible and must not run again.
	started.Planning.Start.StartedAt = nil
	started.Planning.Start.Expires = time.Now().Add(-time.Minute)
	if err := f.s.saveRemoteProject(started); err != nil {
		t.Fatal(err)
	}
	f.restart()
	drive()
	recovered := load().Planning.Start
	post("start", action(state.Plan, ""), "owner", ownerID, 200)
	snapshot, err = controller.Snapshot()
	if err != nil || recovered.StartedAt == nil || len(snapshot.Operations) != 1 {
		t.Fatalf("lost or repeated the committed start after expiry: %+v (%v)", recovered, err)
	}
}
