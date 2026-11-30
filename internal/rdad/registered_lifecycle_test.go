package rdad

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

type registeredLifecycleAdapter struct {
	browserTestAdapter
	measurement  *int64
	ended        string
	completedSHA string
}

func (*registeredLifecycleAdapter) RequiresTerminalBeforeReassign() bool { return true }
func (a *registeredLifecycleAdapter) Observe(_ context.Context, _ string, v Attempt) (WorkerObservation, error) { //nolint:gocritic // Match the WorkerAdapter observation callback.
	o := WorkerObservation{ExecutionID: v.ID, Generation: v.Generation}
	if v.Generation == 1 && a.ended != "" {
		o.WorkerEnd = a.ended
		o.Terminal = true
		o.Units = a.measurement
	}
	if a.completedSHA != "" {
		o.Terminal = true
		o.CandidateSHA = a.completedSHA
		o.Units = a.measurement
	}
	return o, nil
}
func TestRegisteredLossReassignsOnlySettledGeneration(t *testing.T) {
	ctx := context.Background()
	p := lifecyclePlan()
	for i := range p.Packages {
		p.Packages[i].Capabilities = []string{"engine:codex"}
	}
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	adapter := &registeredLifecycleAdapter{}
	reopen := func() *Controller {
		c := fixtureController(t, dir, &p, fixtureBuild, passVerify)
		adapter.check = c.CheckDispatch
		c.Adapters = map[string]ExecutionAdapter{"codex": adapter}
		return c
	}
	c := reopen()
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	old := *latest(st.Work["first"])
	if _, err = c.Reassign(ctx, "early", "first", old.ID, 1, "worker unavailable"); !errors.Is(err, ErrConflict) {
		t.Fatal("reassigned before physical end", err)
	}
	adapter.ended = "lost"
	st, err = c.Pump(ctx)
	if err != nil || st.Work["first"].BlockedKind != "worker_stopped" || st.Ledger.Reserved != old.Reserved {
		t.Fatal("unsettled physical loss", st, err)
	}
	if _, err = c.Reassign(ctx, "early", "first", old.ID, 1, "worker unavailable"); !errors.Is(err, ErrConflict) {
		t.Fatal("lost cost was unconfirmed", err)
	}
	if err = c.CheckDispatch(ctx, adapter.jobs[0]); !errors.Is(err, ErrConflict) {
		t.Fatal("old lease still authorized", err)
	}
	cost := int64(2)
	adapter.measurement = &cost
	c = reopen()
	st, err = c.Pump(ctx)
	if err != nil || st.Ledger.Spent != cost || st.Ledger.Reserved != 0 {
		t.Fatal(st, err)
	}
	st, err = c.Reassign(ctx, "replacement", "first", old.ID, 1, "original charges known")
	if err != nil {
		t.Fatal(err)
	}
	newAttempt := latest(st.Work["first"])
	if newAttempt.Generation != 2 || newAttempt.BaseSHA != old.BaseSHA || len(adapter.jobs) != 2 {
		t.Fatalf("replacement=%+v old=%+v jobCount=%d state=%+v", *newAttempt, old, len(adapter.jobs), st.Work["first"])
	}
	stale := WorkerObservation{ExecutionID: old.ID, Generation: 1, Terminal: true, CandidateSHA: strings.Repeat("b", 40), Units: &cost}
	if _, err = c.Observe(ctx, "late", "first", stale); !errors.Is(err, ErrConflict) {
		t.Fatal("stale success attached", err)
	}
	st, err = c.Pump(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Work["first"].Attempts[0].CandidateSHA != "" || st.Ledger.Spent != cost || len(st.Work["second"].Attempts) != 0 {
		t.Fatal("late notification advanced work")
	}
}

func TestCancelCollectsAlreadyCompletedReceiptWithoutPromotingCandidate(t *testing.T) {
	ctx := context.Background()
	p := lifecyclePlan()
	p.Packages = p.Packages[:1]
	p.Packages[0].Capabilities = []string{"engine:codex"}
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	adapter := &registeredLifecycleAdapter{}
	reopen := func() *Controller {
		c := fixtureController(t, dir, &p, fixtureBuild, passVerify)
		adapter.check = c.CheckDispatch
		c.Adapters = map[string]ExecutionAdapter{"codex": adapter}
		return c
	}
	c := reopen()
	s, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	a := latest(s.Work["first"])
	actual := int64(2)
	adapter.measurement = &actual
	adapter.completedSHA = strings.Repeat("b", 40)
	if _, err = c.CancelExecution(ctx, "cancel", "first", a.ID, a.Generation, "owner cancel"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		s, err = reopen().Pump(ctx)
		if err != nil {
			t.Fatal(err)
		}
		w := s.Work["first"]
		if w.State != "canceled" || latest(w).CandidateSHA != "" || s.Ledger.Spent != actual || s.Ledger.Reserved != 0 {
			t.Fatal(w, s.Ledger)
		}
	}
}
