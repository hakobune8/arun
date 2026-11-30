// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

// RevisionEnvironment identifies the registered destination explicitly allowed
// by the operator for this project, package, source engine and signed draft.
type RevisionEnvironment struct {
	ID           string `json:"id"`
	Engine       string `json:"engine"`
	Worker       string `json:"worker"`
	BinarySHA256 string `json:"binarySHA256"`
}

// PlanRevision records one exact initial-WP environment change. The proposal
// view and execution observations are projected; only approvals are persisted.
type PlanRevision struct {
	// TargetEnvironment is the signed draft selector. Legacy prose leaves it empty.
	TargetEnvironment string          `json:"targetEnvironment,omitempty"`
	ProjectID         string          `json:"projectId"`
	Phase             string          `json:"phase"`
	WP                string          `json:"wp"`
	StopID            string          `json:"stopId"`
	RequestID         string          `json:"requestId"`
	ProposalDigest    string          `json:"proposalDigest"`
	PreparationID     string          `json:"preparationId"`
	DraftDigest       string          `json:"draftDigest"`
	RevisionDigest    string          `json:"revisionDigest,omitempty"`
	OldPlanSHA256     string          `json:"oldPlanSHA256"`
	NewPlanSHA256     string          `json:"newPlanSHA256,omitempty"`
	FromEngine        string          `json:"fromEngine"`
	ToEngine          string          `json:"toEngine,omitempty"`
	EnvironmentID     string          `json:"environmentId,omitempty"`
	Worker            string          `json:"worker,omitempty"`
	BinarySHA256      string          `json:"binarySHA256,omitempty"`
	Files             []string        `json:"files"`
	Contract          verify.Contract `json:"contract"`
	Reserve           int64           `json:"reserve"`
	Remaining         int64           `json:"remaining"`
	Budget            int64           `json:"budget"`
	Expires           time.Time       `json:"expires"`
	Status            string          `json:"status"`
	Reason            string          `json:"reason,omitempty"`
	CanApprove        bool            `json:"canApprove"`
	ApprovedBy        string          `json:"approvedBy,omitempty"`
	ApprovedAt        *time.Time      `json:"approvedAt,omitempty"`
	ExecutionID       string          `json:"executionId,omitempty"`
	CandidateSHA      string          `json:"candidateSHA,omitempty"`
	ManifestSHA256    string          `json:"manifestSHA256,omitempty"`
}

const (
	revisionEnvironmentMissing     = "No authorized registered Native environment matches this draft"
	revisionEnvironmentUnavailable = "The authorized Native worker is unavailable"
	revisionStopChanged            = "The original pre-execution stop is no longer current"
	revisionAuthorityEnded         = "The execution grant is unavailable or expired"
	revisionBudgetUnavailable      = "The reservation exceeds the remaining project budget"
	revisionWorkHeld               = "A dependency, worker, or publication still holds this work"
)

// DraftDigest identifies the authenticated preparation result, including the
// immutable job binding, the original receipt and every field of the draft.
func (p *RecoveryPreparation) DraftDigest() string {
	if p == nil || p.Status != "draft" || p.Result == nil || !p.Result.Draft.Valid() {
		return ""
	}
	digest, _ := fingerprint(p.Result)
	return digest
}

func (c *Controller) destination(r *PlanRevision) *RevisionEnvironment {
	if c.RevisionEnvironment == nil {
		return nil
	}
	env, err := c.RevisionEnvironment(r.ProjectID, r.WP, r.FromEngine, r.DraftDigest, r.TargetEnvironment)
	if err != nil || env == nil || !identifier.MatchString(env.ID) || env.Engine != "native" || !identifier.MatchString(env.Worker) || !sha256Text.MatchString(env.BinarySHA256) {
		return nil
	}
	return env
}

func (r *PlanRevision) matchesDestination(env *RevisionEnvironment) bool {
	return env != nil && env.ID == r.EnvironmentID && env.Engine == r.ToEngine && env.Worker == r.Worker && env.BinarySHA256 == r.BinarySHA256
}

// Preserve every non-engine capability, including verifier and permission pins.
// The registered environment contributes only its engine, worker and executable pins.
func (r *PlanRevision) packageSpec(base *Package) *Package {
	if r == nil {
		return base
	}
	wp := *base
	wp.Capabilities = make([]string, 0, len(base.Capabilities)+3)
	for _, capability := range base.Capabilities {
		if strings.HasPrefix(capability, "engine:") || strings.HasPrefix(capability, "worker:") || strings.HasPrefix(capability, "binary:") {
			continue
		}
		wp.Capabilities = append(wp.Capabilities, capability)
	}
	wp.Capabilities = append(wp.Capabilities, "engine:"+r.ToEngine, "worker:"+r.Worker, "binary:"+r.BinarySHA256)
	return &wp
}

func (r *PlanRevision) effectivePlan(base *Plan) Plan {
	plan := *base
	if r == nil {
		return plan
	}
	plan.Packages = slices.Clone(base.Packages)
	for i := range plan.Packages {
		if plan.Packages[i].ID == r.WP {
			plan.Packages[i] = *r.packageSpec(&base.Packages[i])
			break
		}
	}
	return plan
}

func revisionFiles(wp *Package) []string {
	paths := map[string]bool{}
	for i := range wp.Attempts {
		rev := &wp.Attempts[i]
		for _, p := range rev.ProposalPaths {
			paths[p] = true
		}
		for _, e := range rev.Edits {
			paths[e.Path] = true
		}
	}
	out := make([]string, 0, len(paths))
	for p := range paths {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (r *PlanRevision) targetDigest() string {
	digest, _ := fingerprint([]any{
		"activate-plan-revision-v1", r.ProjectID, r.Phase, r.WP, r.StopID, r.RequestID,
		r.ProposalDigest, r.PreparationID, r.DraftDigest, r.OldPlanSHA256, r.NewPlanSHA256,
		r.EnvironmentID, r.FromEngine, r.ToEngine, r.Worker, r.BinarySHA256,
		r.Reserve, r.Remaining, r.Budget, r.Expires,
	})
	return digest
}

func (c *Controller) revisionCandidate(ctx context.Context, st *State, w *Work, base *Plan, actor string, now time.Time) *PlanRevision {
	recovery := w.RecoveryRequest
	if recovery == nil || recovery.Preparation.DraftDigest() == "" || recovery.Review == nil || recovery.Review.Action != "approve" {
		return nil
	}
	p := recovery.Preparation
	wp := c.spec(w.ID)
	engine, _ := packageEngine(wp)
	r := &PlanRevision{
		Status: "blocked", ProjectID: st.ProjectID, Phase: st.Phase, WP: w.ID,
		StopID: recovery.StopID, RequestID: recovery.ID, ProposalDigest: recovery.ProposalDigest,
		PreparationID: p.ID, DraftDigest: p.DraftDigest(), TargetEnvironment: p.Result.Draft.TargetEnvironment, OldPlanSHA256: c.planSHA, FromEngine: engine,
		Files: revisionFiles(wp), Contract: currentContract(wp, w), Reserve: wp.Attempts[0].Units,
		Remaining: c.available(st), Budget: base.Budget, Expires: base.Expires,
	}
	switch {
	case !strings.EqualFold(recovery.Review.Actor, base.Owner) || base.Revoked || !now.Before(base.Expires) || c.authority("build", "verify") != "":
		r.Reason = revisionAuthorityEnded
	case st.ActivePlanSHA256 != "" || engine == "" || engine == "native" || recovery.Status != "proposal" ||
		w.State != "blocked" || w.BlockedKind != "preflight" || len(w.Attempts) != 0 || len(w.Publications) != 0 ||
		r.StopID != recoveryStopID(st, w, wp, base, now) || c.preflight(wp, w, 0, "") == "":
		r.Reason = revisionStopChanged
	case r.Reserve > r.Remaining:
		r.Reason = revisionBudgetUnavailable
	case !c.dependenciesPassed(wp, st) || c.dependencyEvidence(ctx, wp, st) != "" || c.publicationHold(st, w.ID) != "" ||
		unresolvedOtherWorker(st, w.ID) || c.browserConflict(st, wp, nil, "", "") != "":
		r.Reason = revisionWorkHeld
	default:
		env := c.destination(r)
		if env == nil || (p.Result.Draft.TargetEnvironment != "" && p.Result.Draft.TargetEnvironment != env.ID) {
			r.Reason = revisionEnvironmentMissing
			return r
		}
		r.EnvironmentID, r.ToEngine, r.Worker, r.BinarySHA256 = env.ID, env.Engine, env.Worker, env.BinarySHA256
		plan := r.effectivePlan(base)
		r.NewPlanSHA256, _ = planHash(&plan)
		if why := c.preflight(r.packageSpec(wp), w, 0, ""); why != "" {
			r.Reason = revisionEnvironmentUnavailable
			return r
		}
		r.RevisionDigest = r.targetDigest()
		r.Status, r.CanApprove = "ready", strings.EqualFold(actor, base.Owner)
	}
	return r
}

const revisedEvidenceUnavailable = "The revised candidate verification evidence is unavailable"

func (c *Controller) projectRevision(ctx context.Context, st *State, w *Work, p *Plan, actor string, now time.Time) *PlanRevision {
	if w.PlanRevision == nil {
		return c.revisionCandidate(ctx, st, w, p, actor, now)
	}
	r := *w.PlanRevision
	r.Status = "approved"
	if a := latest(w); a != nil {
		r.ExecutionID = a.ID
		if a.Dispatched || a.CandidateSHA != "" {
			r.Status = "dispatched"
		}
		result, req := currentObservation(a)
		if a.Terminated && a.CandidateSHA != "" && result != nil && result.Status == verify.Pass {
			contract := currentContract(c.spec(w.ID), w)
			if req.ExecutionID != a.ID || req.Commit != a.CandidateSHA || !completeReceipt(contract, req, result) ||
				c.CheckEvidence == nil || c.CheckEvidence(ctx, contract, req, result.ManifestSHA256) != nil {
				r.Status, r.Reason = "blocked", revisedEvidenceUnavailable
				return &r
			}
			r.Status, r.CandidateSHA, r.ManifestSHA256 = "resumed", a.CandidateSHA, result.ManifestSHA256
			return &r
		}
	}
	if p.Revoked || !now.Before(p.Expires) {
		r.Status, r.Reason = "blocked", revisionAuthorityEnded
	} else if !r.matchesDestination(c.destination(&r)) {
		r.Status, r.Reason = "blocked", revisionEnvironmentMissing
	} else if w.State == "blocked" || w.State == "failed" || w.State == "canceled" {
		r.Status, r.Reason = "blocked", w.Reason
	}
	return &r
}

// ApprovePlanRevision atomically activates the exact displayed plan and records
// the intent to resume. Startup and the regular driver dispatch the work.
func (c *Controller) ApprovePlanRevision(ctx context.Context, actor, wp, stopID, requestID, proposalDigest, revisionDigest string, sessionExpiry time.Time) (*PlanRevision, error) {
	if c.ProjectID == "" || actor == "" || !time.Now().Before(sessionExpiry) {
		return nil, ErrForbidden
	}
	if !identifier.MatchString(wp) || !identifier.MatchString(requestID) || stopID == "" || !sha256Text.MatchString(proposalDigest) || !sha256Text.MatchString(revisionDigest) {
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
	if p.Revoked || !now.Before(p.Expires) || !now.Before(sessionExpiry) || !strings.EqualFold(p.Owner, actor) {
		return nil, ErrForbidden
	}
	w := st.Work[wp]
	if w == nil {
		return nil, ErrConflict
	}
	r := c.projectRevision(ctx, st, w, &p, actor, now)
	if r == nil || r.StopID != stopID || r.RequestID != requestID || r.ProposalDigest != proposalDigest || r.RevisionDigest != revisionDigest {
		return nil, ErrConflict
	}
	if w.PlanRevision != nil {
		return r, nil
	}
	if r.Status != "ready" || !r.CanApprove {
		return nil, ErrConflict
	}
	if !r.matchesDestination(c.destination(r)) {
		return nil, ErrConflict
	}
	if c.authority("build", "verify") != "" || !time.Now().Before(sessionExpiry) {
		return nil, ErrForbidden
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.Status, r.CanApprove, r.ApprovedBy, r.ApprovedAt = "approved", false, actor, &now
	st.ActivePlanSHA256, w.PlanRevision = r.NewPlanSHA256, r
	w.State, w.Reason, w.BlockedKind = "pending", "", ""
	st.event(actor, wp, "plan_revision_approved", r.NewPlanSHA256)
	e := &st.Events[len(st.Events)-1]
	e.RequestID, e.TargetSHA256, e.Decision = r.RequestID, r.RevisionDigest, "approve"
	if err := c.save(st); err != nil {
		return nil, err
	}
	return r, nil
}

func activeRevision(st *State) *PlanRevision {
	for _, w := range st.Work {
		if w.PlanRevision != nil {
			return w.PlanRevision
		}
	}
	return nil
}

// EffectivePlan returns the active authorized execution plan from the original
// operator grant and the single committed activation.
func (c *Controller) EffectivePlan() (Plan, error) {
	p, err := c.currentGrant()
	if err != nil {
		return Plan{}, err
	}
	st, err := c.snapshot()
	if errors.Is(err, ErrNotStarted) {
		return p, nil
	}
	if err != nil {
		return Plan{}, err
	}
	return c.planForVersion(st, &p, st.ActivePlanSHA256)
}

func (c *Controller) planForVersion(st *State, p *Plan, version string) (Plan, error) {
	if p.Revoked || !time.Now().Before(p.Expires) {
		return Plan{}, ErrForbidden
	}
	if version == "" || version == c.planSHA {
		return *p, nil
	}
	r := activeRevision(st)
	if r == nil || version != r.NewPlanSHA256 || !r.matchesDestination(c.destination(r)) {
		return Plan{}, ErrForbidden
	}
	return r.effectivePlan(p), nil
}

// EffectivePlanForDispatch selects the plan belonging to the saved live lease.
func (c *Controller) EffectivePlanForDispatch(job Dispatch) (Plan, error) { //nolint:gocritic // Transport dispatch is a value snapshot.
	st, err := c.snapshot()
	if err != nil {
		return Plan{}, err
	}
	w, a, err := c.validateLease(st, job.WP, job.Request.ExecutionID, job.Generation)
	if err != nil || a != latest(w) || a.Terminated || (w.State != "building" && w.State != "reconciling") || job.PlanSHA256 != c.attemptPlanSHA(a) {
		return Plan{}, ErrConflict
	}
	p, err := c.currentGrant()
	if err != nil {
		return Plan{}, err
	}
	// This lease must keep its own grant and inputs. A withdrawn
	// environment for another WP cannot replace this worker or its rights.
	if w.PlanRevision == nil && job.PlanSHA256 == st.ActivePlanSHA256 && st.ActivePlanSHA256 != "" {
		if p.Revoked || !time.Now().Before(p.Expires) {
			return Plan{}, ErrForbidden
		}
		return activeRevision(st).effectivePlan(&p), nil
	}
	return c.planForVersion(st, &p, job.PlanSHA256)
}

func (c *Controller) attemptPlanSHA(a *Attempt) string {
	if a.PlanSHA256 != "" {
		return a.PlanSHA256
	}
	return c.planSHA
}

// Verify the accepted plan against its original signed draft and approval
// event on every restore, independently of the currently installed worker.
func (c *Controller) validActiveRevision(st *State) bool {
	n := 0
	for _, w := range st.Work {
		r := w.PlanRevision
		if r == nil {
			continue
		}
		n++
		if st.ProjectID == "" || r.ApprovedAt == nil || !strings.EqualFold(r.ApprovedBy, c.plan.Owner) || !r.ApprovedAt.Before(r.Expires) || r.CanApprove || r.Status != "approved" ||
			r.ProjectID != st.ProjectID || r.WP != w.ID || r.Phase != st.Phase || r.OldPlanSHA256 != c.planSHA || r.NewPlanSHA256 != st.ActivePlanSHA256 || r.RevisionDigest != r.targetDigest() {
			return false
		}
		original := w.RecoveryRequest
		if original == nil || original.ID != r.RequestID {
			original = nil
			for i := range w.RecoveryHistory {
				if w.RecoveryHistory[i].ID == r.RequestID {
					original = &w.RecoveryHistory[i]
					break
				}
			}
		}
		if original == nil || original.Preparation == nil || !sha256Text.MatchString(r.DraftDigest) ||
			original.Review == nil || original.Review.Action != "approve" || original.StopID != r.StopID ||
			original.ProposalDigest != r.ProposalDigest || original.Preparation.DraftDigest() != r.DraftDigest ||
			original.Preparation.ID != r.PreparationID {
			return false
		}
		signedTarget := original.Preparation.Result.Draft.TargetEnvironment
		if signedTarget != r.TargetEnvironment || signedTarget != "" && signedTarget != r.EnvironmentID {
			return false
		}
		wp := c.spec(w.ID)
		engine, err := packageEngine(wp)
		if err != nil || engine != r.FromEngine || r.ToEngine != "native" ||
			!identifier.MatchString(r.EnvironmentID) || !identifier.MatchString(r.Worker) || !sha256Text.MatchString(r.BinarySHA256) ||
			r.Budget != c.plan.Budget || !r.Expires.Equal(c.plan.Expires) || r.Reserve != wp.Attempts[0].Units ||
			r.Remaining < r.Reserve || r.Remaining > r.Budget || !slices.Equal(r.Files, revisionFiles(wp)) {
			return false
		}
		wanted, _ := verify.ContractDigest(wp.Contract)
		have, err := verify.ContractDigest(r.Contract)
		if err != nil || wanted != have {
			return false
		}
		revised := r.effectivePlan(&c.plan)
		if !revised.MatchesDigest(r.NewPlanSHA256) {
			return false
		}
		found := false
		for i := range st.Events {
			e := &st.Events[i]
			if e.Action == "plan_revision_approved" && e.WP == w.ID && strings.EqualFold(e.Actor, r.ApprovedBy) &&
				e.RequestID == r.RequestID && e.TargetSHA256 == r.RevisionDigest && e.Reason == r.NewPlanSHA256 {
				if found {
					return false
				}
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return n == 0 && st.ActivePlanSHA256 == "" || n == 1 && st.ActivePlanSHA256 != ""
}

func (c *Controller) revisionIntentReady(wp *Package, w *Work) bool {
	a := latest(w)
	return w.PlanRevision != nil && a != nil && !a.Dispatched && !a.Terminated && c.preflight(wp, w, a.Number-1, a.Operation) == ""
}
