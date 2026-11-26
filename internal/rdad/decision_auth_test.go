package rdad

import (
	"context"
	"errors"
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
	if !actorAllowed(p, "viewer", "first", "view", now) {
		t.Fatal("expected active delegation")
	}
	p.Revoked = true
	if actorAllowed(p, "viewer", "first", "view", now) {
		t.Fatal("revoked phase still grants view")
	}
	p.Revoked = false
	p.Expires = now.Add(-time.Second)
	if actorAllowed(p, "viewer", "first", "view", now) {
		t.Fatal("expired phase still grants view")
	}
	if !actorAllowed(p, p.Owner, "first", "view", now) {
		t.Fatal("owner lost historical view")
	}
}
