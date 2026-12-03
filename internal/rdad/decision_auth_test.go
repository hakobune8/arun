package rdad

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

func TestDecisionRequiresLiveParentGrantAndSession(t *testing.T) {
	c, p := gateFixture(t)
	ctx := context.Background()
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	a := gateAnswer(st, "first", "approve")
	blank := a
	blank.Reason = "  "
	if _, err := c.Decide(ctx, p.Owner, blank); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty reason: %v", err)
	}
	if _, err := c.DecideBefore(ctx, p.Owner, a, time.Now().Add(-time.Second)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expired session: %v", err)
	}
	if st, err = c.Snapshot(); err != nil || st.Work["first"].State != "awaiting_acceptance" {
		t.Fatalf("denied decision advanced work: %v", err)
	}
	now := time.Now()
	p.Delegates = []Delegation{{Actor: "viewer", WP: "first", Operations: []string{"view"}, Expires: now.Add(time.Hour)}}
	if !p.actorAllowed("viewer", "first", "view", now) {
		t.Fatal("expected active delegation")
	}
	p.Revoked = true
	if p.actorAllowed("viewer", "first", "view", now) {
		t.Fatal("revoked phase still grants view")
	}
	p.Revoked = false
	p.Expires = now.Add(-time.Second)
	if p.actorAllowed("viewer", "first", "view", now) {
		t.Fatal("expired phase still grants view")
	}
	if !p.actorAllowed(p.Owner, "first", "view", now) {
		t.Fatal("owner lost historical view")
	}
}

func TestProjectApprovalWithoutReason(t *testing.T) {
	c, p := gateFixture(t)
	c.ProjectID = "project"
	ctx := context.Background()
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	answer := gateAnswer(st, "first", "approve")
	answer.Reason = " \t "
	for _, action := range []string{"return", "reject"} {
		other := answer
		other.Action = action
		if _, err := c.Decide(ctx, p.Owner, other); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s without a reason: %v", action, err)
		}
	}
	long := answer
	long.Reason = strings.Repeat("x", 2049)
	if _, err := c.Decide(ctx, p.Owner, long); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversize reason: %v", err)
	}

	if _, err := c.Decide(ctx, "unassigned", answer); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unassigned actor: %v", err)
	}
	originalCheck := c.CheckEvidence
	c.CheckEvidence = nil
	if _, err := c.Decide(ctx, p.Owner, answer); !errors.Is(err, ErrConflict) {
		t.Fatalf("missing independent evidence: %v", err)
	}
	c.CheckEvidence = originalCheck
	if _, err = c.Decide(ctx, p.Owner, answer); err != nil {
		t.Fatalf("blank approval: %v", err)
	}
	answer.Reason = ""
	if _, err = c.Decide(ctx, p.Owner, answer); err != nil {
		t.Fatalf("replayed approval: %v", err)
	}
	answer.Reason = strings.Repeat("x", 2048)
	if _, err := c.Decide(ctx, p.Owner, answer); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed rationale on replay: %v", err)
	}
	st, err = c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	request := st.Requests[answer.RequestID]
	if request.State != "approved" || request.Decision == nil || request.Decision.Reason != "" || st.Work["first"].State != "accepted" || st.Work["first"].Reason != "" || gateCount(st, "gate_decided") != 1 {
		t.Fatal("expected one persisted approval with an empty reason")
	}
	for i := range st.Events {
		e := &st.Events[i]
		if e.Action == "gate_decided" && e.Reason != "" {
			t.Fatalf("audit recorded an unwritten rationale: %q", e.Reason)
		}
	}
}

func TestSignedGateFollowsCurrentLocalEvidence(t *testing.T) {
	c, plan := gateFixture(t)
	c.ProjectID = "recovery-drill"
	ctx := context.Background()
	initial, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	answer := gateAnswer(initial, "first", "approve")
	c.IndependentVerifierKey = strings.Repeat("a", 64)
	checks := 0
	available := false
	c.CheckEvidence = func(_ context.Context, _ verify.Contract, source verify.Request, digest string) error {
		checks++
		if source.Commit != answer.Target.CandidateSHA || digest != answer.Target.ManifestSHA256 {
			t.Fatal("checked evidence for another gate")
		}
		if !available {
			return os.ErrNotExist
		}
		return nil
	}
	read := func() *State {
		t.Helper()
		st, err := c.View(ctx, plan.Owner)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	held := read()
	w, r := held.Work["first"], held.Requests[answer.RequestID]
	if checks != 1 || w.State != "blocked" || w.BlockedKind != SignedEvidenceHold || w.Reason != signedEvidenceUnavailable ||
		w.StopID != "" || w.CanRequestRecovery || r.State != "pending" || len(r.AllowedDecisions) != 0 || held.GatePlan[0].Active {
		t.Fatalf("expected a non-actionable signed evidence hold: %+v %+v", w, r)
	}
	durable, err := c.Snapshot()
	if err != nil || durable.Work["first"].State != "awaiting_acceptance" || !reflect.DeepEqual(initial.Events, durable.Events) ||
		!reflect.DeepEqual(initial.Work["first"].Attempts, durable.Work["first"].Attempts) || initial.Ledger != durable.Ledger {
		t.Fatal("reading the hold changed the checkpoint")
	}
	for _, action := range []string{"approve", "return", "reject"} {
		attempt := answer
		attempt.Action = action
		if _, err := c.Decide(ctx, plan.Owner, attempt); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s while signed evidence unavailable: %v", action, err)
		}
	}
	if _, err := c.Decide(ctx, "former-delegate", answer); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unauthorized decision must still be forbidden: %v", err)
	}
	durable, err = c.Snapshot()
	if err != nil || gateCount(durable, "gate_decided") != 0 || durable.Requests[answer.RequestID].Decision != nil ||
		durable.Work["first"].State != "awaiting_acceptance" || initial.Ledger != durable.Ledger {
		t.Fatal("a denied decision changed the pending target or budget")
	}
	available = true
	recovered := read()
	if recovered.Work["first"].State != "awaiting_acceptance" || recovered.Work["first"].RequestID != answer.RequestID ||
		len(recovered.Requests[answer.RequestID].AllowedDecisions) != 3 || !recovered.GatePlan[0].Active {
		t.Fatal("restored evidence did not reopen the original gate")
	}
	if _, err := c.Decide(ctx, plan.Owner, answer); err != nil {
		t.Fatal(err)
	}
	available = false
	before := checks
	if _, err := c.Decide(ctx, plan.Owner, answer); err != nil {
		t.Fatal("idempotent replay of recorded decision", err)
	}
	history := read()
	if history.Work["first"].State != "accepted" || gateCount(history, "gate_decided") != 1 || checks != before {
		t.Fatal("reading or replaying completed history rechecked old evidence")
	}
}

func TestUnsignedGatePreservesReturnWithoutEvidence(t *testing.T) {
	c, plan := gateFixture(t)
	ctx := context.Background()
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	c.CheckEvidence = nil
	view, err := c.View(ctx, plan.Owner)
	if err != nil || view.Work["first"].State != "awaiting_acceptance" {
		t.Fatal("unsigned gate unavailable", err)
	}
	if _, err := c.Decide(ctx, plan.Owner, gateAnswer(st, "first", "return")); err != nil {
		t.Fatal("unsigned gate lost its existing return operation", err)
	}
}
