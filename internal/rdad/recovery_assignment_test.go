package rdad

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestRecoveryAssignmentAndPreflightRetry(t *testing.T) {
	p := testPlan()
	p.Packages = p.Packages[:1]
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	c := fixtureController(t, dir, &p, fixtureBuild, passVerify)
	c.supported = func() bool { return false }
	ctx := context.Background()
	if _, err := c.Start(ctx, "start"); err != nil {
		t.Fatal(err)
	}
	view, err := c.View(ctx, p.Owner)
	if err != nil {
		t.Fatal(err)
	}
	blocked := view.Work["first"]
	if blocked.State != "blocked" || blocked.BlockedKind != "preflight" || blocked.Recovery == nil ||
		blocked.Recovery.Owner != p.Owner || blocked.Recovery.TargetOS != p.Packages[0].Contract.TargetOS || len(blocked.Attempts) != 0 {
		t.Fatalf("unexpected blocked assignment: %+v", blocked)
	}
	if _, err = c.View(ctx, "unassigned"); err != ErrForbidden {
		t.Fatalf("unauthorized view: %v", err)
	}
	// Reopen a record made by the earlier controller, which did not label this hold.
	saved, err := c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	saved.Work["first"].BlockedKind = ""
	if err := c.save(saved); err != nil {
		t.Fatal(err)
	}
	restarted := fixtureController(t, dir, &p, fixtureBuild, passVerify)
	for i := 0; i < 2; i++ {
		if _, err := restarted.Pump(ctx); err != nil {
			t.Fatal(err)
		}
	}
	view, err = restarted.View(ctx, p.Owner)
	if err != nil {
		t.Fatal(err)
	}
	work := view.Work["first"]
	if len(work.Attempts) != 1 || work.Recovery != nil || work.State != "awaiting_acceptance" {
		t.Fatalf("unexpected restored work: %+v", work)
	}
}
