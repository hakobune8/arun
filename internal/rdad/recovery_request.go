// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// RecoveryAgent exchanges one immutable job with the operator-registered
// worker. Exchange may publish or poll but must not block waiting for a result.
type RecoveryAgent interface {
	Identity() (name, publicKey string)
	Exchange(context.Context, RecoveryJob) (RecoveryObservation, error)
}

// RecoveryJob identifies the exact stop, evidence and destination authorized by the owner.
type RecoveryJob struct {
	ID             string    `json:"id"`
	ProjectID      string    `json:"projectId"`
	PlanSHA256     string    `json:"planSHA256"`
	Phase          string    `json:"phase"`
	WP             string    `json:"wp"`
	StopID         string    `json:"stopId"`
	Reason         string    `json:"reason"`
	Actor          string    `json:"actor"`
	Agent          string    `json:"agent,omitempty"`
	AgentKey       string    `json:"agentKey,omitempty"`
	ExecutionID    string    `json:"executionId,omitempty"`
	CandidateSHA   string    `json:"candidateSHA,omitempty"`
	ManifestSHA256 string    `json:"manifestSHA256,omitempty"`
	RequestedAt    time.Time `json:"requestedAt"`
	// Preparation-only fields are omitted from original jobs to preserve their digest.
	Purpose         string                  `json:"purpose,omitempty"`
	ParentRequestID string                  `json:"parentRequestId,omitempty"`
	ProposalDigest  string                  `json:"proposalDigest,omitempty"`
	ProposalDetail  string                  `json:"proposalDetail,omitempty"`
	Review          *RecoveryProposalReview `json:"review,omitempty"`
}

// Digest binds a receipt and outcome to the immutable delivery.
func (job *RecoveryJob) Digest() string {
	hash, _ := fingerprint(job)
	return hash
}

// RecoveryObservation is authenticated by the registered transport before it reaches the controller.
type RecoveryObservation struct {
	Draft         *RecoveryPlanDraft `json:"draft,omitempty"`
	RequestDigest string             `json:"requestDigest"`
	Agent         string             `json:"agent"`
	ReceivedAt    time.Time          `json:"receivedAt"`
	Outcome       string             `json:"outcome,omitempty"`
	Detail        string             `json:"detail,omitempty"`
}

// RecoveryRequest preserves the owner's request and the worker's observation across restarts.
type RecoveryRequest struct {
	RecoveryJob
	Preparation    *RecoveryPreparation    `json:"preparation,omitempty"`
	ProposalDigest string                  `json:"proposalDigest,omitempty"`
	ProposalDetail string                  `json:"proposalDetail,omitempty"`
	Review         *RecoveryProposalReview `json:"review,omitempty"`
	Status         string                  `json:"status"`
	ReceivedAt     *time.Time              `json:"receivedAt,omitempty"`
	Outcome        string                  `json:"outcome,omitempty"`
	Detail         string                  `json:"detail,omitempty"`
	Result         *RecoveryObservation    `json:"result,omitempty"`
	// Set in the same transaction that releases the targeted WP to the scheduler.
	Released         bool `json:"released,omitempty"`
	PreviousAttempts int  `json:"previousAttempts,omitempty"`
}

func recoveryStopID(st *State, w *Work, wp *Package, p *Plan, now time.Time) string {
	if st.ProjectID == "" || w == nil || wp == nil {
		return ""
	}
	switch w.State {
	case "blocked", "failed", "changes_requested", "canceled", "rejected", "awaiting_proposal", "indeterminate":
	case "awaiting_acceptance":
		r := st.Requests[w.RequestID]
		if r != nil && !p.Revoked && now.Before(p.Expires) && now.Before(r.Expires) && slices.Contains(p.Operations, "decide") && r.MatchesCurrentWork(wp, w) {
			return ""
		}
	default:
		return ""
	}
	// Unrelated activity and delivery/poll events must not supersede a stop.
	seq := 0
	for i := len(st.Events) - 1; i >= 0; i-- {
		e := &st.Events[i]
		if e.WP != w.ID {
			continue
		}
		switch e.Action {
		case "blocked", "failed", "gate_decided", "gate_closed", "canceled", "awaiting_proposal", "reserve_and_dispatch", "reverified", "verified":
			seq = e.Sequence
		}
		if seq != 0 {
			break
		}
	}
	execID, candidate, manifest := recoverySubject(w)
	hash, _ := fingerprint([]any{st.ProjectID, st.Phase, st.PlanSHA256, w.ID, w.State, w.BlockedKind, w.Reason, w.RequestID, w.ContractIndex, len(w.Attempts), seq, execID, candidate, manifest})
	return "stop-" + hash
}

func recoverySubject(w *Work) (id, candidate, manifest string) {
	if a := latest(w); a != nil {
		id, candidate = a.ID, a.CandidateSHA
		if result, _ := currentObservation(a); result != nil {
			manifest = result.ManifestSHA256
		}
	}
	return
}

func recoveryID(stopID string) string {
	id, _ := fingerprint([]string{"recovery", stopID})
	return "recovery-" + id
}

func (st *State) recoveryEvent(req *RecoveryRequest, actor, action, detail string) {
	st.event(actor, req.WP, "recovery_"+action, detail)
	e := &st.Events[len(st.Events)-1]
	e.RequestID = req.ID
	e.TargetSHA256 = req.Digest()
}

func (c *Controller) recoveryAgentIdentity() (name, key string) {
	if c.RecoveryAgent != nil {
		name, key = c.RecoveryAgent.Identity()
		if identifier.MatchString(name) && sha256Text.MatchString(key) {
			return name, key
		}
	}
	return "", ""
}

// RequestRecovery commits the request before any contact with a worker.
func (c *Controller) RequestRecovery(ctx context.Context, actor, wpID, stopID string, sessionExpiry time.Time) (*RecoveryRequest, error) {
	if c.ProjectID == "" || actor == "" || !time.Now().Before(sessionExpiry) {
		return nil, ErrForbidden
	}
	if !identifier.MatchString(wpID) || stopID == "" {
		return nil, ErrInvalid
	}
	ctx, cancel := context.WithDeadline(ctx, sessionExpiry)
	defer cancel()
	lock, err := c.gateWriter(ctx)
	if err != nil {
		if !time.Now().Before(sessionExpiry) {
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
	if !strings.EqualFold(p.Owner, actor) || p.Revoked || !now.Before(p.Expires) || !now.Before(sessionExpiry) {
		return nil, ErrForbidden
	}
	w := st.Work[wpID]
	if w == nil || recoveryStopID(st, w, c.spec(wpID), &p, now) != stopID {
		return nil, ErrConflict
	}
	if r := w.RecoveryRequest; r != nil && r.StopID == stopID {
		return r, nil
	}
	// Old stops can still be replayed above. The proposal inbox already wakes
	// normal work and must not acquire a new recovery hold.
	if w.State == "awaiting_proposal" {
		return nil, ErrConflict
	}
	agent, agentKey := c.recoveryAgentIdentity()
	if agent == "" {
		return nil, ErrConflict
	}
	req := &RecoveryRequest{RecoveryJob: RecoveryJob{ID: recoveryID(stopID), ProjectID: st.ProjectID, PlanSHA256: st.PlanSHA256, Phase: st.Phase, WP: wpID, StopID: stopID, Reason: w.Reason, Actor: actor, RequestedAt: now}, Status: "accepted"}
	if req.Reason == "" {
		req.Reason = w.State
	}
	req.ExecutionID, req.CandidateSHA, req.ManifestSHA256 = recoverySubject(w)
	req.Agent, req.AgentKey = agent, agentKey
	if previous := w.RecoveryRequest; previous != nil {
		st.stalePreparation(previous)
		if previous.Pending() {
			previous.Status, previous.Detail = "stale", "The original stop is no longer current"
			st.recoveryEvent(previous, "controller", "stale", previous.Detail)
		}
		w.RecoveryHistory = append(w.RecoveryHistory, *previous)
	}
	w.RecoveryRequest = req
	st.recoveryEvent(req, actor, "requested", req.Reason)
	if c.authority() != "" || !time.Now().Before(sessionExpiry) {
		return nil, ErrForbidden
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := c.save(st); err != nil {
		return nil, err
	}
	return req, nil
}

// Pending reports whether the controller still needs to poll or apply this request.
func (r *RecoveryRequest) Pending() bool {
	return r != nil && (r.Status == "accepted" || r.Status == "undelivered" || r.Status == "received" || r.Status == "rechecking")
}

func (c *Controller) waitingForRecovery(st *State, wp *Package, w *Work) bool {
	r := w.RecoveryRequest
	return r.Pending() && !r.Released && r.StopID == recoveryStopID(st, w, wp, &c.plan, time.Now())
}

func (c *Controller) setRecoveryStatus(st *State, r *RecoveryRequest, status, detail string) error {
	if r.Status == status && r.Detail == detail {
		return nil
	}
	r.Status, r.Detail = status, detail
	if status == "proposal" {
		r.recordProposal(detail)
	}
	st.recoveryEvent(r, "controller", status, detail)
	return c.save(st)
}

func validStoredRecovery(st *State, w *Work, r *RecoveryRequest) bool {
	if r.Purpose != "" || r.ParentRequestID != "" || r.ProjectID == "" || r.ProjectID != st.ProjectID || r.PlanSHA256 != st.PlanSHA256 || r.Phase != st.Phase || r.WP != w.ID ||
		!strings.HasPrefix(r.StopID, "stop-") || !sha256Text.MatchString(strings.TrimPrefix(r.StopID, "stop-")) || r.ID != recoveryID(r.StopID) || r.Actor == "" || r.RequestedAt.IsZero() ||
		(r.Agent != "" || r.AgentKey != "") && (!identifier.MatchString(r.Agent) || !sha256Text.MatchString(r.AgentKey)) ||
		(!r.Pending() && !slices.Contains([]string{"proposal", "resumed", "stale"}, r.Status)) ||
		r.PreviousAttempts < 0 || r.PreviousAttempts > len(w.Attempts) {
		return false
	}
	if r.Result == nil {
		return !r.Released && r.Outcome == "" && r.Status != "rechecking" && r.Status != "proposal" && r.Status != "resumed"
	}
	obs := r.Result
	return r.ReceivedAt != nil && !obs.ReceivedAt.IsZero() && r.ReceivedAt.Equal(obs.ReceivedAt) &&
		r.Agent != "" && obs.Draft == nil && obs.Agent == r.Agent && obs.RequestDigest == r.Digest() && r.Outcome == obs.Outcome &&
		(obs.Outcome == "recheck" || obs.Outcome == "proposal" && !r.Released) &&
		strings.TrimSpace(obs.Detail) != "" && len(obs.Detail) <= 4096
}

// DriveRecovery polls only active recovery requests. The regular phase driver
// separately executes eligible work under its existing grants and reservations.
func (c *Controller) DriveRecovery(ctx context.Context) error {
	if c.ProjectID == "" {
		return nil
	}
	snapshot, err := c.snapshot()
	if errors.Is(err, ErrNotStarted) {
		return nil
	}
	if err != nil {
		return err
	}
	var problems error
	for i := range c.plan.Packages {
		id := c.plan.Packages[i].ID
		r := snapshot.Work[id].RecoveryRequest
		if r.Pending() || r.PreparationPending() {
			problems = errors.Join(problems, c.driveRecoveryWP(ctx, id))
		}
	}
	return problems
}

func (c *Controller) driveRecoveryWP(ctx context.Context, wpID string) error {
	lock, err := c.gateWriter(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	st, err := c.snapshot()
	if err != nil {
		return err
	}
	w := st.Work[wpID]
	r := w.RecoveryRequest
	if r.PreparationPending() {
		return c.drivePreparation(ctx, st, w, r)
	}
	if !r.Pending() {
		return nil
	}
	p, err := c.currentGrant()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if p.Revoked || !now.Before(p.Expires) || !strings.EqualFold(r.Actor, p.Owner) {
		return c.setRecoveryStatus(st, r, "stale", "Recovery authority has ended")
	}
	if r.Released {
		return c.observeRecoveryProgress(st, w, r)
	}
	id, candidate, manifest := recoverySubject(w)
	if r.StopID != recoveryStopID(st, w, c.spec(w.ID), &p, now) || r.ExecutionID != id || r.CandidateSHA != candidate || r.ManifestSHA256 != manifest {
		return c.setRecoveryStatus(st, r, "stale", "The original stop is no longer current")
	}
	if c.RecoveryAgent == nil {
		return c.deliveryUnavailable(st, r, "No recovery agent is registered for this project")
	}
	name, key := c.RecoveryAgent.Identity()
	if name == "" && key == "" && r.Agent == "" {
		return c.deliveryUnavailable(st, r, "No recovery agent is registered for this project")
	}
	if !identifier.MatchString(name) || !sha256Text.MatchString(key) || (r.Agent != "" && (name != r.Agent || key != r.AgentKey)) {
		return c.deliveryUnavailable(st, r, "The registered recovery agent is unavailable")
	}
	if r.Agent == "" {
		r.Agent, r.AgentKey = name, key
		st.recoveryEvent(r, "controller", "assigned", name)
		if err := c.save(st); err != nil {
			return err
		}
	}
	if r.Result != nil {
		return c.applyRecoveryResult(ctx, st, w, r)
	}
	obs, exchangeErr := c.RecoveryAgent.Exchange(ctx, r.RecoveryJob)
	if exchangeErr != nil && obs == (RecoveryObservation{}) {
		return c.deliveryUnavailable(st, r, "The registered recovery agent is unavailable")
	}
	if obs == (RecoveryObservation{}) {
		if r.ReceivedAt != nil {
			return nil
		}
		if now.Sub(r.RequestedAt) >= 2*time.Minute {
			return c.setRecoveryStatus(st, r, "accepted", "The recovery agent has not confirmed receipt; check that it is running")
		}
		return c.setRecoveryStatus(st, r, "accepted", "")
	}
	if obs.Draft != nil || obs.Agent != r.Agent || obs.RequestDigest != r.Digest() || obs.ReceivedAt.IsZero() || (r.ReceivedAt != nil && !r.ReceivedAt.Equal(obs.ReceivedAt)) ||
		(obs.Outcome != "" && obs.Outcome != "proposal" && obs.Outcome != "recheck") || len(obs.Detail) > 4096 || (obs.Outcome != "" && strings.TrimSpace(obs.Detail) == "") {
		return c.deliveryUnavailable(st, r, "The recovery response does not match this request")
	}
	if why := c.authority(); why != "" {
		return c.setRecoveryStatus(st, r, "stale", "Recovery authority has ended")
	}
	resultProblem := ""
	if exchangeErr != nil {
		resultProblem = "The recovery response does not match this request"
		obs.Outcome, obs.Detail = "", ""
	}
	if r.ReceivedAt == nil {
		r.ReceivedAt = &obs.ReceivedAt
		st.recoveryEvent(r, r.Agent, "received", "")
		r.Status, r.Detail = "received", ""
	} else if r.Status == "received" && r.Detail == resultProblem && obs.Outcome == "" {
		return nil
	}
	r.Status, r.Detail = "received", resultProblem
	if obs.Outcome != "" {
		r.Outcome, r.Result = obs.Outcome, &obs
		r.Status, r.Detail = "rechecking", obs.Detail
		st.recoveryEvent(r, r.Agent, "result", obs.Detail)
	}
	return c.save(st)
}

func (c *Controller) deliveryUnavailable(st *State, r *RecoveryRequest, detail string) error {
	status := "undelivered"
	if r.ReceivedAt != nil {
		status = "received"
	}
	return c.setRecoveryStatus(st, r, status, detail)
}

// Reconcile only the handles already owned by this WP. Missing, non-terminal
// or unmetered observations retain their reservation and prohibit a new attempt.
func (c *Controller) reconcileRecoveryAttempts(ctx context.Context, st *State, w *Work) (bool, error) {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a.Terminated && a.Spent != nil {
			continue
		}
		if !c.observes(w) {
			return false, nil
		}
		obs, err := c.observeAttempt(ctx, w, a)
		if err != nil || obs.ExecutionID != a.ID || obs.Generation != a.Generation || !obs.Terminal {
			return false, nil
		}
		if c.requiresWorkerEnd(w) && (a != latest(w) || w.State == "canceled" || a.WorkerEnd != "") {
			obs.CandidateSHA = ""
		}
		if err := c.recordObservation(st, w.ID, obs); err != nil {
			return false, err
		}
		if err := c.save(st); err != nil {
			return false, err
		}
		if a.Spent == nil {
			return false, nil
		}
	}
	return true, nil
}

func (c *Controller) applyRecoveryResult(ctx context.Context, st *State, w *Work, r *RecoveryRequest) error {
	settled, err := c.reconcileRecoveryAttempts(ctx, st, w)
	if err != nil {
		return err
	}
	if !settled {
		return c.setRecoveryStatus(st, r, "rechecking", "Waiting for the original execution result")
	}
	if c.authority() != "" {
		return c.setRecoveryStatus(st, r, "stale", "Recovery authority has ended")
	}
	a := latest(w)
	if a != nil && a.ID == r.ExecutionID && w.State == "verifying" && a.CandidateSHA != "" {
		return c.setRecoveryStatus(st, r, "resumed", "The original execution returned its candidate for verification")
	}
	if r.Outcome == "proposal" {
		return c.setRecoveryStatus(st, r, "proposal", r.Result.Detail)
	}
	if a != nil && w.State == "blocked" && c.WakeEvidence != nil && c.authority("reverify", "verify") == "" {
		result, _ := currentObservation(a)
		if awaitingReceipt(result) {
			return c.setRecoveryStatus(st, r, "rechecking", "Waiting for independent verification evidence for the original candidate")
		}
	}
	op := w.NextOperation
	switch {
	case w.BlockedKind == "iteration":
		if why := c.authority("resume"); why != "" {
			return c.setRecoveryStatus(st, r, "proposal", why)
		}
		op = "retry"
	case w.State == "failed":
		op = "retry"
	case w.State == "changes_requested":
		op = "revise"
	case w.State == "awaiting_proposal":
	case w.State == "blocked" && slices.Contains([]string{"preflight", "budget", "browser_seat", "unresolved_worker", "publication"}, w.BlockedKind):
	default:
		return c.setRecoveryStatus(st, r, "proposal", "The approved plan needs a change before this work can continue: "+r.Result.Detail)
	}
	if why := c.recoveryReadiness(ctx, st, w, op); why != "" {
		return c.setRecoveryStatus(st, r, "proposal", why)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.authority() != "" {
		return c.setRecoveryStatus(st, r, "stale", "Recovery authority has ended")
	}
	if w.BlockedKind == "iteration" {
		w.IterationOffset = len(w.Attempts)
	}
	if op == "revise" {
		supersede(st, w)
	}
	r.Released, r.PreviousAttempts = true, len(w.Attempts)
	w.State, w.Reason, w.BlockedKind, w.NextOperation = "pending", "", "", op
	st.recoveryEvent(r, "controller", "release", "Existing execution conditions confirmed")
	return c.save(st)
}

func (c *Controller) recoveryReadiness(ctx context.Context, st *State, w *Work, op string) string {
	spec := c.spec(w.ID)
	if why := c.preflight(spec, w, len(w.Attempts), op); why != "" {
		return why
	}
	if hold := c.publicationHold(st, w.ID); hold != "" {
		return hold
	}
	if !c.dependenciesPassed(spec, st) {
		return "A required work package is incomplete"
	}
	if why := c.dependencyEvidence(ctx, spec, st); why != "" {
		return why
	}
	ri := nextRevision(w)
	if ri >= len(spec.Attempts) {
		return "No further revision is approved"
	}
	if why := c.browserConflict(st, spec, nil, "", ""); why != "" {
		return why
	}
	if spec.Attempts[ri].Units > c.available(st) {
		return "reservation budget unavailable"
	}
	if unresolvedOtherWorker(st, w.ID) {
		return "another worker has not confirmed termination"
	}
	if len(spec.Attempts[ri].ProposalPaths) > 0 {
		base := spec.BaseSHA
		if a := latest(w); a != nil {
			base = a.CandidateSHA
		}
		if _, err := c.proposed(st, spec, ri, base); err != nil {
			return "An approved-path Builder proposal is required"
		}
	}
	return ""
}

func (c *Controller) observeRecoveryProgress(st *State, w *Work, r *RecoveryRequest) error {
	if len(w.Attempts) > r.PreviousAttempts {
		a := &w.Attempts[r.PreviousAttempts]
		// A queued job or a visible non-terminal handle only proves dispatch.
		// The worker must return the candidate before claiming actual work.
		if a.Terminated && a.CandidateSHA != "" {
			return c.setRecoveryStatus(st, r, "resumed", r.Result.Detail)
		}
	}
	switch w.State {
	case "pending", "building", "reconciling":
		return nil
	default:
		return c.setRecoveryStatus(st, r, "proposal", "Execution is still stopped: "+w.Reason)
	}
}
