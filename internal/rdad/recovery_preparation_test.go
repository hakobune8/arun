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

type preparationTestAgent struct {
	mu              sync.Mutex
	name, key       string
	seen            map[string]string
	receipt         time.Time
	outcome, detail string
	draft           *RecoveryPlanDraft
	overrideDigest  string
	afterExchange   func()
}

func (a *preparationTestAgent) Identity() (name, publicKey string) { return a.name, a.key }
func (a *preparationTestAgent) Exchange(_ context.Context, j RecoveryJob) (RecoveryObservation, error) { //nolint:gocritic // Transport receives the immutable job by value.
	a.mu.Lock()
	defer a.mu.Unlock()
	hash := j.Digest()
	if j.Purpose != "prepare_plan" || j.ParentRequestID == "" || j.ProposalDigest == "" || j.ProposalDetail == "" || j.Review == nil || j.Review.Action != "approve" || j.AgentKey != a.key {
		return RecoveryObservation{}, ErrInvalid
	}
	if previous, ok := a.seen[j.ID]; ok && previous != hash {
		return RecoveryObservation{}, ErrConflict
	}
	a.seen[j.ID] = hash
	if a.afterExchange != nil {
		a.afterExchange()
	}
	if a.receipt.IsZero() {
		return RecoveryObservation{}, nil
	}
	if a.overrideDigest != "" {
		hash = a.overrideDigest
	}
	return RecoveryObservation{Agent: a.name, RequestDigest: hash, ReceivedAt: a.receipt, Outcome: a.outcome, Detail: a.detail, Draft: a.draft}, nil
}

func preparationFixture(t *testing.T) (*ownerRecoveryFixture, *RecoveryRequest, *preparationTestAgent) {
	t.Helper()
	f, r := stoppedProposal(t, "proposal")
	a := &preparationTestAgent{name: r.Agent, key: r.AgentKey, seen: map[string]string{}}
	f.c.RecoveryAgent = a
	return f, r, a
}
func prepareReview(t *testing.T, f *ownerRecoveryFixture, r *RecoveryRequest) *RecoveryPreparation {
	t.Helper()
	got, err := reviewProposal(f, r, "owner", "approve", "")
	if err != nil || got.Preparation == nil {
		t.Fatal("missing approved drafting job", err)
	}
	return got.Preparation
}
func prepStatus(t *testing.T, f *ownerRecoveryFixture, want string) *RecoveryPreparation {
	t.Helper()
	p := f.status(t, "proposal").Preparation
	if p == nil || p.Status != want {
		t.Fatalf("want %s, got %+v", want, p)
	}
	return p
}

func TestRecoveryPreparationDeliveryRestartAndSignedDraft(t *testing.T) {
	f, r, a := preparationFixture(t)
	before, err := f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	// The same operator-authorized worker has rotated keys since it
	// signed the original proposal. This is a new, independently pinned job.
	a.key = strings.Repeat("e", 64)
	p := prepareReview(t, f, r)
	if p.ID == r.ID || p.Digest() == r.Digest() || p.ParentRequestID != r.ID || p.ProposalDigest != r.ProposalDigest || p.ProposalDetail != r.Detail || p.AgentKey != a.key || len(a.seen) != 0 {
		t.Fatal("drafting job did not bind the owner review and current destination", p)
	}
	f.reopen(t)
	f.c.RecoveryAgent = a
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f.c.DriveRecovery(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if len(a.seen) != 1 || a.seen[p.ID] != p.Digest() || prepStatus(t, f, "accepted").Result != nil {
		t.Fatal("queued job mistaken for acknowledgement")
	}
	a.receipt = time.Now().UTC()
	f.drive(t)
	prepStatus(t, f, "received")
	// A response for the earlier signed recommendation cannot satisfy this job.
	a.overrideDigest = r.Digest()
	a.outcome, a.detail = "draft", "Worker options for the revised plan"
	a.draft = &RecoveryPlanDraft{Before: "Original engine unavailable", After: "Use the registered local worker", Rationale: "No change in scope or maximum spend", NextAction: "Owner reviews the proposed worker and term"}
	f.drive(t)
	if got := prepStatus(t, f, "received"); got.Result != nil || got.Detail != preparationMismatch {
		t.Fatal("accepted original job's response")
	}
	a.overrideDigest = ""
	f.reopen(t)
	f.c.RecoveryAgent = a
	f.drive(t)
	f.drive(t)
	got := prepStatus(t, f, "draft")
	if got.Result == nil || got.Result.Draft == nil || *got.Result.Draft != *a.draft || f.status(t, "proposal").PreparationPending() || f.status(t, "proposal").AgentKey == got.AgentKey {
		t.Fatal("missing bound draft or replaced original identity", got)
	}
	duplicate, err := reviewProposal(f, r, "owner", "approve", "")
	if err != nil || duplicate.Preparation.ID != p.ID || duplicate.Preparation.Status != "draft" {
		t.Fatal("approval replay", err)
	}
	after, err := f.c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	w := after.Work[r.WP]
	if len(a.seen) != 1 || after.PlanSHA256 != before.PlanSHA256 || after.Ledger != before.Ledger || w.RecoveryRequest.Released || w.State != "blocked" || len(w.Attempts) != 0 || f.builds != 0 {
		t.Fatal("draft changed execution", w)
	}
	for _, action := range []string{"recovery_preparation_requested", "recovery_preparation_received", "recovery_preparation_draft"} {
		count := 0
		for _, e := range after.Events {
			if e.Action == action && e.RequestID == p.ID && e.TargetSHA256 == p.Digest() {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("want one %s for preparation digest, got %d", action, count)
		}
	}
}

func TestRecoveryPreparationNeverReassignsPinnedWork(t *testing.T) {
	f, r, a := preparationFixture(t)
	a.name = "different"
	p := prepareReview(t, f, r)
	if p.Status != "undelivered" || p.AgentKey != "" || p.Agent != r.Agent {
		t.Fatal("different worker named", p)
	}
	f.drive(t)
	prepStatus(t, f, "undelivered")
	if len(a.seen) != 0 {
		t.Fatal("wrong worker got job")
	}
	a.name, a.key = r.Agent, strings.Repeat("e", 64)
	f.drive(t)
	assigned := prepStatus(t, f, "accepted")
	if assigned.ID != p.ID || assigned.AgentKey != a.key || len(a.seen) != 1 {
		t.Fatal("same worker not bound on first delivery")
	}
	a.key = strings.Repeat("f", 64)
	a.receipt = time.Now().UTC()
	f.drive(t)
	if prepStatus(t, f, "undelivered").ReceivedAt != nil {
		t.Fatal("substitute key acknowledged an existing job")
	}
	a.key = assigned.AgentKey
	a.outcome, a.detail = "blocked", "Owner must provide the missing environment specification"
	f.drive(t)
	stopped := prepStatus(t, f, "blocked")
	if stopped.Result == nil || stopped.Result.Draft != nil || stopped.Detail != a.detail || stopped.ID != p.ID || len(a.seen) != 1 {
		t.Fatal("missing signed blocked outcome")
	}
}

func TestRecoveryPreparationStaleAuthorityOrStopPreventsConsumption(t *testing.T) {
	for _, which := range []string{"stop", "grant", "key", "other-project"} {
		t.Run(which, func(t *testing.T) {
			f, r, a := preparationFixture(t)
			prepareReview(t, f, r)
			a.receipt = time.Now().UTC()
			a.outcome, a.detail = "blocked", "No approved environment"
			switch which {
			case "stop":
				raw, err := f.c.Snapshot()
				if err != nil {
					t.Fatal(err)
				}
				block(raw, raw.Work[r.WP], "New stop replaced approved stop")
				if err := f.c.save(raw); err != nil {
					t.Fatal(err)
				}
			case "grant":
				a.afterExchange = func() { f.p.Revoked = true }
			case "key":
				a.afterExchange = func() { a.key = strings.Repeat("f", 64) }
			case "other-project":
				f.c.ProjectID = "another"
				if err := f.c.DriveRecovery(context.Background()); !errors.Is(err, ErrConflict) {
					t.Fatal("other project", err)
				}
				if len(a.seen) != 0 {
					t.Fatal("cross-project delivery")
				}
				return
			}
			f.drive(t)
			status := "stale"
			if which == "key" {
				status = "undelivered"
			}
			got := prepStatus(t, f, status)
			if got.ReceivedAt != nil || got.Result != nil || which == "stop" && len(a.seen) != 0 {
				t.Fatal("obsolete outcome accepted", got)
			}
		})
	}
}

func TestRecoveryPreparationBackfillsOnlyLiveOwnerApproval(t *testing.T) {
	for _, mode := range []string{"read", "driver", "stale", "decline"} {
		t.Run(mode, func(t *testing.T) {
			f, r, a := preparationFixture(t)
			action := "approve"
			if mode == "decline" {
				action = "decline"
			}
			if _, err := reviewProposal(f, r, "owner", action, "existing decision"); err != nil {
				t.Fatal(err)
			}
			raw, err := f.c.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			raw.Work[r.WP].RecoveryRequest.Preparation = nil
			// Existing released stores have the owner review, but no preparation job or associated audit.
			events := raw.Events[:0]
			for _, e := range raw.Events {
				if !strings.HasPrefix(e.Action, "recovery_preparation_") {
					events = append(events, e)
				}
			}
			raw.Events = events
			if mode == "stale" {
				block(raw, raw.Work[r.WP], "new stop")
			}
			if err := f.c.save(raw); err != nil {
				t.Fatal(err)
			}
			f.reopen(t)
			f.c.RecoveryAgent = a
			if mode == "read" {
				if got := prepStatus(t, f, "accepted"); got.Review == nil || len(a.seen) != 0 {
					t.Fatal("reading legacy approval must not contact worker")
				}
			}
			f.drive(t)
			f.drive(t)
			got := f.status(t, "proposal").Preparation
			switch mode {
			case "decline":
				if got != nil || len(a.seen) != 0 {
					t.Fatal("decline scheduled a job")
				}
			case "stale":
				if got == nil || got.Status != "stale" || len(a.seen) != 0 {
					t.Fatal("old stop created active job")
				}
			default:
				if got == nil || len(a.seen) != 1 || got.ProposalDigest != r.ProposalDigest || a.seen[got.ID] != got.Digest() {
					t.Fatal("legacy decision not durably linked", got)
				}
			}
		})
	}
}

func TestRecoveryPlanDraftRequiresBoundedDescription(t *testing.T) {
	draft := RecoveryPlanDraft{Before: "before", After: "after", Rationale: "why", NextAction: "owner checks plan"}
	if !draft.Valid() || (*RecoveryPlanDraft)(nil).Valid() {
		t.Fatal("invalid baseline")
	}
	for _, v := range []string{"", "   ", string([]byte{0xff}), strings.Repeat("a", 4097)} {
		altered := draft
		altered.Rationale = v
		if altered.Valid() {
			t.Fatal("invalid field accepted")
		}
	}
}
