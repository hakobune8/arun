// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// RecoveryPlanDraft is a description for the owner to review, not an executable grant.
type RecoveryPlanDraft struct {
	TargetEnvironment string `json:"targetEnvironment,omitempty"`
	Before            string `json:"before"`
	After             string `json:"after"`
	Rationale         string `json:"rationale"`
	NextAction        string `json:"nextAction"`
}

// Valid checks the bounded text fields shared by the worker transport and the controller.
func (d *RecoveryPlanDraft) Valid() bool {
	return d != nil && (d.TargetEnvironment == "" || identifier.MatchString(d.TargetEnvironment)) && preparationText(d.Before) && preparationText(d.After) && preparationText(d.Rationale) && preparationText(d.NextAction)
}

func preparationText(value string) bool {
	return utf8.ValidString(value) && len(value) <= 4096 && strings.TrimSpace(value) != ""
}

// RecoveryPreparation records a draft-only job and its authenticated response.
type RecoveryPreparation struct {
	RecoveryJob
	Status     string               `json:"status"`
	Detail     string               `json:"detail,omitempty"`
	ReceivedAt *time.Time           `json:"receivedAt,omitempty"`
	Result     *RecoveryObservation `json:"result,omitempty"`
}

// PreparationPending includes approved legacy reviews that have not yet been picked up.
func (r *RecoveryRequest) PreparationPending() bool {
	if r == nil || r.Status != "proposal" || r.Review == nil || r.Review.Action != "approve" {
		return false
	}
	p := r.Preparation
	return p == nil || p.Status == "accepted" || p.Status == "undelivered" || p.Status == "received"
}

func (r *RecoveryRequest) preparationJob() RecoveryJob {
	id, _ := fingerprint([]any{"prepare_plan", r.Digest(), r.ProposalDigest, r.Review})
	job := r.RecoveryJob
	job.ID, job.Purpose, job.ParentRequestID = "prepare-"+id, "prepare_plan", r.ID
	job.ProposalDigest, job.ProposalDetail, job.Review = r.ProposalDigest, r.ProposalDetail, r.Review
	// Keep the same logical worker. A separate job binds the operator's
	// current key at its own first assignment; the original signature stays pinned.
	job.AgentKey = ""
	job.Actor, job.RequestedAt = r.Review.Actor, r.Review.At
	return job
}

func (st *State) preparationEvent(p *RecoveryPreparation, actor, action, detail string) {
	st.event(actor, p.WP, "recovery_preparation_"+action, detail)
	e := &st.Events[len(st.Events)-1]
	e.RequestID, e.TargetSHA256 = p.ID, p.Digest()
}

func (c *Controller) preparationKey(agent string) string {
	if c.RecoveryAgent != nil {
		name, key := c.RecoveryAgent.Identity()
		if name == agent && sha256Text.MatchString(key) {
			return key
		}
	}
	return ""
}

const (
	preparationUnavailable = "The authorized plan preparation agent is unavailable"
	preparationMismatch    = "The plan preparation response does not match this job"
	preparationObsolete    = "The original stop or its authorization is no longer current"
)

func (c *Controller) createPreparation(st *State, r *RecoveryRequest) {
	p := &RecoveryPreparation{RecoveryJob: r.preparationJob(), Status: "accepted"}
	p.AgentKey = c.preparationKey(r.Agent)
	if p.AgentKey == "" {
		p.Status, p.Detail = "undelivered", preparationUnavailable
	}
	r.Preparation = p
	st.preparationEvent(p, r.Review.Actor, "requested", r.ProposalDigest)
}

func (st *State) stalePreparation(r *RecoveryRequest) {
	if !r.PreparationPending() {
		return
	}
	if r.Preparation == nil {
		r.Preparation = &RecoveryPreparation{RecoveryJob: r.preparationJob()}
	}
	p := r.Preparation
	p.Status, p.Detail = "stale", preparationObsolete
	st.preparationEvent(p, "controller", "stale", p.Detail)
}

func (r *RecoveryRequest) validPreparation() bool {
	p := r.Preparation
	if p == nil {
		return true
	}
	if r.Review == nil || r.Review.Action != "approve" || (r.Status != "proposal" && r.Status != "stale") {
		return false
	}
	expected := r.preparationJob()
	expected.AgentKey = p.AgentKey
	if p.Digest() != expected.Digest() || (p.AgentKey != "" && !sha256Text.MatchString(p.AgentKey)) || p.ReceivedAt != nil && (p.AgentKey == "" || p.ReceivedAt.Before(p.RequestedAt)) {
		return false
	}
	switch p.Status {
	case "accepted":
		return p.AgentKey != "" && p.ReceivedAt == nil && p.Result == nil
	case "undelivered":
		return p.ReceivedAt == nil && p.Result == nil
	case "received":
		return p.AgentKey != "" && p.ReceivedAt != nil && !p.ReceivedAt.Before(p.RequestedAt) && p.Result == nil
	case "stale":
		return p.Result == nil
	case "draft", "blocked":
		return p.AgentKey != "" && p.ReceivedAt != nil && p.Result != nil && p.Result.Agent == p.Agent && p.Result.RequestDigest == p.Digest() &&
			!p.ReceivedAt.Before(p.RequestedAt) && p.ReceivedAt.Equal(p.Result.ReceivedAt) && p.Result.Outcome == p.Status && p.Detail == p.Result.Detail && validPreparationResult(p.Result)
	default:
		return false
	}
}

func validPreparationResult(obs *RecoveryObservation) bool {
	return !obs.ReceivedAt.IsZero() && preparationText(obs.Detail) && (obs.Outcome == "draft" && obs.Draft.Valid() || obs.Outcome == "blocked" && obs.Draft == nil)
}

func (c *Controller) preparationTarget(st *State, w *Work, r *RecoveryRequest, grant *Plan, now time.Time) bool {
	id, candidate, manifest := recoverySubject(w)
	return !grant.Revoked && now.Before(grant.Expires) && strings.EqualFold(r.Review.Actor, grant.Owner) &&
		r.StopID == recoveryStopID(st, w, c.spec(w.ID), grant, now) && id == r.ExecutionID && candidate == r.CandidateSHA && manifest == r.ManifestSHA256
}

func (c *Controller) preparationCurrent(st *State, w *Work, r *RecoveryRequest) (bool, error) {
	grant, err := c.currentGrant()
	if errors.Is(err, ErrConflict) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return c.preparationTarget(st, w, r, &grant, time.Now().UTC()), nil
}

// Bind already-saved owner approvals when their rows are first read or polled.
func (c *Controller) restorePreparation(st *State, r *RecoveryRequest, current bool) {
	if current {
		c.createPreparation(st, r)
		return
	}
	r.Preparation = &RecoveryPreparation{RecoveryJob: r.preparationJob(), Status: "stale", Detail: preparationObsolete}
	st.preparationEvent(r.Preparation, "controller", "stale", preparationObsolete)
}

func (c *Controller) preparationStatus(st *State, p *RecoveryPreparation, status, detail string) error {
	if status == p.Status && detail == p.Detail {
		return nil
	}
	p.Status, p.Detail = status, detail
	action := status
	if status == "received" {
		action = "delivery_problem"
	} // the authenticated receipt event is recorded once by the agent.
	st.preparationEvent(p, "controller", action, detail)
	return c.save(st)
}

func (c *Controller) preparationUnavailable(st *State, p *RecoveryPreparation, why string) error {
	status := "undelivered"
	if p.ReceivedAt != nil {
		status = "received"
	}
	return c.preparationStatus(st, p, status, why)
}

// The caller holds the phase writer. Publish only after the full immutable job
// and destination key are durable; a restart will republish the identical bytes.
func (c *Controller) drivePreparation(ctx context.Context, st *State, w *Work, r *RecoveryRequest) error {
	current, err := c.preparationCurrent(st, w, r)
	if err != nil {
		return err
	}
	if r.Preparation == nil {
		c.restorePreparation(st, r, current)
		if err := c.save(st); err != nil {
			return err
		}
	}
	p := r.Preparation
	if !current {
		return c.preparationStatus(st, p, "stale", preparationObsolete)
	}
	key := c.preparationKey(p.Agent)
	if key == "" || (p.AgentKey != "" && p.AgentKey != key) {
		return c.preparationUnavailable(st, p, preparationUnavailable)
	}
	if p.AgentKey == "" {
		p.AgentKey = key
		st.preparationEvent(p, "controller", "assigned", p.Agent)
		if err := c.save(st); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	obs, exchangeErr := c.RecoveryAgent.Exchange(ctx, p.RecoveryJob)
	current, err = c.preparationCurrent(st, w, r)
	if err != nil {
		return err
	}
	if !current {
		return c.preparationStatus(st, p, "stale", preparationObsolete)
	}
	if c.preparationKey(p.Agent) != p.AgentKey {
		return c.preparationUnavailable(st, p, preparationUnavailable)
	}
	if obs == (RecoveryObservation{}) {
		if exchangeErr != nil {
			return c.preparationUnavailable(st, p, preparationUnavailable)
		}
		if p.ReceivedAt != nil {
			return nil
		}
		detail := ""
		if time.Since(p.RequestedAt) >= 2*time.Minute {
			detail = "The plan preparation agent has not confirmed receipt; check that it is running"
		}
		return c.preparationStatus(st, p, "accepted", detail)
	}
	if obs.Agent != p.Agent || obs.RequestDigest != p.Digest() || obs.ReceivedAt.Before(p.RequestedAt) ||
		p.ReceivedAt != nil && !p.ReceivedAt.Equal(obs.ReceivedAt) {
		return c.preparationUnavailable(st, p, preparationMismatch)
	}
	received := p.ReceivedAt == nil
	if received {
		p.ReceivedAt = &obs.ReceivedAt
		st.preparationEvent(p, p.Agent, "received", "")
	}
	if exchangeErr != nil || (obs.Outcome != "" && !validPreparationResult(&obs)) || (obs.Outcome == "" && (obs.Draft != nil || obs.Detail != "")) {
		return c.preparationUnavailable(st, p, preparationMismatch)
	}
	if obs.Outcome == "" {
		if !received && p.Status == "received" && p.Detail == "" {
			return nil
		}
		p.Status, p.Detail = "received", ""
	} else {
		p.Status, p.Detail, p.Result = obs.Outcome, obs.Detail, &obs
		st.preparationEvent(p, p.Agent, p.Status, p.Detail)
	}
	return c.save(st)
}
