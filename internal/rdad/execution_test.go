package rdad

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func lifecyclePlan() Plan {
	p := testPlan()
	p.Operations = append(p.Operations, "cancel", "reassign", "resume", "publish")
	return p
}

func TestCancelDuringBuildAndResumeUncertainTermination(t *testing.T) {
	p := lifecyclePlan()
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	started := make(chan native.Request, 1)
	returned := make(chan error, 1)
	allowExit := make(chan struct{})
	builder := func(ctx context.Context, req native.Request) (string, error) {
		started <- req
		<-allowExit
		return "", errors.New("worker response interrupted")
	}
	ctx := context.Background()
	runner := fixtureController(t, dir, &p, builder, passVerify)
	go func() { _, err := runner.Start(ctx, "start"); returned <- err }()
	req := <-started
	admin := fixtureController(t, dir, &p, fixtureBuild, passVerify)
	st, err := admin.CancelActiveExecution(ctx, "cancel", "first", req.ExecutionID, 1, "operator canceled")
	if err != nil || st.Work["first"].State != "cancel_requested" || st.Ledger.Reserved != 3 {
		t.Fatalf("cancel was not durably accepted during execution: %v %+v", err, st)
	}
	close(allowExit)
	if err = <-returned; err != nil {
		t.Fatal(err)
	}
	reboot := fixtureController(t, dir, &p, fixtureBuild, passVerify)
	reboot.Reconcile = func(context.Context, string, Attempt) (WorkerObservation, error) {
		return WorkerObservation{}, errors.New("observation unavailable")
	}
	st, err = reboot.Pump(ctx)
	if err != nil || st.Work["first"].State != "cancel_requested" || len(st.Work["second"].Attempts) != 0 || st.Ledger.Reserved != 3 {
		t.Fatal("cancel finished without terminal observation")
	}
	count := 0
	reboot.Reconcile = func(_ context.Context, id string, a Attempt) (WorkerObservation, error) {
		count++
		spent := int64(2)
		return WorkerObservation{ExecutionID: a.ID, Generation: a.Generation, Terminal: true, Units: &spent}, nil
	}
	st, err = reboot.Pump(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || st.Work["first"].State != "canceled" || st.Ledger.Reserved != 0 || st.Ledger.Spent != 2 || len(st.Work["second"].Attempts) != 0 {
		t.Fatal("termination and settlement missing")
	}
	if _, err := reboot.CancelActiveExecution(ctx, "cancel", "first", req.ExecutionID, 1, "operator canceled"); err != nil {
		t.Fatalf("stop replay: %v", err)
	}
	if _, err := reboot.CancelActiveExecution(ctx, "late", "first", req.ExecutionID, 1, "stale stop"); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale active-only stop was accepted: %v", err)
	}
	if err = reboot.WithPublicationFence(ctx, "first", req.ExecutionID, 1, strings.Repeat("c", 40), func() error { t.Fatal("published canceled worker"); return nil }); !errors.Is(err, ErrConflict) {
		t.Fatalf("cancel fence: %v", err)
	}
}

func TestLeaseReassignmentLateSuccessOnlyChangesOldAttempt(t *testing.T) {
	p := lifecyclePlan()
	p.Packages = p.Packages[:1]
	p.Budget = 12
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	started := make(chan native.Request, 1)
	oldDone := make(chan struct{})
	ended := make(chan error, 1)
	var builds atomic.Int32
	build := func(ctx context.Context, req native.Request) (string, error) {
		builds.Add(1)
		if req.Attempt == 1 {
			started <- req
			<-oldDone
			return "", errors.New("response lost")
		}
		return strings.Repeat("d", 40), nil
	}
	ctx := context.Background()
	runner := fixtureController(t, dir, &p, build, passVerify)
	go func() { _, err := runner.Start(ctx, "s"); ended <- err }()
	old := <-started
	admin := fixtureController(t, dir, &p, build, passVerify)
	st, err := admin.Reassign(ctx, "new-lease", "first", old.ExecutionID, 1, "worker disconnected")
	if err != nil || len(st.Work["first"].Attempts) != 2 || st.Ledger.Reserved != 6 {
		t.Fatalf("new lease not reserved: %v", err)
	}
	close(oldDone)
	if err = <-ended; err != nil {
		t.Fatal(err)
	}
	st, err = admin.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	latestID := st.Work["first"].RequestID
	if latestID == "" || builds.Load() != 2 {
		t.Fatal("new lease did not produce a verified candidate")
	}
	cost := int64(1)
	late := WorkerObservation{ExecutionID: old.ExecutionID, Generation: 1, Terminal: true, CandidateSHA: strings.Repeat("e", 40), Units: &cost}
	for i := 0; i < 2; i++ {
		st, err = admin.Observe(ctx, "late-old", "first", late)
		if err != nil {
			t.Fatal(err)
		}
	}
	wp := st.Work["first"]
	if wp.RequestID != latestID || wp.State != "awaiting_acceptance" || wp.Attempts[1].CandidateSHA != strings.Repeat("d", 40) || wp.Attempts[0].CandidateSHA != late.CandidateSHA || wp.Attempts[0].State != "superseded" || st.Ledger.Spent != 4 || st.Ledger.Reserved != 0 {
		t.Fatal("late result changed the active candidate or double charged")
	}
	if err = admin.WithPublicationFence(ctx, "first", old.ExecutionID, 1, late.CandidateSHA, func() error { t.Fatal("stale push"); return nil }); !errors.Is(err, ErrConflict) {
		t.Fatalf("old fence %v", err)
	}
}

func TestReserveUnknownSixBlocksFiveAndSettleFourExactlyOnce(t *testing.T) {
	p := lifecyclePlan()
	p.Packages[1].Attempts = append([]Revision(nil), p.Packages[1].Attempts...)
	p.Packages[0].Attempts[0].Units = 6
	p.Packages[1].Attempts[0].Units = 5
	p.Packages[1].DependsOn = nil
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	ctx := context.Background()
	builds := 0
	build := func(context.Context, native.Request) (string, error) {
		builds++
		return "", errors.New("amount unknown")
	}
	first := fixtureController(t, dir, &p, build, passVerify)
	st, err := first.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	if builds != 1 || st.Work["second"].State != "blocked" || len(st.Work["second"].Attempts) != 0 || st.Ledger.Remaining != 4 {
		t.Fatalf("overspent initial reservation: %+v", st.Ledger)
	}
	st, err = first.Start(ctx, "start")
	if err != nil || builds != 1 || st.Ledger.Reserved != 6 {
		t.Fatal("duplicate start charge")
	}
	a := st.Work["first"].Attempts[0]
	units := int64(4)
	obs := WorkerObservation{ExecutionID: a.ID, Generation: 1, Terminal: true, CandidateSHA: strings.Repeat("c", 40), Units: &units}
	second := fixtureController(t, dir, &p, fixtureBuild, passVerify)
	for _, key := range []string{"settle", "settle", "same-observation-second-delivery"} {
		st, err = second.Observe(ctx, key, "first", obs)
		if err != nil || st.Ledger.Remaining != 6 || st.Ledger.Reserved != 0 || st.Ledger.Spent != 4 {
			t.Fatalf("bad settlement: %+v %v", st.Ledger, err)
		}
	}
	st, err = second.Pump(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Work["second"].Attempts) != 1 || st.Ledger.Remaining != 1 {
		t.Fatalf("new reservation not reevaluated: %+v", st.Ledger)
	}
}

func TestRepeatedFailureAndThreeCorrectionsRequireExplicitResume(t *testing.T) {
	for _, mode := range []string{"same", "different"} {
		t.Run(mode, func(t *testing.T) {
			p := lifecyclePlan()
			p.Packages = p.Packages[:1]
			p.Budget = 100
			firstRev := p.Packages[0].Attempts[0]
			p.Packages[0].Attempts = []Revision{firstRev, firstRev, firstRev, firstRev, firstRev}
			dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
			ctx := context.Background()
			builds := 0
			pass := false
			check := func(_ context.Context, contract verify.Contract, req verify.Request) (verify.Result, error) {
				builds++
				res := fixtureReceipt(contract, req, pass)
				if mode == "different" && !pass {
					res.Manifest.Conditions[0].Reason = req.AttemptID
					res.ManifestSHA256, _ = fingerprint(res.Manifest)
				}
				return res, nil
			}
			c := fixtureController(t, dir, &p, fixtureBuild, check)
			st, err := c.Start(ctx, "s")
			if err != nil {
				t.Fatal(err)
			}
			maxRuns := 2
			if mode == "different" {
				maxRuns = 4
			}
			for i := 1; i < maxRuns; i++ {
				c = fixtureController(t, dir, &p, fixtureBuild, check)
				st, err = c.Retry(ctx, "retry-"+string(rune('a'+i)), "first")
				if err != nil {
					t.Fatalf("retry %d: %v", i, err)
				}
			}
			if st.Work["first"].BlockedKind != "iteration" || builds != maxRuns {
				t.Fatal("bounded iteration did not stop")
			}
			if _, err = c.Retry(ctx, "extra", "first"); !errors.Is(err, ErrConflict) {
				t.Fatal("retry bypassed the bound")
			}
			if _, err = c.Pump(ctx); err != nil || builds != maxRuns {
				t.Fatal("restart bypassed the bound")
			}
			pass = true
			st, err = c.Resume(ctx, "resume", "first", "owner authorized next approved revision")
			if err != nil || builds != maxRuns+1 || st.Work["first"].State != "awaiting_acceptance" {
				t.Fatalf("resume failed %v", err)
			}
		})
	}
}

func TestSuccessfulBuildUsesObservedUsageAndRequiresMatchingHandleCommit(t *testing.T) {
	for _, mode := range []string{"measured", "unknown", "mismatch"} {
		t.Run(mode, func(t *testing.T) {
			p := lifecyclePlan()
			p.Packages = p.Packages[:1]
			p.Packages[0].Attempts[0].Units = 6
			p.Packages[0].Attempts[0].Meter = "files"
			c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, fixtureBuild, passVerify)
			c.Reconcile = func(_ context.Context, _ string, a Attempt) (WorkerObservation, error) {
				obs := WorkerObservation{ExecutionID: a.ID, Generation: a.Generation, Terminal: true, CandidateSHA: strings.Repeat("c", 40)}
				if mode == "measured" {
					amount := int64(4)
					obs.Units = &amount
				}
				if mode == "mismatch" {
					obs.CandidateSHA = strings.Repeat("d", 40)
				}
				return obs, nil
			}
			st, err := c.Start(context.Background(), "s")
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "measured":
				if st.Ledger.Remaining != 6 || st.Ledger.Spent != 4 || st.Ledger.Reserved != 0 {
					t.Fatal("used reservation as actual cost")
				}
			case "unknown":
				if st.Ledger.Remaining != 4 || st.Ledger.Spent != 0 || st.Ledger.Reserved != 6 {
					t.Fatal("released an unknown measurement")
				}
			case "mismatch":
				w := st.Work["first"]
				if w.State != "blocked" || w.RequestID != "" || st.Ledger.Reserved != 6 || w.Attempts[0].CandidateSHA != "" {
					t.Fatal("unmatched observation changed the candidate")
				}
				c.Reconcile = func(context.Context, string, Attempt) (WorkerObservation, error) {
					return WorkerObservation{}, ErrWorkerAbsent
				}
				if st, err = c.Pump(context.Background()); err != nil || len(st.Work["first"].Attempts) != 1 || st.Work["first"].State != "blocked" {
					t.Fatal("mismatch redispatched")
				}
			}
		})
	}
}

func TestDriveGrantedOnlyWakesForNewProtectedReceipt(t *testing.T) {
	p := lifecyclePlan()
	p.Packages = p.Packages[:1]
	p.Operations = append(p.Operations, "reverify")
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	ctx := context.Background()
	calls := 0
	ready := false
	digest := ""
	check := func(_ context.Context, contract verify.Contract, req verify.Request) (verify.Result, error) {
		calls++
		if ready {
			return fixtureReceipt(contract, req, true), nil
		}
		m := verify.Manifest{Request: req, Status: verify.Blocked, Reason: "independent build receipt unavailable"}
		return verify.Result{Status: verify.Blocked, Reason: m.Reason, Manifest: m}, nil
	}
	reopen := func() *Controller {
		c := fixtureController(t, dir, &p, fixtureBuild, check)
		c.WakeEvidence = func(verify.Contract, verify.Request) (string, error) { return digest, nil }
		return c
	}
	c := reopen()
	if err := c.DriveGranted(ctx); err != nil || calls != 0 {
		t.Fatal("tick started an unstarted phase")
	}
	st, err := c.Start(ctx, "s")
	if err != nil || calls != 1 || st.Work["first"].State != "blocked" {
		t.Fatal("missing initial observation")
	}
	for i := 0; i < 2; i++ {
		if err = c.DriveGranted(ctx); err != nil || calls != 1 {
			t.Fatal("repeated missing input")
		}
	}
	digest = strings.Repeat("1", 64)
	if err = c.DriveGranted(ctx); err != nil || calls != 2 {
		t.Fatalf("new receipt did not wake: %v %d", err, calls)
	}
	c = reopen()
	if err = c.DriveGranted(ctx); err != nil || calls != 2 {
		t.Fatal("same receipt redelivered after restart")
	}
	ready = true
	digest = strings.Repeat("2", 64)
	q := p
	q.Revoked = true
	c.CurrentPlan = func() (Plan, error) { return q, nil }
	if err = c.DriveGranted(ctx); err != nil || calls != 2 {
		t.Fatal("revoked plan drove new check")
	}
	q.Revoked = false
	if err = c.DriveGranted(ctx); err != nil || calls != 3 {
		t.Fatalf("replacement receipt did not complete %v", err)
	}
	st, err = c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	wp := st.Work["first"]
	if wp.State != "awaiting_acceptance" || wp.Attempts[0].Verification.Status != verify.Blocked || len(wp.Attempts[0].Rechecks) != 2 || gateCount(st, "gate_requested") != 1 {
		t.Fatal("lost first observation or duplicated human gate")
	}
	if err = c.DriveGranted(ctx); err != nil || calls != 3 {
		t.Fatal("approval wait reran checks")
	}
}
