package rdad

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/publish"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func TestDriveRecoversSupersededLeaseAndTerminalMeterAfterRestart(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		name := "active"
		if revoked {
			name = "revoked"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
			p := lifecyclePlan()
			p.Budget = 14
			p.Packages[0].Attempts = append([]Revision(nil), p.Packages[0].Attempts...)
			p.Packages[0].Attempts[0].Meter = "files"
			lost := fixtureController(t, dir, &p, func(context.Context, native.Request) (string, error) { return "", errors.New("acceptance reply lost") }, passVerify)
			st, err := lost.Start(ctx, "start")
			if err != nil {
				t.Fatal(err)
			}
			firstID := st.Work["first"].Attempts[0].ID
			admin := fixtureController(t, dir, &p, fixtureBuild, passVerify)
			st, err = admin.Reassign(ctx, "replace", "first", firstID, 1, "worker lost")
			if err != nil {
				t.Fatal(err)
			}
			w := st.Work["first"]
			if len(w.Attempts) != 2 || w.Attempts[0].Terminated || !w.Attempts[1].Terminated || w.Attempts[1].Spent != nil || w.State != "verified" || st.Work["second"].BlockedKind != "unresolved_worker" {
				t.Fatalf("unexpected interrupted state: %+v, %+v", w, st.Work["second"])
			}
			builds := 0
			reboot := fixtureController(t, dir, &p, func(ctx context.Context, r native.Request) (string, error) { builds++; return fixtureBuild(ctx, r) }, passVerify)
			reboot.CurrentPlan = func() (Plan, error) { live := p; live.Revoked = revoked; return live, nil }
			polls := 0
			reboot.Reconcile = func(ctx context.Context, wp string, a Attempt) (WorkerObservation, error) {
				polls++
				amount := int64(1)
				o := WorkerObservation{ExecutionID: a.ID, Generation: a.Generation, Terminal: true, Units: &amount}
				switch {
				case wp == "first" && a.Generation == 1:
					o.CandidateSHA = strings.Repeat("e", 40)
				case wp == "first" && a.Generation == 2:
					amount = 2 // cost-only after acknowledged success
				case wp == "second":
					o.CandidateSHA = strings.Repeat("c", 40)
				default:
					t.Fatal("unexpected worker", wp, a)
				}
				return o, nil
			}
			if err = reboot.DriveGranted(ctx); err != nil {
				t.Fatal(err)
			}
			st, err = reboot.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			w = st.Work["first"]
			if w.State != "verified" || !w.Attempts[0].Terminated || w.Attempts[0].State != "superseded" || w.Attempts[0].CandidateSHA != strings.Repeat("e", 40) || w.Attempts[0].Spent == nil || *w.Attempts[0].Spent != 1 || w.Attempts[1].CandidateSHA != strings.Repeat("d", 40) || w.Attempts[1].Spent == nil || *w.Attempts[1].Spent != 2 {
				t.Fatalf("stale or missing settlement: %+v", w)
			}
			if revoked {
				if builds != 0 || polls != 2 || len(st.Work["second"].Attempts) != 0 || st.Ledger.Spent != 3 {
					t.Fatalf("revoked work dispatched: %+v", st)
				}
			} else if builds != 1 || polls != 3 || st.Work["second"].State != "awaiting_acceptance" || st.Ledger.Spent != 4 {
				t.Fatalf("recovery did not resume work: %+v", st)
			}
			prev := len(st.Events)
			prevPolls := polls
			if err = reboot.DriveGranted(ctx); err != nil {
				t.Fatal(err)
			}
			st, err = reboot.Snapshot()
			if err != nil || len(st.Events) != prev || polls != prevPolls || st.Ledger.Reserved != 0 {
				t.Fatal("duplicate charge or stale reservation")
			}
		})
	}
}

type laggingRemote struct {
	ref        string
	dispatches int
}

func (r *laggingRemote) Observe(context.Context, publish.Grant) (publish.Observation, error) {
	return publish.Observation{RemoteID: "protected-fixture", SHA: r.ref}, nil
}
func (r *laggingRemote) Push(_ context.Context, _ publish.Grant, _, _ string, _ *os.File, guard func() error) error {
	if err := guard(); err != nil {
		return err
	}
	r.dispatches++
	return nil
}

func TestDriveReconcilesAncestorPublicationBeforeWork(t *testing.T) {
	for _, mode := range []string{"published", "conflict", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			p := lifecyclePlan()
			g := PublicationGrant{Remote: "fixture.git", Ref: "refs/heads/test", ExpectedOld: publish.Absent}
			p.Packages[0].Publication = &g
			dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
			interrupted, stop := context.WithCancel(context.Background())
			defer stop()
			c := fixtureController(t, dir, &p, fixtureBuild, func(_ context.Context, contract verify.Contract, r verify.Request) (verify.Result, error) {
				stop()
				return fixtureReceipt(contract, r, true), nil
			})
			r := &laggingRemote{ref: publish.Absent}
			c.Publisher = r
			st, err := c.Start(interrupted, "start")
			if !errors.Is(err, context.Canceled) || st.Work["first"].State != "verified" || len(st.Work["second"].Attempts) != 0 {
				t.Fatalf("bad crash window: %+v %v", st, err)
			}
			ctx := context.Background()
			st, err = c.Publish(ctx, "send", "first")
			if !errors.Is(err, ErrConflict) || st.Work["first"].Publications["send"].Status != "unknown" || r.dispatches != 1 {
				t.Fatalf("bad publication window: %+v %v", st, err)
			}
			builds := 0
			reboot := fixtureController(t, dir, &p, func(ctx context.Context, r native.Request) (string, error) { builds++; return fixtureBuild(ctx, r) }, passVerify)
			reboot.Publisher = r
			if err = reboot.DriveGranted(ctx); err != nil {
				t.Fatal(err)
			}
			st, err = reboot.Snapshot()
			if err != nil || builds != 0 || st.Work["second"].BlockedKind != "publication" || len(st.Work["second"].Attempts) != 0 || !strings.Contains(st.Work["second"].Reason, "unknown") {
				t.Fatalf("unresolved publication allowed reservation: %+v", st)
			}
			if mode == "conflict" {
				r.ref = strings.Repeat("a", 40)
			} else {
				r.ref = st.Work["first"].Attempts[0].CandidateSHA
			}
			if mode == "revoked" {
				reboot.CurrentPlan = func() (Plan, error) { live := p; live.Revoked = true; return live, nil }
			}
			if err = reboot.DriveGranted(ctx); err != nil {
				t.Fatal(err)
			}
			st, err = reboot.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			pub := st.Work["first"].Publications["send"]
			if r.dispatches != 1 || pub.ObservedSHA != r.ref {
				t.Fatal("recovery rewrote or failed to observe remote")
			}
			switch mode {
			case "published":
				if pub.Status != "published" || builds != 1 || st.Work["second"].State != "awaiting_acceptance" {
					t.Fatalf("confirmed ref did not resume: %+v", st)
				}
			case "conflict":
				if pub.Status != "conflict" || builds != 0 || len(st.Work["second"].Attempts) != 0 || !strings.Contains(st.Work["second"].Reason, "conflict") {
					t.Fatalf("external writer lost or denial reason stale: %+v", st)
				}
			case "revoked":
				if pub.Status != "published" || builds != 0 || len(st.Work["second"].Attempts) != 0 {
					t.Fatalf("revocation bypassed or observational recovery stopped: %+v", st)
				}
			}
			count := len(st.Events)
			if err = reboot.DriveGranted(ctx); err != nil {
				t.Fatal(err)
			}
			st, err = reboot.Snapshot()
			if err != nil || len(st.Events) != count || r.dispatches != 1 {
				t.Fatal("duplicate recovery")
			}
		})
	}
}

func TestRevokedDriveConfirmsIssuedCancellation(t *testing.T) {
	p := lifecyclePlan()
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	ctx := context.Background()
	c := fixtureController(t, dir, &p, func(context.Context, native.Request) (string, error) { return "", errors.New("handle unknown") }, passVerify)
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	a := st.Work["first"].Attempts[0]
	st, err = c.CancelExecution(ctx, "cancel", "first", a.ID, a.Generation, "owner canceled")
	if err != nil || st.Work["first"].State != "cancel_requested" {
		t.Fatal("unconfirmed cancellation lost")
	}
	p.Revoked = true
	reboot := fixtureController(t, dir, &p, func(context.Context, native.Request) (string, error) { t.Fatal("revoked driver built"); return "", nil }, passVerify)
	reboot.Reconcile = func(context.Context, string, Attempt) (WorkerObservation, error) {
		return WorkerObservation{ExecutionID: a.ID, Generation: a.Generation, Terminal: true}, nil
	}
	if err = reboot.DriveGranted(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = reboot.Snapshot()
	if err != nil || st.Work["first"].State != "canceled" || st.Ledger.Reserved != a.Reserved {
		t.Fatal("lost late termination or unknown cost")
	}
	cost := int64(2)
	reboot.Reconcile = func(context.Context, string, Attempt) (WorkerObservation, error) {
		return WorkerObservation{ExecutionID: a.ID, Generation: a.Generation, Terminal: true, Units: &cost}, nil
	}
	if err = reboot.DriveGranted(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = reboot.Snapshot()
	if err != nil || st.Ledger.Spent != 2 || st.Ledger.Reserved != 0 || len(st.Work["second"].Attempts) != 0 || gateCount(st, "canceled") != 1 || gateCount(st, "settled") != 1 {
		t.Fatal("late cost did not converge once")
	}
}
