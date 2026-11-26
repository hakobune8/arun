package rdad

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func TestProposalArrivesAfterKickoff(t *testing.T) {
	p := testPlan()
	p.Packages = p.Packages[:1]
	p.Packages[0].Attempts = []Revision{{ProposalPaths: []string{"out.txt"}, Units: 1}}
	root := t.TempDir()
	c := fixtureController(t, filepath.Join(root, "state"), p, fixtureBuild, func(_ context.Context, c verify.Contract, r verify.Request) (verify.Result, error) {
		return fixtureReceipt(c, r, true), nil
	})
	c.Proposals = &ProposalStore{Inbox: t.TempDir(), Directory: t.TempDir()}
	ctx := context.Background()
	st, err := c.Start(ctx, "kickoff")
	if err != nil || st.Work["first"].State != "awaiting_proposal" || len(st.Work["first"].Attempts) != 0 {
		t.Fatalf("kickoff: %+v %v", st, err)
	}
	body := Proposal{Goal: p.Goal, Phase: p.Phase, PlanVersion: p.Version, WP: "first", Revision: 1, BaseSHA: p.Packages[0].BaseSHA, Edits: []native.Edit{{Path: "out.txt", Content: "correct"}}}
	raw, _ := json.Marshal(body)
	if err := os.WriteFile(filepath.Join(c.Proposals.Inbox, "first-r1.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	st, err = c.Pump(ctx)
	if err != nil || len(st.Work["first"].Attempts) != 1 {
		t.Fatalf("pump: %+v %v", st, err)
	}
	a := st.Work["first"].Attempts[0]
	if len(a.ProposalSHA256) != 64 {
		t.Fatal("proposal intent missing")
	}
	if err := os.WriteFile(filepath.Join(c.Proposals.Inbox, "first-r1.json"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	edits, err := c.editsFor(p.Packages[0], a)
	if err != nil || len(edits) != 1 || edits[0].Content != "correct" {
		t.Fatalf("unstable intent: %+v %v", edits, err)
	}
}

func TestGrantedRecoveryWaitsForNextProposalAndStopsAtIterationLimit(t *testing.T) {
	p := lifecyclePlan()
	p.Packages = p.Packages[:1]
	p.Budget = 8
	rev := Revision{ProposalPaths: []string{"out.txt"}, Units: 1}
	p.Packages[0].Attempts = []Revision{rev, rev, rev}
	ctx := context.Background()
	c := fixtureController(t, filepath.Join(t.TempDir(), "phase"), p, fixtureBuild, func(_ context.Context, ct verify.Contract, req verify.Request) (verify.Result, error) {
		return fixtureReceipt(ct, req, false), nil
	})
	c.Proposals = &ProposalStore{Inbox: t.TempDir(), Directory: t.TempDir()}
	if _, err := c.Start(ctx, "start"); err != nil {
		t.Fatal(err)
	}
	submit := func(name string, index int, base string) {
		t.Helper()
		raw, err := json.Marshal(Proposal{Goal: p.Goal, Phase: p.Phase, PlanVersion: p.Version, WP: "first", Revision: index, BaseSHA: base, Edits: []native.Edit{{Path: "out.txt", Content: name}}})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(c.Proposals.Inbox, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	tick := func() *Work {
		t.Helper()
		if err := c.DriveGranted(ctx); err != nil {
			t.Fatal(err)
		}
		st, err := c.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		return st.Work["first"]
	}
	submit("first-r1.json", 1, p.Packages[0].BaseSHA)
	w := tick()
	if w.State != "awaiting_proposal" || len(w.Attempts) != 1 {
		t.Fatalf("first failure did not wait for its approved repair: %+v", w)
	}
	if w = tick(); len(w.Attempts) != 1 {
		t.Fatal("empty inbox dispatched work")
	}
	submit("first-r2.json", 2, w.Attempts[0].CandidateSHA)
	w = tick()
	if w.State != "blocked" || w.BlockedKind != "iteration" || len(w.Attempts) != 2 {
		t.Fatalf("want bounded hold after identical failures: %+v", w)
	}
	submit("first-r3.json", 3, w.Attempts[1].CandidateSHA)
	if w = tick(); len(w.Attempts) != 2 || w.BlockedKind != "iteration" {
		t.Fatal("new proposal bypassed hold")
	}
}
