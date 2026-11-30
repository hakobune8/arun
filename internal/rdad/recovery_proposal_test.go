// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func stoppedProposal(t *testing.T, outcome string) (*ownerRecoveryFixture, *RecoveryRequest) {
	t.Helper()
	f := newOwnerRecoveryFixture(t)
	f.request(t)
	f.a.received = time.Now().UTC()
	f.a.outcome, f.a.detail = outcome, "Review a revised plan for the original work"
	f.drive(t)
	f.drive(t)
	r := f.status(t, "proposal")
	if r.ProposalDigest == "" || r.ProposalDetail != r.Detail || r.Result == nil {
		t.Fatal("missing review target", r)
	}
	return f, r
}

func reviewProposal(f *ownerRecoveryFixture, r *RecoveryRequest, actor, action, reason string) (*RecoveryRequest, error) {
	return f.c.DecideRecoveryProposal(context.Background(), actor, r.WP, r.StopID, r.ID, r.ProposalDigest, action, reason, f.p.Expires)
}

func TestRecoveryProposalAcceptanceAndDeclineAreDurableAndDoNotRunWork(t *testing.T) {
	for _, v := range []struct{ action, reason string }{{"approve", ""}, {"decline", " keep the current plan "}} {
		t.Run(v.action, func(t *testing.T) {
			f, r := stoppedProposal(t, "proposal")
			before, err := f.c.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			applied, err := reviewProposal(f, r, "Owner", v.action, v.reason)
			if err != nil {
				t.Fatal(err)
			}
			if applied.Status != "proposal" || applied.Pending() || applied.Review == nil || applied.Review.At.IsZero() || applied.Review.Actor != "Owner" ||
				applied.Review.Action != v.action || applied.Review.Reason != strings.TrimSpace(v.reason) || applied.Review.ProposalDigest != r.ProposalDigest {
				t.Fatalf("review %+v", applied.Review)
			}
			f.reopen(t)
			replay, err := reviewProposal(f, r, "owner", v.action, strings.TrimSpace(v.reason))
			if err != nil || *replay.Review != *applied.Review {
				t.Fatal("restart replay replaced review", err)
			}
			if _, err = reviewProposal(f, r, "owner", v.action, "changed reason"); !errors.Is(err, ErrConflict) {
				t.Fatal("replay changed the reason", err)
			}
			f.drive(t)
			if err := f.c.DriveGranted(context.Background()); err != nil {
				t.Fatal(err)
			}
			after, err := f.c.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			w := after.Work[r.WP]
			jobs := 1
			if v.action == "approve" {
				jobs++
			}
			if after.Ledger != before.Ledger || after.PlanSHA256 != before.PlanSHA256 || w.State != "blocked" || len(w.Attempts) != 0 || w.RecoveryRequest.Released || f.builds != 0 ||
				len(f.a.jobs) != jobs || gateCount(after, "recovery_proposal_reviewed") != 1 {
				t.Fatal("review changed phase work or accounting", w)
			}
			e := after.Events[len(before.Events)]
			if e.Action != "recovery_proposal_reviewed" || e.RequestID != r.ID || e.TargetSHA256 != r.ProposalDigest || e.Decision != v.action || e.Actor != "Owner" || e.Reason != strings.TrimSpace(v.reason) {
				t.Fatal("missing exact proposal audit", e)
			}
		})
	}
}

func TestRecoveryProposalChecksOwnerSessionCurrentStopAndContent(t *testing.T) {
	f, r := stoppedProposal(t, "recheck")
	if r.Result.Detail == r.Detail {
		t.Fatal("fixture needs signed and effective explanations")
	}
	changed := *r.Result
	changed.Detail = "The agent gave a new reason"
	modified := *r
	modified.Result = &changed
	if modified.proposalHash(r.Detail) == r.ProposalDigest || r.proposalHash(r.Detail+" more") == r.ProposalDigest {
		t.Fatal("proposal hash omitted displayed text or signed response")
	}
	for _, v := range []struct {
		actor, wp, stop, id, digest, action, reason string
		expires                                     time.Time
		want                                        error
	}{
		{"reader", r.WP, r.StopID, r.ID, r.ProposalDigest, "approve", "", f.p.Expires, ErrForbidden},
		{"owner", r.WP, r.StopID, r.ID, r.ProposalDigest, "approve", "", time.Now().Add(-time.Second), ErrForbidden},
		{"owner", "other", r.StopID, r.ID, r.ProposalDigest, "approve", "", f.p.Expires, ErrConflict},
		{"owner", r.WP, "old-stop", r.ID, r.ProposalDigest, "approve", "", f.p.Expires, ErrConflict},
		{"owner", r.WP, r.StopID, "other", r.ProposalDigest, "approve", "", f.p.Expires, ErrConflict},
		{"owner", r.WP, r.StopID, r.ID, strings.Repeat("0", 64), "approve", "", f.p.Expires, ErrConflict},
		{"owner", r.WP, r.StopID, r.ID, r.ProposalDigest, "decline", "  ", f.p.Expires, ErrInvalid},
		{"owner", r.WP, r.StopID, r.ID, r.ProposalDigest, "approve", strings.Repeat("a", 2049), f.p.Expires, ErrInvalid},
		{"owner", r.WP, r.StopID, r.ID, r.ProposalDigest, "resume", "", f.p.Expires, ErrInvalid},
	} {
		if _, err := f.c.DecideRecoveryProposal(context.Background(), v.actor, v.wp, v.stop, v.id, v.digest, v.action, v.reason, v.expires); !errors.Is(err, v.want) {
			t.Fatalf("%s/%s: %v want %v", v.actor, v.action, err, v.want)
		}
	}
	f.c.ProjectID = "other"
	if _, err := reviewProposal(f, r, "owner", "approve", ""); !errors.Is(err, ErrConflict) {
		t.Fatal("other project", err)
	}
	f.c.ProjectID = "sample"
	reads := 0
	f.c.CurrentPlan = func() (Plan, error) { p := f.p; reads++; p.Revoked = reads > 1; return p, nil }
	if _, err := reviewProposal(f, r, "owner", "approve", ""); !errors.Is(err, ErrForbidden) {
		t.Fatal("revocation during review", err)
	}
	f.c.CurrentPlan = func() (Plan, error) { return f.p, nil }
	raw, err := f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	block(raw, raw.Work[r.WP], "A new stop replaced this request")
	if err := f.c.save(raw); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewProposal(f, r, "owner", "approve", ""); !errors.Is(err, ErrConflict) {
		t.Fatal("new stop", err)
	}
	if f.work(t, "owner").RecoveryRequest.Review != nil {
		t.Fatal("invalid target changed the recommendation")
	}
}

func TestRecoveryProposalConcurrentDifferentAnswersOnce(t *testing.T) {
	f, r := stoppedProposal(t, "proposal")
	var wg sync.WaitGroup
	const callers = 6
	type attempt struct {
		action string
		err    error
	}
	done := make(chan attempt, callers)
	for i := range callers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			action := "approve"
			if i%2 != 0 {
				action = "decline"
			}
			_, err := reviewProposal(f, r, "owner", action, "same reason")
			done <- attempt{action, err}
		}(i)
	}
	wg.Wait()
	close(done)
	got := f.status(t, "proposal").Review
	if got == nil {
		t.Fatal("neither review committed")
	}
	for result := range done {
		if result.action == got.Action && result.err != nil || result.action != got.Action && !errors.Is(result.err, ErrConflict) {
			t.Fatalf("winner %s result %+v", got.Action, result)
		}
	}
	raw, err := f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if gateCount(raw, "recovery_proposal_reviewed") != 1 {
		t.Fatal("conflicting answers both committed")
	}
}

func TestRecoveryProposalRestoresOldCurrentAndHistoricalDisplay(t *testing.T) {
	f, r := stoppedProposal(t, "recheck")
	raw, err := f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	old := raw.Work[r.WP].RecoveryRequest
	old.ProposalDigest, old.ProposalDetail = "", ""
	if err := f.c.save(raw); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if view := f.status(t, "proposal"); view.ProposalDigest != r.ProposalDigest || view.ProposalDetail != r.Detail {
		t.Fatal("legacy display changed", view)
	}
	raw, err = f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	w := raw.Work[r.WP]
	older := *w.RecoveryRequest
	older.Status, older.Detail = "stale", "The original stop is no longer current"
	older.ProposalDetail, older.ProposalDigest = "", ""
	w.RecoveryRequest = nil
	w.RecoveryHistory = append(w.RecoveryHistory, older)
	if err := f.c.save(raw); err != nil {
		t.Fatal(err)
	}
	historical := f.work(t, "reader").RecoveryHistory[0]
	if historical.ProposalDetail != r.Detail || historical.ProposalDigest != r.ProposalDigest {
		t.Fatal("old signed recheck's effective proposal not restored", historical)
	}
	if _, err := reviewProposal(f, r, "owner", "approve", ""); !errors.Is(err, ErrConflict) {
		t.Fatal("archived proposal accepted", err)
	}
}

func TestRecoveryProposalRejectsChangedStoredReviewTarget(t *testing.T) {
	f, r := stoppedProposal(t, "proposal")
	if _, err := reviewProposal(f, r, "owner", "approve", ""); err != nil {
		t.Fatal(err)
	}
	raw, err := f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	reviewed := raw.Work[r.WP].RecoveryRequest
	reviewed.Detail += " (edited)"
	if err := f.c.save(raw); err != nil {
		t.Fatal(err)
	}
	if _, err := f.c.Snapshot(); !errors.Is(err, ErrConflict) {
		t.Fatal("edited proposal still accepted", err)
	}
}
