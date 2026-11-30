package rdad

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func gateFixture(t *testing.T) (*Controller, Plan) {
	t.Helper()
	p := testPlan()
	p.Packages = p.Packages[:1]
	p.Operations = append(p.Operations, "decide", "revise", "reverify", "cancel_gate")
	c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, fixtureBuild, passVerify)
	return c, p
}
func gateAnswer(st *State, wp, action string) Answer {
	r := st.Requests[st.Work[wp].RequestID]
	return Answer{RequestID: r.ID, Target: r.Target, Action: action, Reason: "reviewed"}
}
func gateCount(st *State, action string) int {
	n := 0
	for i := range st.Events {
		e := &st.Events[i]
		if e.Action == action {
			n++
		}
	}
	return n
}

func TestProjectDecisionIsBoundEvenForIdenticalPlansAndReceipts(t *testing.T) {
	ctx := context.Background()
	_, plan := gateFixture(t)
	fixedReceipt := func(_ context.Context, contract verify.Contract, request verify.Request) (verify.Result, error) {
		r := fixtureReceipt(contract, request, true)
		r.Manifest.ObservedAt = time.Unix(1, 0).UTC()
		r.ManifestSHA256, _ = fingerprint(r.Manifest)
		return r, nil
	}
	open := func(dir, project string) *Controller {
		c := fixtureController(t, dir, &plan, fixtureBuild, fixedReceipt)
		c.ProjectID = project
		return c
	}
	dir := rdadtest.PrivateTempDir(t)
	a := open(filepath.Join(dir, "a"), "a")
	b := open(filepath.Join(dir, "b"), "b")
	begin := func(c *Controller) Answer {
		st, err := c.Start(ctx, "same-key")
		if err != nil {
			t.Fatal(err)
		}
		return gateAnswer(st, "first", "approve")
	}
	answerA, answerB := begin(a), begin(b)
	keyA, _ := answerA.Target.key()
	keyB, _ := answerB.Target.key()
	if keyA != keyB || answerA.RequestID == answerB.RequestID {
		t.Fatal("identical targets must still get project-specific requests")
	}
	if _, err := b.Decide(ctx, plan.Owner, answerA); !errors.Is(err, ErrConflict) {
		t.Fatalf("answer for a different project: %v", err)
	}
	b = open(b.dir, "b")
	if _, err := b.Decide(ctx, plan.Owner, answerB); err != nil {
		t.Fatal(err)
	}
	first, err := a.View(ctx, plan.Owner)
	if err != nil || first.Work["first"].State != "awaiting_acceptance" {
		t.Fatalf("independent decision changed project a: %v", err)
	}
	if _, err := open(b.dir, "a").Snapshot(); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted another project's store: %v", err)
	}
}

func TestMalformedDecisionRecordCannotBreakProjectList(t *testing.T) {
	c, p := gateFixture(t)
	ctx := context.Background()
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	st.Requests["damaged"] = nil
	if err := c.save(st); err != nil {
		t.Fatal(err)
	}
	if _, err := c.View(ctx, p.Owner); err == nil {
		t.Fatal("expected a project-level read error for a damaged decision record")
	}
}

func TestViewExcludesDecisionForMismatchedVerification(t *testing.T) {
	c, p := gateFixture(t)
	ctx := context.Background()
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	id := st.Work["first"].RequestID
	st.Requests[id].Target.ManifestSHA256 = strings.Repeat("0", 64)
	if err := c.save(st); err != nil {
		t.Fatal(err)
	}
	view, err := c.View(ctx, p.Owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Requests[id].AllowedDecisions) != 0 {
		t.Fatal("an old verification is listed as actionable")
	}
}

func TestGateRevisedCandidateRejectsOldAndPreservesAcceptedHistory(t *testing.T) {
	c, _ := gateFixture(t)
	ctx := context.Background()
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	a := gateAnswer(st, "first", "approve")
	st, err = c.Revise(ctx, "new", "first")
	if err != nil {
		t.Fatal(err)
	}
	b := gateAnswer(st, "first", "approve")
	if a.RequestID == b.RequestID || a.Target.CandidateSHA == b.Target.CandidateSHA || st.Requests[a.RequestID].State != "superseded" {
		t.Fatal("A did not expire on revision")
	}
	for i := 0; i < 2; i++ {
		if _, err = c.Decide(ctx, "owner", a); !errors.Is(err, ErrConflict) {
			t.Fatalf("accepted stale response: %v", err)
		}
	}
	st, err = c.Decide(ctx, "owner", b)
	if err != nil || st.Work["first"].State != "accepted" {
		t.Fatalf("B rejected: %v", err)
	}
	if gateCount(st, "gate_decided") != 1 || gateCount(st, "gate_answer_denied") != 1 {
		t.Fatal("duplicate notifications or decisions")
	}
	for _, event := range st.Events {
		switch event.Action {
		case "gate_decided":
			if event.RequestID != b.RequestID || event.CandidateSHA != b.Target.CandidateSHA || event.ManifestSHA256 != b.Target.ManifestSHA256 {
				t.Fatalf("decision evidence differs from accepted candidate: %+v", event)
			}
		case "gate_answer_denied":
			if event.CandidateSHA != "" || event.ManifestSHA256 != "" {
				t.Fatal("denied answer acquired decision evidence")
			}
		}
	}
	if _, err = c.Decide(ctx, "owner", b); err != nil {
		t.Fatal(err)
	}
	st, err = c.Reverify(ctx, "again", "first")
	if err != nil {
		t.Fatal(err)
	}
	next := gateAnswer(st, "first", "approve")
	if next.RequestID == b.RequestID || next.Target.CandidateSHA != b.Target.CandidateSHA || next.Target.ManifestSHA256 == b.Target.ManifestSHA256 {
		t.Fatal("no new same-SHA verification window")
	}
	st, err = c.Decide(ctx, "owner", b)
	if err != nil || st.Requests[b.RequestID].Decision == nil || st.Work["first"].State != "awaiting_acceptance" {
		t.Fatal("replay of a prior approved decision accepted a new target")
	}
	b.Action = "reject"
	if _, err = c.Decide(ctx, "owner", b); !errors.Is(err, ErrConflict) {
		t.Fatal("allowed contradictory answer")
	}
}

func TestEveryTargetComponentAndProtectedOutputs(t *testing.T) {
	c, p := gateFixture(t)
	ctx := context.Background()
	p.Packages[0].RecheckContracts = []verify.Contract{p.Packages[0].Contract, p.Packages[0].Contract}
	p.Packages[0].RecheckContracts[1].Version = "spec-2"
	calls := 0
	check := func(_ context.Context, approved verify.Contract, req verify.Request) (verify.Result, error) {
		result := fixtureReceipt(approved, req, true)
		calls++
		out := strings.Repeat("a", 64)
		if calls > 1 {
			out = strings.Repeat("b", 64)
		}
		result.Manifest.Outputs = []verify.Output{{Path: "dist/verified.bin", SHA256: out}}
		result.ManifestSHA256, _ = fingerprint(result.Manifest)
		return result, nil
	}
	c = fixtureController(t, c.dir, &p, fixtureBuild, check)
	st, err := c.Start(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	a := gateAnswer(st, "first", "approve")
	if len(a.Target.Artifacts) != 2 || a.Target.Artifacts[0].Path != "dist/verified.bin" {
		t.Fatal("missing protected output or unstable ordering")
	}
	for _, component := range []string{"contractVersion", "contractSHA", "commit", "artifact", "manifest", "duplicate"} {
		t.Run(component, func(t *testing.T) {
			changed := a
			changed.Target.Artifacts = slices.Clone(a.Target.Artifacts)
			switch component {
			case "contractVersion":
				changed.Target.ContractVersion = "other"
			case "contractSHA":
				changed.Target.ContractSHA256 = strings.Repeat("f", 64)
			case "commit":
				changed.Target.CandidateSHA = strings.Repeat("e", 40)
			case "artifact":
				changed.Target.Artifacts[0].SHA256 = strings.Repeat("e", 64)
			case "manifest":
				changed.Target.ManifestSHA256 = strings.Repeat("1", 64)
			case "duplicate":
				changed.Target.Artifacts = append(changed.Target.Artifacts, changed.Target.Artifacts[0])
			}
			if _, err = c.Decide(ctx, "owner", changed); !errors.Is(err, ErrConflict) {
				t.Fatalf("different target accepted: %v", err)
			}
		})
	}
	st, err = c.Reverify(ctx, "again-1", "first")
	if err != nil {
		t.Fatal(err)
	}
	b := gateAnswer(st, "first", "approve")
	if a.Target.CandidateSHA != b.Target.CandidateSHA || a.Target.ContractSHA256 != b.Target.ContractSHA256 || a.Target.Artifacts[0].SHA256 == b.Target.Artifacts[0].SHA256 {
		t.Fatal("unverified output replacement")
	}
	st, err = c.Reverify(ctx, "again-2", "first")
	if err != nil {
		t.Fatal(err)
	}
	d := gateAnswer(st, "first", "approve")
	if b.Target.CandidateSHA != d.Target.CandidateSHA || b.Target.ContractVersion == d.Target.ContractVersion || d.Target.ContractVersion != "spec-2" {
		t.Fatal("protected contract not rotated")
	}
	if _, err = c.Decide(ctx, "owner", b); !errors.Is(err, ErrConflict) {
		t.Fatalf("old contract answer: %v", err)
	}
	slices.Reverse(d.Target.Artifacts)
	if _, err = c.Decide(ctx, "owner", d); err != nil {
		t.Fatalf("artifact list order changed identity: %v", err)
	}
}

func TestOnlyDesignatedGatesAndDecisionOutcomes(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		p := testPlan()
		if explicit {
			enabled := true
			p.Packages[0].HumanGate = &enabled
		}
		p.Operations = append(p.Operations, "decide")
		c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, fixtureBuild, passVerify)
		st, err := c.Start(context.Background(), "s")
		if err != nil {
			t.Fatal(err)
		}
		if explicit {
			if st.Work["second"].State != "pending" || st.Work["first"].RequestID == "" {
				t.Fatal("explicit human boundary bypassed")
			}
			st, err = c.Decide(context.Background(), p.Owner, gateAnswer(st, "first", "approve"))
			if err != nil || len(st.Work["second"].Attempts) != 1 || gateCount(st, "gate_requested") != 2 {
				t.Fatalf("manual kick required: %v", err)
			}
		} else if st.Work["first"].State != "verified" || st.Work["first"].RequestID != "" || len(st.Requests) != 1 || gateCount(st, "gate_requested") != 1 {
			t.Fatal("redundant intermediate gate")
		}
	}
	for action, state := range map[string]string{"return": "changes_requested", "reject": "rejected"} {
		c, p := gateFixture(t)
		ctx := context.Background()
		st, err := c.Start(ctx, "s")
		if err != nil {
			t.Fatal(err)
		}
		in := gateAnswer(st, "first", action)
		st, err = c.Decide(ctx, p.Owner, in)
		if err != nil || st.Work["first"].State != state || st.Requests[in.RequestID].Decision.Actor != p.Owner {
			t.Fatalf("%s: %v", action, err)
		}
		if _, err = c.Decide(ctx, p.Owner, in); err != nil {
			t.Fatal(err)
		}
		in.Action = "approve"
		if _, err = c.Decide(ctx, p.Owner, in); !errors.Is(err, ErrConflict) {
			t.Fatal("contradictory decision")
		}
	}
}

func TestGrantExpiryDelegatedScopeCancellationAndConcurrentAnswers(t *testing.T) {
	c, p := gateFixture(t)
	ctx := context.Background()
	p.Delegates = []Delegation{{Actor: "reviewer", WP: "first", Operations: []string{"view", "decide"}, Expires: p.Expires}}
	c.CurrentPlan = func() (Plan, error) { return p, nil }
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	in := gateAnswer(st, "first", "approve")
	if _, err = c.Decide(ctx, "", in); !errors.Is(err, ErrForbidden) {
		t.Fatal("anonymous decision")
	}
	p.Delegates[0].Revoked = true
	if _, err = c.Decide(ctx, "reviewer", in); !errors.Is(err, ErrForbidden) {
		t.Fatal("revoked delegate")
	}
	p.Delegates[0].Revoked = false
	p.Delegates[0].Expires = time.Now().Add(-time.Minute)
	if _, err = c.Decide(ctx, "reviewer", in); !errors.Is(err, ErrForbidden) {
		t.Fatal("expired delegate")
	}
	p.Delegates[0].Expires = p.Expires
	good := in
	bad := in
	bad.Action = "return"
	out := make(chan error, 2)
	var wg sync.WaitGroup
	for _, answer := range []Answer{good, bad} {
		wg.Add(1)
		go func(a Answer) { defer wg.Done(); _, err := c.Decide(ctx, "reviewer", a); out <- err }(answer)
	}
	wg.Wait()
	close(out)
	ok, conflicts := 0, 0
	for err := range out {
		if err == nil {
			ok++
		} else if errors.Is(err, ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if ok != 1 || conflicts != 1 {
		t.Fatal("concurrent answers did not serialize")
	}
	st, err = c.View(ctx, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	original := st.Requests[in.RequestID].Decision
	p.Delegates[0].Operations = []string{"view"}
	in.Action = original.Action
	if _, err = c.Decide(ctx, "reviewer", in); err != nil {
		t.Fatal("exact replay should need view only")
	}
	p.Delegates[0].Revoked = true
	if _, err = c.Decide(ctx, "reviewer", in); !errors.Is(err, ErrForbidden) {
		t.Fatal("data leaked after read delegation was revoked")
	}

	c2, plan2 := gateFixture(t)
	st, err = c2.Start(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	old := gateAnswer(st, "first", "approve")
	if _, err = c2.CancelGate(ctx, plan2.Owner, old.RequestID); err != nil {
		t.Fatal(err)
	}
	if _, err = c2.Decide(ctx, plan2.Owner, old); !errors.Is(err, ErrConflict) {
		t.Fatal("canceled request accepted")
	}
	c3, plan3 := gateFixture(t)
	plan3.Expires = time.Now().Add(150 * time.Millisecond)
	c3 = fixtureController(t, c3.dir, &plan3, fixtureBuild, passVerify)
	st, err = c3.Start(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	in = gateAnswer(st, "first", "approve")
	time.Sleep(time.Until(plan3.Expires) + time.Millisecond)
	if _, err = c3.Decide(ctx, plan3.Owner, in); !errors.Is(err, ErrConflict) {
		t.Fatal("expired approval accepted")
	}
}

func TestOldAwaitingRecordsAndMissingEvidence(t *testing.T) {
	c, p := gateFixture(t)
	ctx := context.Background()
	st, err := c.Start(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	// Serialize the WP-01 shape as if the prior binary had just closed.
	st.Requests = nil
	st.Work["first"].RequestID = ""
	kept := []Event{}
	for i := range st.Events {
		e := &st.Events[i]
		if e.Action != "gate_requested" {
			kept = append(kept, *e)
		}
	}
	st.Events = kept
	b, _ := json.Marshal(st)
	if err = os.WriteFile(filepath.Join(c.dir, "phase.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		st, err = c.View(ctx, p.Owner)
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(st.Requests) != 1 || gateCount(st, "gate_requested") != 1 {
		t.Fatal("legacy migration duplicated the request")
	}
	c.CheckEvidence = func(context.Context, verify.Contract, verify.Request, string) error { return os.ErrNotExist }
	if _, err = c.Decide(ctx, p.Owner, gateAnswer(st, "first", "approve")); !errors.Is(err, ErrConflict) {
		t.Fatal("accepted missing evidence")
	}
}

func TestReverifyCanRecoverMissingOutputReceiptButNotUnknownBuild(t *testing.T) {
	c, p := gateFixture(t)
	ctx := context.Background()
	c.verify = func(context.Context, verify.Contract, verify.Request) (verify.Result, error) {
		return verify.Result{Status: "Blocked", Reason: "output not available"}, os.ErrNotExist
	}
	st, err := c.Start(ctx, "s")
	if err != nil || st.Work["first"].State != "blocked" {
		t.Fatal("missing initial output not blocked")
	}
	c.verify = passVerify
	st, err = c.Reverify(ctx, "recheck", "first")
	if err != nil || st.Work["first"].State != "awaiting_acceptance" {
		t.Fatalf("could not recover independent check: %v", err)
	}
	c2 := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, func(context.Context, native.Request) (string, error) { return "", os.ErrNotExist }, passVerify)
	if _, err = c2.Start(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if _, err = c2.Reverify(ctx, "recheck", "first"); !errors.Is(err, ErrConflict) {
		t.Fatal("unknown build fabricated a verified candidate")
	}
}

func TestDelegateSeesOnlyExplicitlyAssignedWork(t *testing.T) {
	p := testPlan()
	p.Operations = append(p.Operations, "decide")
	p.Delegates = []Delegation{{WP: "second", Actor: "reader", Operations: []string{"view"}, Expires: p.Expires}}
	c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, fixtureBuild, passVerify)
	if _, err := c.Start(context.Background(), "start"); err != nil {
		t.Fatal(err)
	}
	view, err := c.View(context.Background(), "reader")
	if err != nil || view.Work["first"] != nil || len(view.Work) != 1 || view.Work["second"] == nil || len(view.GatePlan) != 1 ||
		len(view.Requests[view.Work["second"].RequestID].AllowedDecisions) != 0 {
		t.Fatalf("overbroad delegate view: %+v %v", view, err)
	}
	for i := range view.Events {
		e := &view.Events[i]
		if e.WP != "second" {
			t.Fatal("another WP's audit escaped scope")
		}
	}
}

func TestContractAdvancesAcrossNewAttemptsAndRestarts(t *testing.T) {
	for _, mode := range []string{"returned", "failed"} {
		t.Run(mode, func(t *testing.T) {
			_, p := gateFixture(t)
			strict := p.Packages[0].Contract
			strict.Version = "strict-c2"
			final := strict
			final.Version = "strict-c3"
			p.Packages[0].RecheckContracts = []verify.Contract{strict, final}
			dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
			ctx := context.Background()
			var contracts []string
			check := func(_ context.Context, contract verify.Contract, req verify.Request) (verify.Result, error) {
				contracts = append(contracts, contract.Version)
				fail := mode == "failed" && len(contracts) == 2
				return fixtureReceipt(contract, req, !fail), nil
			}
			first := fixtureController(t, dir, &p, fixtureBuild, check)
			st, err := first.Start(ctx, "start")
			if err != nil {
				t.Fatal(err)
			}
			old := gateAnswer(st, "first", "approve")
			st, err = first.Reverify(ctx, "use-c2", "first")
			if err != nil {
				t.Fatal(err)
			}
			if mode == "returned" {
				in := gateAnswer(st, "first", "return")
				if in.Target.ContractVersion != strict.Version {
					t.Fatal("recheck did not use C2")
				}
				if _, err = first.Decide(ctx, p.Owner, in); err != nil {
					t.Fatal(err)
				}
			} else if st.Work["first"].State != "failed" {
				t.Fatal("expected failure under C2")
			}
			second := fixtureController(t, dir, &p, fixtureBuild, check)
			if mode == "failed" {
				st, err = second.Retry(ctx, "new-build", "first")
			} else {
				st, err = second.Revise(ctx, "new-build", "first")
			}
			if err != nil {
				t.Fatal(err)
			}
			revised := gateAnswer(st, "first", "approve")
			if revised.Target.CandidateSHA == old.Target.CandidateSHA || revised.Target.ContractVersion != strict.Version ||
				*st.Work["first"].ContractIndex != 1 || !slices.Equal(contracts, []string{p.Packages[0].Contract.Version, strict.Version, strict.Version}) {
				t.Fatalf("wrong contract after new build: %v %+v", contracts, revised.Target)
			}
			if _, err = second.Decide(ctx, p.Owner, old); !errors.Is(err, ErrConflict) {
				t.Fatal("old C1 accepted")
			}
			checkedAtDecision := ""
			second.CheckEvidence = func(_ context.Context, c verify.Contract, _ verify.Request, _ string) error {
				checkedAtDecision = c.Version
				return nil
			}
			st, err = second.Decide(ctx, p.Owner, revised)
			if err != nil || checkedAtDecision != strict.Version {
				t.Fatalf("did not check C2 evidence: %q %v", checkedAtDecision, err)
			}
			if st.Work["first"].Attempts[0].Verification.Manifest.ContractVersion != p.Packages[0].Contract.Version {
				t.Fatal("initial C1 observation was overwritten")
			}
			third := fixtureController(t, dir, &p, fixtureBuild, check)
			st, err = third.Reverify(ctx, "use-c3", "first")
			if err != nil {
				t.Fatal(err)
			}
			if *st.Work["first"].ContractIndex != 2 || gateAnswer(st, "first", "approve").Target.ContractVersion != final.Version {
				t.Fatal("reverification restarted the contract sequence")
			}
		})
	}
}

func TestLegacyAttemptScopedContractsCannotReviveOlderAcceptance(t *testing.T) {
	_, p := gateFixture(t)
	ctx := context.Background()
	c2 := p.Packages[0].Contract
	c2.Version = "c2"
	c3 := c2
	c3.Version = "c3"
	p.Packages[0].RecheckContracts = []verify.Contract{c2, c3}
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	c := fixtureController(t, dir, &p, fixtureBuild, passVerify)
	if _, err := c.Start(ctx, "start"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reverify(ctx, "contract-two", "first"); err != nil {
		t.Fatal(err)
	}
	st, err := c.Revise(ctx, "build-two", "first")
	if err != nil {
		t.Fatal(err)
	}
	st, err = c.Decide(ctx, p.Owner, gateAnswer(st, "first", "approve"))
	if err != nil {
		t.Fatal(err)
	}
	// Encode the old attempt-local layout: attempt 1 reached C2, but attempt 2
	// was erroneously verified and accepted under C1. Retain its signed subject.
	wp := st.Work["first"]
	wp.ContractIndex = nil
	latest := &wp.Attempts[1]
	req := latest.Verification.Manifest.Request
	old := fixtureReceipt(p.Packages[0].Contract, req, true)
	latest.Verification = &old
	target, _, err := acceptanceTarget(p.Packages[0].Contract, wp)
	if err != nil {
		t.Fatal(err)
	}
	oldRequest := wp.RequestID
	st.Requests[oldRequest].Target = target
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "phase.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	restored := fixtureController(t, dir, &p, fixtureBuild, passVerify)
	st, err = restored.View(ctx, p.Owner)
	if err != nil {
		t.Fatal(err)
	}
	if *st.Work["first"].ContractIndex != 1 || st.Work["first"].State != "blocked" || st.Requests[oldRequest].Decision == nil || st.Requests[oldRequest].Target.ContractVersion != p.Packages[0].Contract.Version {
		t.Fatal("legacy approval overwritten or stale contract revived")
	}
	if st, err = restored.Reverify(ctx, "recover-current", "first"); err != nil {
		t.Fatal(err)
	}
	if gateAnswer(st, "first", "approve").Target.ContractVersion != c2.Version {
		t.Fatal("recovery silently skipped C2")
	}
}
