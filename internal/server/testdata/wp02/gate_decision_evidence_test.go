// Protected WP-02 behavioral check. Applied outside the candidate using go -overlay.
package rdad

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestWP02DecisionEvidence(t *testing.T) {
	ctx := context.Background()
	open := func(t *testing.T, dir string, plan *Plan, project string) *Controller {
		t.Helper()
		c := fixtureController(t, dir, plan, fixtureBuild, passVerify)
		c.ProjectID = project
		return c
	}
	newPlan := func() Plan {
		p := testPlan()
		p.Operations = append(p.Operations, "decide", "revise")
		for i := range p.Packages {
			gated := true
			p.Packages[i].HumanGate = &gated
			p.Packages[i].DependsOn = nil
		}
		p.Delegates = []Delegation{
			{Actor: "second-reader", WP: "second", Operations: []string{"view"}, Expires: p.Expires},
			{Actor: "first-reader", WP: "first", Operations: []string{"view"}, Expires: p.Expires},
			{Actor: "expired-reviewer", WP: "first", Operations: []string{"view", "decide"}, Expires: time.Now().Add(-time.Minute)},
		}
		return p
	}
	start := func(t *testing.T, c *Controller) *State {
		t.Helper()
		st, err := c.Start(ctx, "begin")
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	read := func(t *testing.T, c *Controller, who string) *State {
		t.Helper()
		st, err := c.View(ctx, who)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// Inspect the public wire fields so the unchanged base runs and must fail
	// semantically. Failure to compile the base would not establish a red control.
	decisions := func(t *testing.T, st *State) []map[string]any {
		t.Helper()
		var records []map[string]any
		wire, err := json.Marshal(st.Events)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(wire, &records); err != nil {
			t.Fatal(err)
		}
		var result []map[string]any
		for _, record := range records {
			if record["action"] == "gate_decided" {
				result = append(result, record)
			} else if _, present := record["candidateSHA"]; present {
				t.Fatalf("uncommitted event %v acquired candidate proof", record["action"])
			} else if _, present := record["manifestSHA256"]; present {
				t.Fatalf("uncommitted event %v acquired verification proof", record["action"])
			}
		}
		return result
	}
	for _, tc := range []struct{ action, state, outcome string }{
		{"approve", "accepted", "approved"},
		{"return", "changes_requested", "returned"},
		{"reject", "rejected", "rejected"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			plan := newPlan()
			dir := filepath.Join(rdadtest.PrivateTempDir(t), "project")
			c := open(t, dir, &plan, "self")
			before := start(t, c)
			answer := gateAnswer(before, "first", tc.action)
			if len(answer.Target.CandidateSHA) != 40 || len(answer.Target.ManifestSHA256) != 64 {
				t.Fatal("missing verified input target")
			}
			if len(decisions(t, before)) != 0 {
				t.Fatal("undecided input fixture")
			}
			if _, err := c.Decide(ctx, plan.Owner, answer); err != nil {
				t.Fatal(err)
			}
			check := func(t *testing.T, st *State) []map[string]any {
				t.Helper()
				records := decisions(t, st)
				if len(records) != 1 {
					t.Fatalf("expected one decision, got %d", len(records))
				}
				record := records[0]
				targetKey, err := answer.Target.key()
				if err != nil {
					t.Fatal(err)
				}
				if record["requestId"] != answer.RequestID || record["wp"] != "first" || record["actor"] != plan.Owner ||
					record["outcome"] != tc.outcome || record["decision"] != tc.action || record["targetSHA256"] != targetKey ||
					record["candidateSHA"] != answer.Target.CandidateSHA || record["manifestSHA256"] != answer.Target.ManifestSHA256 {
					t.Fatalf("committed %s event does not identify the decided candidate and its verification: candidate=%v manifest=%v", tc.action, record["candidateSHA"], record["manifestSHA256"])
				}
				if st.Work["first"].State != tc.state || st.Requests[answer.RequestID].Decision.Action != tc.action {
					t.Fatalf("decision event and persisted outcome disagree for %s", tc.action)
				}
				return records
			}
			original := check(t, read(t, c, plan.Owner))
			if _, err := c.Decide(ctx, plan.Owner, answer); err != nil {
				t.Fatal(err)
			}
			restarted := open(t, dir, &plan, "self")
			if _, err := restarted.Decide(ctx, plan.Owner, answer); err != nil {
				t.Fatal(err)
			}
			if found := check(t, read(t, restarted, plan.Owner)); !reflect.DeepEqual(found, original) {
				t.Fatal("the recorded decision changed after replay or restart")
			}
			first := read(t, restarted, "first-reader")
			second := read(t, restarted, "second-reader")
			if !reflect.DeepEqual(decisions(t, first), original) || len(decisions(t, second)) != 0 ||
				second.Requests[answer.RequestID] != nil || second.Work["first"] != nil {
				t.Fatal("the decision evidence did not follow the readers' WP scopes")
			}
		})
	}
	t.Run("stale-expired-and-foreign", func(t *testing.T) {
		plan := newPlan()
		dir := rdadtest.PrivateTempDir(t)
		a := open(t, filepath.Join(dir, "self"), &plan, "self")
		b := open(t, filepath.Join(dir, "other"), &plan, "other")
		original := gateAnswer(start(t, a), "first", "approve")
		start(t, b)
		if _, err := b.Decide(ctx, plan.Owner, original); !errors.Is(err, ErrConflict) {
			t.Fatalf("foreign answer: %v", err)
		}
		next, err := a.Revise(ctx, "next-candidate", "first")
		if err != nil {
			t.Fatal(err)
		}
		current := gateAnswer(next, "first", "approve")
		if original.RequestID == current.RequestID || original.Target.CandidateSHA == current.Target.CandidateSHA ||
			original.Target.ManifestSHA256 == current.Target.ManifestSHA256 {
			t.Fatal("the stale answer did not address a different candidate and receipt")
		}
		if _, err := a.Decide(ctx, plan.Owner, original); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale answer: %v", err)
		}
		if _, err := a.DecideBefore(ctx, plan.Owner, current, time.Now().Add(-time.Minute)); !errors.Is(err, ErrForbidden) {
			t.Fatalf("expired session: %v", err)
		}
		if _, err := a.Decide(ctx, "expired-reviewer", current); !errors.Is(err, ErrForbidden) {
			t.Fatalf("expired grant: %v", err)
		}
		for _, c := range []*Controller{a, b} {
			st := read(t, c, plan.Owner)
			if len(decisions(t, st)) != 0 || st.Work["first"].State != "awaiting_acceptance" ||
				st.Requests[st.Work["first"].RequestID].Decision != nil {
				t.Fatal("refused answer committed a decision")
			}
		}
	})
}
