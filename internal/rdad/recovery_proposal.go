// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"errors"
	"strings"
	"time"
)

// RecoveryProposalReview records the owner's decision about a recommendation.
// It does not grant execution rights or change the approved phase plan.
type RecoveryProposalReview struct {
	Action         string    `json:"action"`
	Actor          string    `json:"actor"`
	At             time.Time `json:"at"`
	Reason         string    `json:"reason,omitempty"`
	ProposalDigest string    `json:"proposalDigest"`
}

func proposalReviewInput(action, reason string) bool {
	return (action == "approve" || action == "decline" && reason != "") && len(reason) <= 2048
}

func (r *RecoveryRequest) proposalHash(detail string) string {
	// A "recheck" can become a proposal when local readiness checks fail.
	// Both the authenticated observation and the text displayed to the owner
	// must be bound, including the controller's effective explanation.
	hash, _ := fingerprint([]any{"recovery-proposal-v1", r.Digest(), r.Result, detail})
	return hash
}

func (r *RecoveryRequest) recordProposal(detail string) {
	r.ProposalDetail = detail
	r.ProposalDigest = r.proposalHash(detail)
}

// Before proposal reviews existed, the controller saved the displayed proposal
// in Detail, then kept it in the proposal event if a new verification superseded it.
func (r *RecoveryRequest) restoreProposal(st *State) bool {
	detail := r.ProposalDetail
	if r.Status == "proposal" {
		if detail != "" && detail != r.Detail {
			return false
		}
		detail = r.Detail
	} else if r.Status == "stale" && detail == "" && r.Result != nil {
		for i := len(st.Events) - 1; i >= 0; i-- {
			e := &st.Events[i]
			if e.RequestID == r.ID && e.Action == "recovery_proposal" && e.TargetSHA256 == r.Digest() {
				detail = e.Reason
				break
			}
		}
	}
	if detail == "" {
		return r.Preparation == nil && r.Status != "proposal" && r.ProposalDigest == "" && r.Review == nil
	}
	if (r.Status != "proposal" && r.Status != "stale") || r.Result == nil || (r.Outcome == "proposal" && detail != r.Result.Detail) {
		return false
	}
	digest := r.proposalHash(detail)
	if r.ProposalDigest == "" && r.Review == nil {
		r.ProposalDigest, r.ProposalDetail = digest, detail
	}
	if r.ProposalDigest != digest || r.ProposalDetail != detail {
		return false
	}
	review := r.Review
	if !r.validPreparation() {
		return false
	}
	return review == nil || review.ProposalDigest == digest && strings.EqualFold(review.Actor, r.Actor) && !review.At.Before(r.RequestedAt) && review.Reason == strings.TrimSpace(review.Reason) && proposalReviewInput(review.Action, review.Reason)
}

// DecideRecoveryProposal records a review of the exact recommendation on the current stop.
func (c *Controller) DecideRecoveryProposal(ctx context.Context, actor, wp, stopID, requestID, proposalDigest, action, reason string, sessionExpiry time.Time) (*RecoveryRequest, error) {
	if c.ProjectID == "" || actor == "" || !time.Now().Before(sessionExpiry) {
		return nil, ErrForbidden
	}
	reason = strings.TrimSpace(reason)
	if !identifier.MatchString(wp) || stopID == "" || !identifier.MatchString(requestID) || !sha256Text.MatchString(proposalDigest) || !proposalReviewInput(action, reason) {
		return nil, ErrInvalid
	}
	ctx, cancel := context.WithDeadline(ctx, sessionExpiry)
	defer cancel()
	lock, err := c.gateWriter(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, ErrForbidden
		}
		return nil, err
	}
	defer lock.Close()
	st, err := c.snapshot()
	if err != nil {
		return nil, err
	}
	p, err := c.currentGrant()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if !strings.EqualFold(actor, p.Owner) || p.Revoked || !now.Before(p.Expires) || !now.Before(sessionExpiry) {
		return nil, ErrForbidden
	}
	w := st.Work[wp]
	if w == nil || w.RecoveryRequest == nil || recoveryStopID(st, w, c.spec(wp), &p, now) != stopID {
		return nil, ErrConflict
	}
	r := w.RecoveryRequest
	if r.Status != "proposal" || now.Before(r.RequestedAt) || r.ID != requestID || r.StopID != stopID || r.ProposalDigest != proposalDigest || !strings.EqualFold(r.Actor, p.Owner) {
		return nil, ErrConflict
	}
	if r.Review != nil {
		if r.Review.Action == action && r.Review.Reason == reason && strings.EqualFold(r.Review.Actor, actor) {
			if r.PreparationPending() && r.Preparation == nil {
				c.createPreparation(st, r)
				if err := c.save(st); err != nil {
					return nil, err
				}
			}
			return r, nil
		}
		return nil, ErrConflict
	}
	if c.authority() != "" || !time.Now().Before(sessionExpiry) {
		return nil, ErrForbidden
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.Review = &RecoveryProposalReview{Action: action, Actor: actor, At: now, Reason: reason, ProposalDigest: proposalDigest}
	st.recoveryEvent(r, actor, "proposal_reviewed", reason)
	event := &st.Events[len(st.Events)-1]
	event.TargetSHA256, event.Decision, event.Outcome = proposalDigest, action, "recorded"
	if action == "approve" {
		c.createPreparation(st, r)
	}
	if err := c.save(st); err != nil {
		return nil, err
	}
	return r, nil
}
