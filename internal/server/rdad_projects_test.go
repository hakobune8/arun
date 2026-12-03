// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func projectRequest(s *Server, method, op, body, actor string) *httptest.ResponseRecorder {
	return projectRequestAs(s, method, op, body, actor, 0)
}

func projectRequestAs(s *Server, method, op, body, actor string, githubID int64) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://localhost/api/rdad/projects"+op, strings.NewReader(body))
	if actor != "" {
		data, _ := json.Marshal(authUser{Login: actor, GitHubID: githubID, ExpiresAt: time.Now().Add(time.Hour)})
		r.AddCookie(signedCookie(sessionCookieName, string(data), 3600, s.auth.SessionSecret))
	}
	w := httptest.NewRecorder()
	s.server.Handler.ServeHTTP(w, r)
	return w
}

func TestRDADProjectRegistrationAndVisibility(t *testing.T) {
	root, err := filepath.EvalSymlinks(rdadtest.PrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(root, "registry")
	if err := os.Mkdir(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	a, pathA := recoveryConfig(t)
	b, pathB := recoveryConfig(t)
	a.StartKey = ""
	b.StartKey = ""
	later := a.Plan.Packages[0]
	later.ID = "later"
	later.DependsOn = []string{recoveryWP}
	a.Plan.Packages = append(a.Plan.Packages, later)
	a.Plan.Delegates = []rdad.Delegation{{Actor: "reader", WP: recoveryWP, Operations: []string{"view"}, Expires: time.Now().Add(time.Hour)}}
	saveRecoveryJSON(t, pathA, &a)
	saveRecoveryJSON(t, pathB, &b)
	catalog := projectCatalog{Directory: registry, Registrars: []string{"registrar"}, Projects: []projectSpec{
		{projectName: projectName{ID: "a", Name: "A"}, Config: pathA}, {projectName: projectName{ID: "b", Name: "B"}, Config: pathB},
	}}
	path := filepath.Join(root, "catalog.json")
	saveRecoveryJSON(t, path, &catalog)
	t.Setenv("ARUN_RDAD_CONFIG", "")
	t.Setenv("ARUN_RDAD_PROJECTS", path)
	makeServer := func() *Server {
		s := NewServer(4321)
		t.Cleanup(s.rdadCancel)
		if s.projectSetupErr != nil {
			t.Fatal(s.projectSetupErr)
		}
		s.auth.Required = true
		s.auth.SessionSecret = "local-project-registration-test"
		return s
	}
	s := makeServer()
	call := func(method, op, body, actor string, code int) *httptest.ResponseRecorder {
		t.Helper()
		w := projectRequest(s, method, op, body, actor)
		if w.Code != code {
			t.Fatalf("%s %s as %s: %d %s (want %d)", method, op, actor, w.Code, w.Body, code)
		}
		return w
	}
	list := func(actor string) projectList {
		t.Helper()
		var result projectList
		if err := json.Unmarshal(call("GET", "", "", actor, 200).Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	call("GET", "", "", "", 401)
	if len(list("registrar").Candidates) != 2 || len(list("owner").Candidates) != 0 {
		t.Fatal("registration choices not scoped")
	}
	call("POST", "", `{"id":"a"}`, "owner", 403)
	call("POST", "", `{"id":"a","config":"/not-allowed"}`, "registrar", 400)
	call("POST", "", `{"id":"unknown"}`, "registrar", 404)
	// Replays and concurrent registrations publish one immutable binding per ID.
	var group sync.WaitGroup
	for _, id := range []string{"a", "b", "a", "b"} {
		group.Add(1)
		go func(id string) {
			defer group.Done()
			w := projectRequest(s, "POST", "", `{"id":"`+id+`"}`, "registrar")
			if w.Code != 200 {
				t.Errorf("register: %d %s", w.Code, w.Body)
			}
		}(id)
	}
	group.Wait()
	if rows := list("registrar"); len(rows.Candidates) != 0 || len(rows.Projects) != 0 {
		t.Fatalf("registration conveyed other rights: %+v", rows)
	}
	if rows := list("reader").Projects; len(rows) != 1 || rows[0].ID != "a" || rows[0].CanStart || rows[0].Status != "not_started" {
		t.Fatalf("reader view: %+v", rows)
	} else if !slices.Equal(rows[0].Work, []projectWork{{ID: recoveryWP, Status: "not_started"}}) || rows[0].Total != 1 {
		t.Fatalf("reader plan scope: %+v", rows[0])
	}
	call("GET", "/a/overview", "", "reader", 200)
	call("GET", "/b/overview", "", "reader", 404)
	call("POST", "/a/start", `{"key":"k"}`, "reader", 403)
	call("GET", "/a/state", "", "owner", 404)
	s.rdadCancel()
	s = makeServer()
	if rows := list("owner").Projects; len(rows) != 2 || !rows[0].CanStart || !rows[1].CanStart {
		t.Fatalf("restart lost projects: %+v", rows)
	} else if !slices.Equal(rows[0].Work, []projectWork{{ID: recoveryWP, Status: "not_started"}, {ID: later.ID, Status: "not_started"}}) {
		t.Fatalf("owner plan order: %+v", rows[0])
	}
	// Corruption affects only the authorized project. Unavailable content must
	// not turn other projects into failures or expose a hidden project's name.
	if err := os.WriteFile(filepath.Join(b.Directory, "controller", "phase.json"), []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rows := list("owner").Projects; len(rows) != 2 || rows[0].Status != "not_started" || rows[1].Status != "unavailable" {
		t.Fatalf("partial error lost: %+v", rows)
	}
	if rows := list("reader").Projects; len(rows) != 1 || rows[0].ID != "a" {
		t.Fatalf("hidden partial error leaked: %+v", rows)
	}
	// An offline volume leaves the protected ACL readable; a missing grant
	// cannot establish current view authority.
	removed := b.Directory + ".offline"
	if err := os.Rename(b.Directory, removed); err != nil {
		t.Fatal(err)
	}
	if rows := list("owner").Projects; len(rows) != 2 || rows[1].Status != "unavailable" {
		t.Fatalf("offline project: %+v", rows)
	}
	if rows := list("reader").Projects; len(rows) != 1 || rows[0].ID != "a" {
		t.Fatal("offline project leaked")
	}
	if err := os.Rename(removed, b.Directory); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(pathB, pathB+".offline"); err != nil {
		t.Fatal(err)
	}
	if rows := list("owner").Projects; len(rows) != 1 || rows[0].ID != "a" {
		t.Fatal("unreadable permissions exposed a project")
	}
	if err := os.Rename(pathB+".offline", pathB); err != nil {
		t.Fatal(err)
	}
	a.Plan.Delegates[0].Revoked = true
	saveRecoveryJSON(t, pathA, &a)
	if rows := list("reader").Projects; len(rows) != 0 {
		t.Fatalf("revoked rows: %+v", rows)
	}
	call("GET", "/a/state", "", "reader", 404)
	// A later grant cannot redirect A's registration into B's state.
	a.Directory = b.Directory
	saveRecoveryJSON(t, pathA, &a)
	call("POST", "/a/start", `{"key":"k"}`, "owner", 404)
	if data, err := os.ReadFile(filepath.Join(b.Directory, "controller", "phase.json")); err != nil || string(data) != "invalid" {
		t.Fatal("other project changed")
	}
}

func TestRDADProjectDecisionSummary(t *testing.T) {
	now := time.Now()
	user := &authUser{Login: "judge", ExpiresAt: now.Add(time.Hour)}
	p := rdad.Plan{Owner: "owner", Expires: now.Add(2 * time.Hour), Operations: []string{"decide"},
		Packages: []rdad.Package{{ID: "W1"}, {ID: "W2"}, {ID: "W3"}}, Delegates: []rdad.Delegation{
			{Actor: "judge", WP: "W2", Operations: []string{"decide"}, Expires: now.Add(time.Minute)},
		}}
	req := &rdad.GateRequest{ID: "gate-2", WP: "W2", State: "pending", Expires: p.Expires}
	if deadline := effectiveDecisionExpiry(req, &p, user); !deadline.Equal(p.Delegates[0].Expires) {
		t.Fatalf("decision deadline %v", deadline)
	}
	index := 0
	st := &rdad.State{Work: map[string]*rdad.Work{"W1": {ID: "W1", State: "accepted"}, "W2": {ID: "W2", State: "awaiting_acceptance", RequestID: req.ID, ContractIndex: &index}}, Requests: map[string]*rdad.GateRequest{req.ID: req}}
	check := func(reason string) {
		t.Helper()
		row := projectProgress{}
		row.summarize(st, &p, user)
		if row.Completed != 1 || row.Total != 2 || row.CurrentWP != "W2" || row.Status != "stopped" || row.NextActor != "owner" || len(row.Decisions) != 0 || row.Reason != reason {
			t.Fatalf("summary %+v", row)
		}
		if !slices.Equal(row.Work, []projectWork{{ID: "W1", Status: "complete"}, {ID: "W2", Status: "stopped"}}) {
			t.Fatalf("work progress: %+v", row.Work)
		}
		if gate := plannedGate(&p, &p.Packages[1], st, now); gate.Trigger != "blocked" || gate.RequestID != "" || gate.Expires != nil {
			t.Fatalf("overview presents unavailable request: %+v", gate)
		}
	}
	check("Decision target is no longer current")
	p.Operations = nil
	check("Decisions are disabled for this phase")
	req.Expires = now.Add(-time.Second)
	check("Decision permission expired or was revoked")
	req.Expires, req.State = p.Expires, "revoked"
	check("Decision permission expired or was revoked")
	req.State, p.Revoked = "pending", true
	check("Decision permission expired or was revoked")
	p.Revoked, p.Expires = false, now.Add(-time.Second)
	check("Decision permission expired or was revoked")
}

func TestProjectSummarySurfacesAllCurrentOwnerProposals(t *testing.T) {
	now := time.Now()
	plan := rdad.Plan{Owner: "owner", Expires: now.Add(time.Hour)}
	state := &rdad.State{Work: map[string]*rdad.Work{}}
	add := func(wp, stop, requestStop, status string) {
		plan.Packages = append(plan.Packages, rdad.Package{ID: wp})
		state.Work[wp] = &rdad.Work{
			ID: wp, State: "blocked", StopID: stop,
			RecoveryRequest: &rdad.RecoveryRequest{
				RecoveryJob: rdad.RecoveryJob{WP: wp, StopID: requestStop, RequestedAt: now}, Status: status,
			},
		}
	}
	add("W1", "s1", "s1", "proposal")
	add("W2", "s2", "s2", "proposal")
	add("W3", "s3", "previous", "proposal")
	add("W4", "s4", "s4", "received")
	summary := func(login string) projectProgress {
		var row projectProgress
		row.summarize(state, &plan, &authUser{Login: login, ExpiresAt: plan.Expires})
		return row
	}
	owner := summary("Owner")
	if strings.Join(owner.ProposalReviews, ",") != "W1,W2" || !owner.HasPendingRecovery || len(owner.Decisions) != 0 || owner.Status != "decision_required" || owner.CurrentWP != "W1" || owner.RecoveryRequest.WP != "W1" {
		t.Fatalf("owner summary: %+v", owner)
	}
	reader := summary("reader")
	if len(reader.ProposalReviews) != 0 || len(reader.Decisions) != 0 {
		t.Fatalf("reader actions: %+v", reader)
	}
	plan.Revoked = true
	if revoked := summary("owner"); len(revoked.ProposalReviews) != 0 {
		t.Fatalf("revoked actions: %+v", revoked)
	}
	for _, w := range state.Work {
		w.State = "accepted"
		w.RecoveryRequest = nil
	}
	state.Work["W2"].RecoveryRequest = &rdad.RecoveryRequest{RecoveryJob: rdad.RecoveryJob{WP: "W2", RequestedAt: now}, Status: "resumed"}
	done := summary("owner")
	if done.Status != "complete" || done.HasPendingRecovery || done.RecoveryRequest == nil || done.RecoveryRequest.WP != "W2" {
		t.Fatalf("completed project history: %+v", done)
	}
}

func TestProjectSummaryTracksPlanPreparationAcrossVisibleWork(t *testing.T) {
	now := time.Now()
	plan := rdad.Plan{Owner: "owner", Expires: now.Add(time.Hour), Packages: []rdad.Package{{ID: "A"}, {ID: "B"}}}
	state := &rdad.State{Work: map[string]*rdad.Work{}}
	for i := range plan.Packages {
		id := plan.Packages[i].ID
		state.Work[id] = &rdad.Work{ID: id, State: "blocked", StopID: "stop-" + id, RecoveryRequest: &rdad.RecoveryRequest{
			RecoveryJob: rdad.RecoveryJob{WP: id, StopID: "stop-" + id, Agent: "worker"}, Status: "proposal", Review: &rdad.RecoveryProposalReview{Action: "approve"},
		}}
	}
	summary := func() projectProgress {
		var row projectProgress
		row.summarize(state, &plan, &authUser{Login: "owner", ExpiresAt: plan.Expires})
		return row
	}
	if row := summary(); !row.HasPendingRecovery || row.NextActor != "worker" || len(row.ProposalReviews) != 0 {
		t.Fatalf("existing approval awaiting draft assignment: %+v", row)
	}
	state.Work["B"].RecoveryRequest.Preparation = &rdad.RecoveryPreparation{Status: "draft"}
	if row := summary(); !row.HasPendingRecovery || row.NextActor != "owner" || row.CurrentWP != "B" || strings.Join(row.PreparedPlans, ",") != "B" || len(row.Decisions) != 0 {
		t.Fatalf("draft review across WPs: %+v", row)
	}
	state.Work["B"].StopID = "different"
	if row := summary(); len(row.PreparedPlans) != 0 {
		t.Fatalf("superseded draft remains current: %+v", row)
	}
}

func TestCurrentRevisionLinkUsesThePendingCandidate(t *testing.T) {
	now := time.Now()
	work := &rdad.Work{ID: "W", State: "awaiting_acceptance", PlanRevision: &rdad.PlanRevision{
		WP: "W", Status: "resumed", ApprovedAt: &now, NewPlanSHA256: "plan", RevisionDigest: "revision",
		CandidateSHA: "candidate", ManifestSHA256: "manifest",
	}}
	request := &rdad.GateRequest{ID: "gate", Target: rdad.GateTarget{CandidateSHA: "candidate", ManifestSHA256: "manifest"}}
	link := currentRevisionLink("plan", work, request)
	if link == nil || *link != (projectRevisionLink{WP: "W", RevisionDigest: "revision", Status: "result", RequestID: "gate"}) {
		t.Fatalf("current result: %+v", link)
	}
	if currentRevisionLink("different", work, request) != nil || currentRevisionLink("plan", work, nil) != nil {
		t.Fatal("linked an old plan or an unavailable gate")
	}
	request.Target.CandidateSHA = "next"
	if currentRevisionLink("plan", work, request) != nil {
		t.Fatal("linked a different candidate")
	}
	request.Target.CandidateSHA, request.Target.ManifestSHA256 = "candidate", "other"
	if currentRevisionLink("plan", work, request) != nil {
		t.Fatal("linked the wrong verification for the same candidate")
	}
}

func TestProjectSummaryFollowsOnlyCurrentVisibleRevisions(t *testing.T) {
	now := time.Now()
	plan := rdad.Plan{Owner: "owner", Expires: now.Add(time.Hour)}
	state := &rdad.State{ActivePlanSHA256: "active", Work: map[string]*rdad.Work{}}
	for _, item := range []struct{ id, state, status string }{
		{"A", "building", "dispatched"}, {"B", "pending", "approved"}, {"C", "blocked", "blocked"},
		{"D", "accepted", "resumed"}, {"E", "verified", "resumed"}, {"F", "rejected", "resumed"},
		{"G", "changes_requested", "dispatched"}, {"H", "canceled", "blocked"},
	} {
		showGate := item.id != "E"
		plan.Packages = append(plan.Packages, rdad.Package{ID: item.id, HumanGate: &showGate})
		state.Work[item.id] = &rdad.Work{ID: item.id, State: item.state, PlanRevision: &rdad.PlanRevision{
			WP: item.id, Status: item.status, ApprovedAt: &now, NewPlanSHA256: "active", RevisionDigest: "rev-" + item.id,
		}}
	}
	plan.Packages = append(plan.Packages, rdad.Package{ID: "private"})
	var row projectProgress
	row.summarize(state, &plan, &authUser{Login: "viewer", ExpiresAt: plan.Expires})
	if !row.HasPendingRecovery || strings.Join(row.RevisedPlans, ",") != "A,B" || len(row.RevisionLinks) != 3 ||
		row.RevisionLinks[0].Status != "dispatched" || row.RevisionLinks[1].Status != "approved" ||
		row.RevisionLinks[2] != (projectRevisionLink{WP: "C", Status: "blocked", RevisionDigest: "rev-C"}) {
		t.Fatalf("links from visible work: %+v", row)
	}
}

func TestSignedEvidenceHoldSuppressesRevisionAndRecoveryActions(t *testing.T) {
	now := time.Now()
	p := rdad.Plan{Owner: "owner", Packages: []rdad.Package{{ID: "W"}}}
	w := &rdad.Work{
		ID: "W", State: "blocked", BlockedKind: rdad.SignedEvidenceHold, Reason: "signed verification evidence unavailable",
		PlanRevision:    &rdad.PlanRevision{WP: "W", Status: "blocked", ApprovedAt: &now, NewPlanSHA256: "plan", RevisionDigest: "revision"},
		RecoveryRequest: &rdad.RecoveryRequest{Status: "resumed"},
	}
	s := &rdad.State{ActivePlanSHA256: "plan", Work: map[string]*rdad.Work{"W": w}}
	var row projectProgress
	row.summarize(s, &p, &authUser{Login: "owner"})
	if row.Status != "stopped" || row.Reason != w.Reason || row.NextActor != "owner" || row.CanRequestRecovery ||
		len(row.Decisions)+len(row.PlanApprovals)+len(row.PreparedPlans)+len(row.ProposalReviews)+len(row.RevisionLinks)+len(row.RevisedPlans) != 0 {
		t.Fatalf("evidence hold still offers an action: %+v", row)
	}
	if gate := plannedGate(&p, &p.Packages[0], s, now); gate.Trigger != "blocked" {
		t.Fatalf("planned gate remains actionable: %+v", gate)
	}
}
