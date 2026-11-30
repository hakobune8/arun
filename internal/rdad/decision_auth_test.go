package rdad

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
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
