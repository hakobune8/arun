// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

type revisedPlanFixture struct {
	f      *ownerRecoveryFixture
	env    *RevisionEnvironment
	worker *registeredLifecycleAdapter
	draft  string
}

func newRevisedPlanFixture(t *testing.T) *revisedPlanFixture {
	t.Helper()
	return newRevisedPlanForTarget(t, "")
}

func newRevisedPlanForTarget(t *testing.T, targetEnvironment string) *revisedPlanFixture {
	t.Helper()
	p := testPlan()
	previous := p.Packages[0]
	previous.ID = "previous"
	previous.DependsOn = nil
	previous.Attempts = previous.Attempts[:1]
	gate := false
	previous.HumanGate = &gate
	target := p.Packages[0]
	target.Capabilities = []string{"engine:uninstalled"}
	target.DependsOn = []string{previous.ID}
	p.Packages = []Package{previous, target}
	p.Delegates = []Delegation{{Actor: "reader", WP: "first", Operations: []string{"view", "decide"}, Expires: p.Expires}}
	f := &ownerRecoveryFixture{p: p, dir: filepath.Join(rdadtest.PrivateTempDir(t), "phase"), supported: true, a: &recoveryFixtureAgent{name: "repair", key: strings.Repeat("c", 64), jobs: map[string]string{}}}
	f.reopen(t)
	if _, err := f.c.Start(context.Background(), "start"); err != nil {
		t.Fatal(err)
	}
	f.request(t)
	f.a.received = time.Now().UTC()
	f.a.outcome, f.a.detail = "proposal", "Prepare a registered Native alternative"
	f.drive(t)
	f.drive(t)
	original := f.status(t, "proposal")
	prep := &preparationTestAgent{name: f.a.name, key: f.a.key, seen: map[string]string{}}
	f.c.RecoveryAgent = prep
	prepareReview(t, f, original)
	prep.receipt = time.Now().UTC()
	prep.outcome, prep.detail = "draft", "Keep the same edits, tests and budget"
	prep.draft = &RecoveryPlanDraft{TargetEnvironment: targetEnvironment, Before: "uninstalled", After: "Native", Rationale: "registered worker is available", NextAction: "owner reviews exact plan"}
	f.drive(t)
	x := &revisedPlanFixture{f: f, worker: &registeredLifecycleAdapter{}, env: &RevisionEnvironment{ID: "local-native", Engine: "native", Worker: "local-worker", BinarySHA256: strings.Repeat("a", 64)}, draft: prepStatus(t, f, "draft").DraftDigest()}
	x.wire()
	return x
}

func (x *revisedPlanFixture) wire() {
	c := x.f.c
	x.worker.check = c.CheckDispatch
	c.Adapters = map[string]ExecutionAdapter{"native": x.worker}
	c.RevisionEnvironment = func(project, wp, from, draft, targetEnvironment string) (*RevisionEnvironment, error) {
		if project != c.ProjectID || wp != "first" || from != "uninstalled" || draft != x.draft {
			return nil, nil
		}
		return x.env, nil
	}
}
func (x *revisedPlanFixture) reopen(t *testing.T) { t.Helper(); x.f.reopen(t); x.wire() }
func (x *revisedPlanFixture) view(t *testing.T, actor string) *PlanRevision {
	t.Helper()
	r := x.f.work(t, actor).PlanRevision
	if r == nil {
		t.Fatal("missing concrete plan")
	}
	return r
}
func (x *revisedPlanFixture) approve(r *PlanRevision, actor string) (*PlanRevision, error) {
	return x.f.c.ApprovePlanRevision(context.Background(), actor, r.WP, r.StopID, r.RequestID, r.ProposalDigest, r.RevisionDigest, x.f.p.Expires)
}

func TestPlanRevisionActivatesOnceAndPreservesOriginalLedger(t *testing.T) {
	ctx := context.Background()
	x := newRevisedPlanFixture(t)
	before, err := x.f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	old := before.Work["previous"].Attempts[0]
	r := x.view(t, "owner")
	if r.Status != "ready" || !r.CanApprove || r.NewPlanSHA256 == r.OldPlanSHA256 || r.OldPlanSHA256 != before.PlanSHA256 || r.DraftDigest != x.draft || r.Worker != x.env.Worker || r.Contract.TargetOS != x.f.p.Packages[1].Contract.TargetOS || r.Remaining != before.Ledger.Remaining || len(r.Files) != 1 || r.Files[0] != "value.txt" {
		t.Fatalf("bad exact plan: %+v", r)
	}
	if x.view(t, "reader").CanApprove {
		t.Fatal("delegate can activate")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, e := x.approve(r, "owner")
			if e != nil || v.Status != "approved" {
				t.Errorf("approval %v: %v", e, v)
			}
		}()
	}
	wg.Wait()
	x.reopen(t)
	approved := x.view(t, "owner")
	if approved.ApprovedAt == nil || approved.Status != "approved" || approved.CanApprove || len(x.worker.jobs) != 0 {
		t.Fatal("committed intent mistaken for dispatch")
	}
	plan, err := x.f.c.EffectivePlan()
	if err != nil || !plan.MatchesDigest(r.NewPlanSHA256) || plan.Packages[1].Capabilities[0] != "engine:native" {
		t.Fatal("active plan did not survive restart", err)
	}
	if err := x.f.c.DriveGranted(ctx); err != nil {
		t.Fatal(err)
	}
	dispatched := x.view(t, "owner")
	if len(x.worker.jobs) != 1 || dispatched.Status != "dispatched" || dispatched.ExecutionID != x.worker.jobs[0].Request.ExecutionID || dispatched.CandidateSHA != "" {
		t.Fatalf("queued job %+v (jobs=%d)", dispatched, len(x.worker.jobs))
	}
	job := x.worker.jobs[0]
	if job.PlanSHA256 != r.NewPlanSHA256 || job.Reserved != r.Reserve || job.TargetOS != r.Contract.TargetOS {
		t.Fatal("wrong dispatch", job)
	}
	if _, err := x.f.c.EffectivePlanForDispatch(job); err != nil {
		t.Fatal(err)
	}
	if err := x.f.c.CheckDispatch(ctx, job); err != nil {
		t.Fatal(err)
	}
	stale := job
	stale.PlanSHA256 = r.OldPlanSHA256
	if _, err := x.f.c.EffectivePlanForDispatch(stale); !errors.Is(err, ErrConflict) {
		t.Fatal("old job accepted", err)
	}
	// While the job is waiting, the version remains immutable but the worker
	// cannot consume it after the operator withdraws its authorization.
	saved := x.env
	x.env = nil
	if err := x.f.c.CheckDispatch(ctx, job); !errors.Is(err, ErrForbidden) {
		t.Fatal("withdrawn destination may run", err)
	}
	if _, err := x.f.c.EffectivePlanForDispatch(job); !errors.Is(err, ErrForbidden) {
		t.Fatal("revoked worker plan", err)
	}
	x.env = saved
	amount := int64(1)
	x.worker.completedSHA = strings.Repeat("f", 40)
	x.worker.measurement = &amount
	x.reopen(t)
	if err := x.f.c.DriveGranted(ctx); err != nil {
		t.Fatal(err)
	}
	finished := x.view(t, "owner")
	if finished.Status != "resumed" || finished.ExecutionID != dispatched.ExecutionID || finished.CandidateSHA != x.worker.completedSHA || !sha256Text.MatchString(finished.ManifestSHA256) {
		t.Fatalf("missing result evidence %+v", finished)
	}
	after, err := x.f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if old.Spent == nil || !reflect.DeepEqual(old, after.Work["previous"].Attempts[0]) || before.PlanSHA256 != after.PlanSHA256 || after.ActivePlanSHA256 != r.NewPlanSHA256 || after.Ledger.Spent != before.Ledger.Spent+amount || after.Ledger.Reserved != 0 || len(after.Work[r.WP].Attempts) != 1 || len(x.worker.jobs) != 1 || gateCount(after, "plan_revision_approved") != 1 {
		t.Fatal("old ledger lost or execution repeated", after.Ledger)
	}
	x.reopen(t)
	replay, err := x.approve(r, "owner")
	if err != nil || replay.Status != "resumed" || replay.RevisionDigest != r.RevisionDigest {
		t.Fatal("late identical approval", err, replay)
	}
	if err := x.f.c.DriveGranted(ctx); err != nil || len(x.worker.jobs) != 1 {
		t.Fatal("replayed dispatch", err)
	}
}

func TestPlanRevisionRejectsInvalidTargetAndGrant(t *testing.T) {
	x := newRevisedPlanFixture(t)
	r := x.view(t, "owner")
	if _, err := x.approve(r, "reader"); !errors.Is(err, ErrForbidden) {
		t.Fatal("delegate", err)
	}
	if _, err := x.f.c.ApprovePlanRevision(context.Background(), "owner", r.WP, r.StopID, r.RequestID, r.ProposalDigest, r.RevisionDigest, time.Now()); !errors.Is(err, ErrForbidden) {
		t.Fatal("expired session", err)
	}
	other := *r
	other.RevisionDigest = strings.Repeat("0", 64)
	if _, err := x.approve(&other, "owner"); !errors.Is(err, ErrConflict) {
		t.Fatal("wrong displayed plan", err)
	}
	other = *r
	other.StopID = "old-stop"
	if _, err := x.approve(&other, "owner"); !errors.Is(err, ErrConflict) {
		t.Fatal("wrong stop", err)
	}
	x.f.c.ProjectID = "another"
	if _, err := x.approve(r, "owner"); !errors.Is(err, ErrConflict) {
		t.Fatal("cross-project", err)
	}
	x.f.c.ProjectID = "sample"
	x.env = nil
	if v := x.view(t, "owner"); v.Status != "blocked" || v.CanApprove || v.DraftDigest != r.DraftDigest {
		t.Fatal("missing grant exposed approval", v)
	}
	if _, err := x.approve(r, "owner"); !errors.Is(err, ErrConflict) {
		t.Fatal("withdrawn destination", err)
	}
	x.env = &RevisionEnvironment{ID: "replacement", Worker: "different", Engine: "native", BinarySHA256: strings.Repeat("f", 64)}
	if _, err := x.approve(r, "owner"); !errors.Is(err, ErrConflict) {
		t.Fatal("destination substitution", err)
	}
	x.f.p.Revoked = true
	if _, err := x.approve(r, "owner"); !errors.Is(err, ErrForbidden) {
		t.Fatal("revoked phase", err)
	}
	state, err := x.f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if state.ActivePlanSHA256 != "" || len(state.Work[r.WP].Attempts) != 0 || state.Ledger.Reserved != 0 || len(x.worker.jobs) != 0 {
		t.Fatal("unauthorized action changed execution")
	}
}

func TestPlanRevisionRestoresAnUnpublishedReservation(t *testing.T) {
	x := newRevisedPlanFixture(t)
	r := x.view(t, "owner")
	if _, err := x.approve(r, "owner"); err != nil {
		t.Fatal(err)
	}
	// Exact crash boundary between the committed reservation and adapter.Start.
	st, err := x.f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	w := st.Work[r.WP]
	w.State = "building"
	id := x.f.c.attemptID(st.ActivePlanSHA256, r.WP, 1)
	w.Attempts = []Attempt{{ID: id, PlanSHA256: st.ActivePlanSHA256, Generation: 1, Number: 1, Revision: 1, State: "building", BaseSHA: x.f.p.Packages[1].BaseSHA, Reserved: r.Reserve}}
	st.event("controller", r.WP, "reserve_and_dispatch", id)
	if err := x.f.c.save(st); err != nil {
		t.Fatal(err)
	}
	env := x.env
	x.env = nil
	x.reopen(t)
	if err := x.f.c.DriveGranted(context.Background()); err != nil {
		t.Fatal(err)
	}
	hold, err := x.f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(x.worker.jobs) != 0 || hold.Ledger.Reserved != r.Reserve || hold.Work[r.WP].BlockedKind != "revision_intent" {
		t.Fatal("reservation lost or dispatched after revocation", hold.Work[r.WP])
	}
	x.env = env
	x.reopen(t)
	for range 2 {
		if err := x.f.c.DriveGranted(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(x.worker.jobs) != 1 || x.worker.jobs[0].Request.ExecutionID != id {
		t.Fatal("replacement reservation created", len(x.worker.jobs))
	}
}

func TestPlanRevisionWithdrawnBeforeReservationAndChangedApprovalRecord(t *testing.T) {
	x := newRevisedPlanFixture(t)
	r := x.view(t, "owner")
	if _, err := x.approve(r, "owner"); err != nil {
		t.Fatal(err)
	}
	env := x.env
	x.env = nil
	x.reopen(t)
	if err := x.f.c.DriveGranted(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, err := x.f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Work[r.WP].Attempts) != 0 || st.Ledger.Reserved != 0 || len(x.worker.jobs) != 0 || x.view(t, "owner").Status != "blocked" {
		t.Fatal("withdrawn environment reserved work")
	}
	x.env = env
	if err := x.f.c.DriveGranted(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, err = x.f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(x.worker.jobs) != 1 || len(st.Work[r.WP].Attempts) != 1 {
		t.Fatal("restored environment failed to wake authorized intent")
	}
	st.Work[r.WP].PlanRevision.Files = []string{"new-file.txt"}
	if err := x.f.c.save(st); err != nil {
		t.Fatal(err)
	}
	x.reopen(t)
	if _, err := x.f.c.Snapshot(); !errors.Is(err, ErrConflict) {
		t.Fatal("modified plan display accepted on restore", err)
	}
}

func TestPlanRevisionPreinstalledTargetRequiresSignedSelector(t *testing.T) {
	for _, selector := range []string{"", "local-native", "different-environment"} {
		t.Run("selector-"+selector, func(t *testing.T) {
			x := newRevisedPlanForTarget(t, selector)
			installed := true
			resolve := func(projectID, wp, from, draftDigest, targetEnvironment string) (*RevisionEnvironment, error) {
				if projectID != "sample" || wp != "first" || from != "uninstalled" || draftDigest != x.draft || !installed || targetEnvironment != "local-native" {
					return nil, nil
				}
				return x.env, nil
			}
			x.f.c.RevisionEnvironment = resolve
			r := x.view(t, "owner")
			if selector != "local-native" {
				if r.CanApprove || r.Status != "blocked" || r.TargetEnvironment != selector {
					t.Fatal("unsigned or mismatched target matched preinstalled environment", r)
				}
				return
			}
			if !r.CanApprove || r.TargetEnvironment != selector || r.EnvironmentID != selector {
				t.Fatal("signed target not resolved", r)
			}
			if _, err := x.approve(r, "owner"); err != nil {
				t.Fatal(err)
			}
			x.reopen(t)
			x.f.c.RevisionEnvironment = resolve
			if _, err := x.f.c.EffectivePlan(); err != nil {
				t.Fatal("signed target lost on restore", err)
			}
			installed = false
			if _, err := x.f.c.EffectivePlan(); !errors.Is(err, ErrForbidden) {
				t.Fatal("revoked preinstalled permission still active", err)
			}
			raw, err := x.f.c.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			raw.Work[r.WP].PlanRevision.TargetEnvironment = ""
			if err := x.f.c.save(raw); err != nil {
				t.Fatal(err)
			}
			if _, err := x.f.c.Snapshot(); !errors.Is(err, ErrConflict) {
				t.Fatal("signed target downgraded to legacy", err)
			}
		})
	}
}
