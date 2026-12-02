// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

type recoveryFixtureAgent struct {
	name, key       string
	jobs            map[string]string
	received        time.Time
	outcome, detail string
	brokenResult    bool
}

func (a *recoveryFixtureAgent) Identity() (name, publicKey string) { return a.name, a.key }
func (a *recoveryFixtureAgent) Exchange(_ context.Context, j RecoveryJob) (RecoveryObservation, error) { //nolint:gocritic // immutable transport contract
	digest := j.Digest()
	if v, ok := a.jobs[j.ID]; ok && v != digest {
		return RecoveryObservation{}, ErrConflict
	}
	a.jobs[j.ID] = digest
	if a.received.IsZero() {
		return RecoveryObservation{}, nil
	}
	obs := RecoveryObservation{Agent: a.name, RequestDigest: digest, ReceivedAt: a.received, Outcome: a.outcome, Detail: a.detail}
	if a.brokenResult {
		return obs, ErrInvalid
	}
	return obs, nil
}

type ownerRecoveryFixture struct {
	c         *Controller
	p         Plan
	a         *recoveryFixtureAgent
	dir       string
	supported bool
	builds    int
}

func newOwnerRecoveryFixture(t *testing.T) *ownerRecoveryFixture {
	t.Helper()
	p := testPlan()
	return newOwnerRecoveryWithPlan(t, &p)
}

func newOwnerRecoveryWithPlan(t *testing.T, p *Plan) *ownerRecoveryFixture {
	t.Helper()
	f := &ownerRecoveryFixture{p: *p, a: &recoveryFixtureAgent{name: "repair", key: strings.Repeat("c", 64), jobs: map[string]string{}}, dir: filepath.Join(rdadtest.PrivateTempDir(t), "phase")}
	f.p.Packages = f.p.Packages[:1]
	f.p.Delegates = []Delegation{{WP: "first", Actor: "reader", Operations: []string{"view", "decide"}, Expires: f.p.Expires}}
	f.reopen(t)
	if _, err := f.c.Start(context.Background(), "launch"); err != nil {
		t.Fatal(err)
	}
	return f
}
func (f *ownerRecoveryFixture) reopen(t *testing.T) {
	t.Helper()
	c := fixtureController(t, f.dir, &f.p, func(ctx context.Context, r native.Request) (string, error) { f.builds++; return fixtureBuild(ctx, r) }, passVerify)
	c.ProjectID = "sample"
	c.RecoveryAgent = f.a
	c.CurrentPlan = func() (Plan, error) { return f.p, nil }
	c.supported = func() bool { return f.supported }
	f.c = c
}
func (f *ownerRecoveryFixture) work(t *testing.T, actor string) *Work {
	t.Helper()
	st, err := f.c.View(context.Background(), actor)
	if err != nil {
		t.Fatal(err)
	}
	return st.Work["first"]
}
func (f *ownerRecoveryFixture) request(t *testing.T) *RecoveryRequest {
	t.Helper()
	w := f.work(t, "owner")
	r, err := f.c.RequestRecovery(context.Background(), "owner", "first", w.StopID, f.p.Expires)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *ownerRecoveryFixture) legacyUndelivered(t *testing.T, id string) *RecoveryRequest {
	t.Helper()
	st, err := f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	w := st.Work[id]
	stop := recoveryStopID(st, w, f.c.spec(id), &f.p, time.Now())
	if stop == "" {
		t.Fatal("legacy fixture requires an existing stop")
	}
	job := RecoveryJob{ID: recoveryID(stop), ProjectID: st.ProjectID, Phase: st.Phase, WP: id,
		PlanSHA256: st.PlanSHA256, StopID: stop, Actor: f.p.Owner, Reason: w.Reason, RequestedAt: time.Now().UTC()}
	job.ExecutionID, job.CandidateSHA, job.ManifestSHA256 = recoverySubject(w)
	r := &RecoveryRequest{RecoveryJob: job, Status: "undelivered", Detail: "No recovery agent is registered for this project"}
	w.RecoveryRequest = r
	st.recoveryEvent(r, r.Actor, "requested", r.Reason)
	if err := f.c.save(st); err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *ownerRecoveryFixture) drive(t *testing.T) {
	t.Helper()
	if err := f.c.DriveRecovery(context.Background()); err != nil {
		t.Fatal(err)
	}
}
func (f *ownerRecoveryFixture) status(t *testing.T, want string) *RecoveryRequest {
	t.Helper()
	r := f.work(t, "owner").RecoveryRequest
	if r == nil || r.Status != want {
		t.Fatalf("want %s, got %+v", want, r)
	}
	return r
}

func TestProposalWaitDoesNotCreateARecoveryRequest(t *testing.T) {
	ctx := context.Background()
	p := testPlan()
	p.Packages = p.Packages[:1]
	wp := &p.Packages[0]
	wp.Contract.TargetOS = runtime.GOOS
	wp.Attempts = []Revision{{Units: 1, Meter: "files", ProposalPaths: []string{"value.txt"}}}
	dir := rdadtest.PrivateTempDir(t)
	c, _ := modelProposalController(t, &p, filepath.Join(dir, "state"), rdadtest.PrivateTempDir(t), "", nil)
	c.ProjectID = "sample"
	c.RecoveryAgent = &recoveryFixtureAgent{name: "repair", key: strings.Repeat("c", 64), jobs: map[string]string{}}
	before, err := c.Start(ctx, "launch")
	if err != nil || before.Work[wp.ID].State != "awaiting_proposal" {
		t.Fatalf("waiting for proposal: %v, %+v", err, before)
	}
	stop := recoveryStopID(before, before.Work[wp.ID], wp, &p, time.Now())
	if _, err := c.RequestRecovery(ctx, p.Owner, wp.ID, stop, p.Expires); !errors.Is(err, ErrConflict) {
		t.Fatalf("old stop link created a recovery request: %v", err)
	}
	after, err := c.Snapshot()
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("rejected recovery changed persisted phase: %v", err)
	}
	view, err := c.View(ctx, p.Owner)
	if err != nil || view.Work[wp.ID].StopID != "" || view.Work[wp.ID].CanRequestRecovery {
		t.Fatalf("normal proposal wait exposed a recovery action: %v, %+v", err, view)
	}
	f := ownerRecoveryFixture{c: c, p: p}
	legacy := f.legacyUndelivered(t, wp.ID)
	view, err = c.View(ctx, p.Owner)
	if err != nil || view.Work[wp.ID].StopID != stop || !reflect.DeepEqual(view.Work[wp.ID].RecoveryRequest, legacy) {
		t.Fatalf("existing proposal-wait stop lost its recorded request: %v", err)
	}
	if replay, err := c.RequestRecovery(ctx, p.Owner, wp.ID, stop, p.Expires); err != nil || replay.ID != legacy.ID {
		t.Fatalf("could not read back the same legacy request: %v", err)
	}
}

func TestOwnerRecoveryRequestReplayRestartAndRealResumption(t *testing.T) {
	f := newOwnerRecoveryFixture(t)
	st := f.work(t, "owner")
	if st.StopID == "" || !st.CanRequestRecovery || f.work(t, "reader").CanRequestRecovery {
		t.Fatal("wrong stop projection")
	}
	for _, row := range []struct {
		actor, stop string
		deadline    time.Time
		want        error
	}{
		{"owner", "other-stop", f.p.Expires, ErrConflict}, {"reader", st.StopID, f.p.Expires, ErrForbidden}, {"owner", st.StopID, time.Now(), ErrForbidden},
	} {
		if _, err := f.c.RequestRecovery(context.Background(), row.actor, "first", row.stop, row.deadline); !errors.Is(err, row.want) {
			t.Fatalf("%s: %v", row.actor, err)
		}
	}
	var wg sync.WaitGroup
	results := make(chan string, 6)
	for range cap(results) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := f.c.RequestRecovery(context.Background(), "owner", "first", st.StopID, f.p.Expires)
			if err != nil {
				t.Error(err)
				return
			}
			results <- r.ID
		}()
	}
	wg.Wait()
	close(results)
	req := f.status(t, "accepted")
	for id := range results {
		if id != req.ID {
			t.Fatal("different request IDs")
		}
	}
	if len(f.a.jobs) != 0 {
		t.Fatal("acceptance dispatched synchronously")
	}
	f.reopen(t)
	f.drive(t)
	f.drive(t)
	if len(f.a.jobs) != 1 || f.builds != 0 {
		t.Fatal("restart did not preserve one delivery")
	}
	f.a.received = time.Now().UTC()
	f.drive(t)
	f.status(t, "received")
	f.supported = true
	f.a.outcome, f.a.detail = "recheck", "The registered environment was restored"
	f.drive(t)
	if f.status(t, "rechecking").Released {
		t.Fatal("stored result already applied")
	}
	f.reopen(t)
	if _, err := f.c.Pump(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.builds != 0 {
		t.Fatal("startup pump bypassed the stored result")
	}
	f.drive(t)
	if !f.status(t, "rechecking").Released || f.builds != 0 {
		t.Fatal("release was mistaken for real dispatch")
	}
	f.reopen(t)
	if err := f.c.DriveGranted(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.drive(t)
	f.drive(t)
	done := f.status(t, "resumed")
	st = f.work(t, "owner")
	if f.builds != 1 || len(f.a.jobs) != 1 || len(st.Attempts) != 1 || !st.Attempts[0].Terminated || done.ID != req.ID || done.Result == nil || !done.ReceivedAt.Equal(f.a.received) {
		t.Fatalf("incorrect resumption %+v builds=%d jobs=%d", st, f.builds, len(f.a.jobs))
	}
	raw, err := f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, e := range raw.Events {
		if e.RequestID == req.ID {
			counts[e.Action]++
		}
	}
	for _, name := range []string{"requested", "received", "result", "release", "resumed"} {
		if counts["recovery_"+name] != 1 {
			t.Fatalf("%s: %v", name, counts)
		}
	}
}

func TestOwnerRecoveryDeliveryReceiptProposalAndAuthority(t *testing.T) {
	f := newOwnerRecoveryFixture(t)
	f.a.name, f.a.key = "", ""
	view := f.work(t, "owner")
	if view.CanRequestRecovery || !view.RecoverySetupRequired {
		t.Fatal("an unregistered agent must not be offered as a recovery action")
	}
	if _, err := f.c.RequestRecovery(context.Background(), "owner", "first", view.StopID, f.p.Expires); !errors.Is(err, ErrConflict) {
		t.Fatalf("invalid recovery route: %v", err)
	}
	if f.work(t, "owner").RecoveryRequest != nil {
		t.Fatal("a rejected request must not be recorded")
	}
	r := f.legacyUndelivered(t, "first")
	if r.Status != "undelivered" || r.Agent != "" {
		t.Fatalf("missing registration: %+v", r)
	}
	f.drive(t)
	f.status(t, "undelivered")
	f.a.name, f.a.key = "repair", strings.Repeat("c", 64)
	f.drive(t)
	if got := f.status(t, "accepted"); got.ID != r.ID || got.AgentKey != f.a.key {
		t.Fatal("original job not pinned")
	}
	raw, err := f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	assignments := 0
	for _, e := range raw.Events {
		if e.Action == "recovery_assigned" && e.RequestID == r.ID && e.TargetSHA256 == f.a.jobs[r.ID] {
			assignments++
		}
	}
	if assignments != 1 {
		t.Fatalf("agent registration missing pinned digest: %d", assignments)
	}
	f.a.key = strings.Repeat("d", 64)
	f.a.received = time.Now().UTC()
	f.drive(t)
	if f.status(t, "undelivered").ReceivedAt != nil {
		t.Fatal("different worker acknowledged")
	}
	f.a.key = strings.Repeat("c", 64)
	f.a.brokenResult = true
	f.drive(t)
	if got := f.status(t, "received"); got.ReceivedAt == nil || got.Result != nil || got.Detail == "" {
		t.Fatal("valid receipt lost or invalid result applied")
	}
	f.a.brokenResult = false
	f.a.outcome = "proposal"
	f.a.detail = "Have the owner authorize restoration of the verified worker image"
	f.drive(t)
	f.status(t, "rechecking")
	f.reopen(t)
	f.drive(t)
	if got := f.status(t, "proposal"); got.Detail != f.a.detail || got.Result == nil || got.Released || f.builds != 0 {
		t.Fatalf("proposal %+v", got)
	}
	if again := f.request(t); again.ID != r.ID || again.Status != "proposal" {
		t.Fatal("proposal replay changed result")
	}
	f.drive(t)
	if len(f.a.jobs) != 1 {
		t.Fatal("duplicate delivery")
	}
}

func TestOwnerRecoveryRejectsStaleAndRevokedBeforeApply(t *testing.T) {
	for _, stage := range []string{"revoked", "stop", "other-project"} {
		t.Run(stage, func(t *testing.T) {
			f := newOwnerRecoveryFixture(t)
			req := f.request(t)
			f.a.received = time.Now().UTC()
			f.a.outcome, f.a.detail = "recheck", "Environment restored"
			f.drive(t)
			f.status(t, "rechecking")
			switch stage {
			case "revoked":
				f.p.Revoked = true
				if _, err := f.c.RequestRecovery(context.Background(), "owner", "first", req.StopID, f.p.Expires); !errors.Is(err, ErrForbidden) {
					t.Fatal(err)
				}
			case "stop":
				state, err := f.c.Snapshot()
				if err != nil {
					t.Fatal(err)
				}
				block(state, state.Work["first"], "different stop")
				if err := f.c.save(state); err != nil {
					t.Fatal(err)
				}
				if _, err := f.c.RequestRecovery(context.Background(), "owner", "first", req.StopID, f.p.Expires); !errors.Is(err, ErrConflict) {
					t.Fatal(err)
				}
			case "other-project":
				f.c.ProjectID = "elsewhere"
				if _, err := f.c.RequestRecovery(context.Background(), "owner", "first", req.StopID, f.p.Expires); !errors.Is(err, ErrConflict) {
					t.Fatal(err)
				}
				if err := f.c.DriveRecovery(context.Background()); !errors.Is(err, ErrConflict) {
					t.Fatal(err)
				}
				return
			}
			f.supported = true
			f.drive(t)
			if got := f.status(t, "stale"); got.Released || f.builds != 0 {
				t.Fatal("invalid result released work")
			}
			if stage == "stop" {
				if fresh := f.request(t); fresh.ID == req.ID || len(f.work(t, "owner").RecoveryHistory) != 1 {
					t.Fatal("old stop was overwritten")
				}
			}
		})
	}
}

func TestOwnerRecoveryReconcilesOriginalUnknownBeforeAnyNewReservation(t *testing.T) {
	f := newOwnerRecoveryFixture(t)
	f.supported = true
	var obs WorkerObservation
	f.c.Reconcile = func(_ context.Context, _ string, _ Attempt) (WorkerObservation, error) { return obs, nil }
	if _, err := f.c.Pump(context.Background()); err != nil {
		t.Fatal(err)
	}
	w := f.work(t, "owner")
	if w.BlockedKind != "unknown" || len(w.Attempts) != 1 {
		t.Fatalf("expected unknown result: %+v", w)
	}
	a := w.Attempts[0]
	request := f.request(t)
	if request.ExecutionID != a.ID {
		t.Fatal("original handle not bound")
	}
	f.a.received = time.Now().UTC()
	f.a.outcome, f.a.detail = "recheck", "Read the registered worker's original result"
	f.drive(t)
	spend := int64(2)
	obs = WorkerObservation{ExecutionID: "other", Generation: 1, Terminal: true, CandidateSHA: a.ReportedSHA, Units: &spend}
	f.drive(t)
	if r := f.status(t, "rechecking"); r.Released || r.Result == nil || !strings.Contains(r.Detail, "original execution") {
		t.Fatalf("wrong handle accepted %+v", r)
	}
	stored, err := f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if stored.Ledger.Reserved != a.Reserved || f.builds != 1 {
		t.Fatal("unreconciled reservation was replaced")
	}
	obs.ExecutionID = a.ID
	f.drive(t)
	f.status(t, "resumed")
	stored, err = f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	w = stored.Work["first"]
	if len(w.Attempts) != 1 || w.State != "verifying" || w.Attempts[0].CandidateSHA != a.ReportedSHA || stored.Ledger.Spent != spend || stored.Ledger.Reserved != 0 || f.builds != 1 {
		t.Fatalf("original reconciliation: %+v", w)
	}
}

func TestOwnerRecoveryUnavailableEnvironmentReturnsProposal(t *testing.T) {
	f := newOwnerRecoveryFixture(t)
	req := f.request(t)
	f.a.received = time.Now().UTC()
	f.a.outcome, f.a.detail = "recheck", "Recheck the same registered environment"
	f.drive(t)
	f.drive(t)
	if got := f.status(t, "proposal"); got.ID != req.ID || !strings.Contains(got.Detail, "unavailable") || f.builds != 0 {
		t.Fatalf("missing environment: %+v", got)
	}
}

func TestOwnerRecoveryQueueWithoutWorkerResultIsNotResumed(t *testing.T) {
	ctx := context.Background()
	p := testPlan()
	p.Packages[0].Capabilities = []string{"engine:codex"}
	f := newOwnerRecoveryWithPlan(t, &p)
	req := f.request(t)
	raw, err := f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	raw.Work["first"].RecoveryRequest.RequestedAt = time.Now().Add(-3 * time.Minute).UTC()
	if err := f.c.save(raw); err != nil {
		t.Fatal(err)
	}
	f.drive(t)
	if got := f.status(t, "accepted"); !strings.Contains(got.Detail, "has not confirmed receipt") || got.ReceivedAt != nil {
		t.Fatalf("unacknowledged delivery %+v", got)
	}
	a := &registeredLifecycleAdapter{}
	a.check = f.c.CheckDispatch
	f.c.Adapters = map[string]ExecutionAdapter{"codex": a}
	f.a.received = time.Now().UTC()
	f.a.outcome, f.a.detail = "recheck", "Registered worker is available"
	f.drive(t)
	f.drive(t)
	if err := f.c.DriveGranted(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.drive(t)
		if err := f.c.DriveGranted(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.status(t, "rechecking"); got.ID != req.ID || !got.Released || len(a.jobs) != 1 || f.work(t, "owner").State != "reconciling" {
		t.Fatalf("queued job was mistaken for work: %+v", got)
	}
	units := int64(1)
	a.completedSHA, a.measurement = strings.Repeat("f", 40), &units
	if err := f.c.DriveGranted(ctx); err != nil {
		t.Fatal(err)
	}
	f.drive(t)
	if got := f.status(t, "resumed"); got.Result == nil || len(a.jobs) != 1 {
		t.Fatalf("actual worker evidence missing: %+v", got)
	}
}

func TestOwnerRecoveryAllowsIndependentRecheckOfOriginalCandidate(t *testing.T) {
	for _, outcome := range []string{"undelivered", "recheck", "proposal"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			p := lifecyclePlan()
			p.Packages = p.Packages[:1]
			p.Operations = append(p.Operations, "reverify")
			builds, checks := 0, 0
			digest := ""
			check := func(_ context.Context, contract verify.Contract, req verify.Request) (verify.Result, error) {
				checks++
				if digest != "" {
					return fixtureReceipt(contract, req, true), nil
				}
				reason := "independent build receipt unavailable"
				return verify.Result{Status: verify.Blocked, Reason: reason, Manifest: verify.Manifest{Request: req, Status: verify.Blocked, Reason: reason}}, nil
			}
			c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, func(ctx context.Context, r native.Request) (string, error) { builds++; return fixtureBuild(ctx, r) }, check)
			c.ProjectID = "sample"
			c.WakeEvidence = func(verify.Contract, verify.Request) (string, error) { return digest, nil }
			f := ownerRecoveryFixture{c: c, p: p}
			if outcome != "undelivered" {
				c.RecoveryAgent = &recoveryFixtureAgent{name: "repair", key: strings.Repeat("b", 64), jobs: map[string]string{}, received: time.Now().UTC(), outcome: outcome, detail: "Review the independent evidence"}
			}
			if _, err := c.Start(ctx, "launch"); err != nil {
				t.Fatal(err)
			}
			var request *RecoveryRequest
			if outcome == "undelivered" {
				request = f.legacyUndelivered(t, "first")
			} else {
				request = f.request(t)
			}
			f.drive(t)
			f.drive(t)
			if outcome == "recheck" {
				r := f.status(t, "rechecking")
				if !strings.Contains(r.Detail, "independent verification") || r.Released {
					t.Fatal("candidate verification was replaced by build or replan")
				}
			} else {
				f.status(t, outcome)
			}
			if err := c.DriveGranted(ctx); err != nil {
				t.Fatal(err)
			}
			if checks != 1 || builds != 1 {
				t.Fatal("retried without new evidence")
			}
			digest = strings.Repeat("f", 64)
			for range 2 {
				if err := c.DriveGranted(ctx); err != nil {
					t.Fatal(err)
				}
				f.drive(t)
			}
			w := f.work(t, "owner")
			if w.State != "awaiting_acceptance" || w.RecoveryRequest.Status != "stale" || w.RecoveryRequest.ID != request.ID ||
				len(w.Attempts) != 1 || len(w.Attempts[0].Rechecks) != 1 || builds != 1 || checks != 2 {
				t.Fatalf("unexpected recovery work %+v, checks %d builds %d", w, checks, builds)
			}
		})
	}
}
