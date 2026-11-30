// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
)

type projectDecision struct {
	WP        string    `json:"wp"`
	RequestID string    `json:"requestId"`
	Expires   time.Time `json:"expires"`
}

type projectPlanApproval struct {
	WP             string    `json:"wp"`
	RevisionDigest string    `json:"revisionDigest"`
	Expires        time.Time `json:"expires"`
}

type projectProgress struct {
	PlanRevision  *rdad.PlanRevision    `json:"planRevision,omitempty"`
	PlanApprovals []projectPlanApproval `json:"planApprovals,omitempty"`
	RevisedPlans  []string              `json:"revisedPlans,omitempty"`
	projectName
	Owner              string                `json:"owner"`
	Phase              string                `json:"phase"`
	Status             string                `json:"status"`
	CurrentWP          string                `json:"currentWP"`
	Reason             string                `json:"reason"`
	NextActor          string                `json:"nextActor"`
	Total              int                   `json:"total"`
	Completed          int                   `json:"completed"`
	Decisions          []projectDecision     `json:"decisions"`
	HasPendingRecovery bool                  `json:"hasPendingRecovery,omitempty"`
	PreparedPlans      []string              `json:"preparedPlans,omitempty"`
	ProposalReviews    []string              `json:"proposalReviews,omitempty"`
	CanStart           bool                  `json:"canStart"`
	StopID             string                `json:"stopId,omitempty"`
	CanRequestRecovery bool                  `json:"canRequestRecovery"`
	RecoveryRequest    *rdad.RecoveryRequest `json:"recoveryRequest,omitempty"`
}

type projectList struct {
	Projects   []projectProgress `json:"projects"`
	Candidates []projectName     `json:"candidates"`
}

func (s *Server) listProjects(ctx context.Context, user *authUser) projectList {
	list := projectList{Projects: []projectProgress{}, Candidates: []projectName{}}
	for i := range s.projects.Projects {
		p := &s.projects.Projects[i]
		binding, err := s.projects.registered(p)
		if errors.Is(err, os.ErrNotExist) && s.projects.canRegister(user.Login) {
			list.Candidates = append(list.Candidates, p.projectName)
		}
		// An unreadable grant or binding cannot establish current visibility.
		if err != nil {
			continue
		}
		phase := s.phaseServer(binding)
		cfg, setupErr := phase.readPhaseConfig()
		if setupErr != nil {
			// The state volume or worker can be offline while its protected
			// grant still identifies both the original binding and the viewer.
			// An unreadable or redirected grant never supplies a fallback ACL.
			var grant rdadConfig
			if err := decodeProjectFile(binding.Config, &grant); err != nil || grant.Plan.Owner == "" || bindingFor(p, &grant) != *binding {
				continue
			}
			cfg = grant
		}
		row := projectProgress{projectName: p.projectName, Owner: cfg.Plan.Owner, Phase: cfg.Plan.Phase, Decisions: []projectDecision{}, Status: "unavailable"}
		row.Total = countVisiblePackages(&cfg.Plan, user.Login)
		if row.Total == 0 {
			continue
		}
		if setupErr != nil {
			list.Projects = append(list.Projects, row)
			continue
		}
		c, err := phase.rdadController(cfg)
		if err == nil {
			var state *rdad.State
			state, err = c.View(ctx, user.Login)
			switch {
			case err == nil:
				row.summarize(state, &cfg.Plan, user)
			case errors.Is(err, rdad.ErrForbidden):
				continue
			case errors.Is(err, rdad.ErrNotStarted):
				row.Status = "not_started"
				row.NextActor = cfg.Plan.Owner
				row.CanStart = strings.EqualFold(user.Login, cfg.Plan.Owner) && !cfg.Plan.Revoked && time.Now().Before(cfg.Plan.Expires)
			}
		}
		list.Projects = append(list.Projects, row)
	}
	return list
}

func countVisiblePackages(plan *rdad.Plan, actor string) int {
	n := 0
	for i := range plan.Packages {
		if plan.CanViewWP(actor, plan.Packages[i].ID) {
			n++
		}
	}
	return n
}

// Pick the next actionable WP in plan order, with a decision this actor can
// make taking precedence over waits assigned to someone else.
func (row *projectProgress) summarize(st *rdad.State, p *rdad.Plan, user *authUser) {
	priority := 0
	var latestRecovery *rdad.RecoveryRequest
	var latestRevision *rdad.PlanRevision
	row.Status = "complete"
	row.Total = len(st.Work)
	for i := range p.Packages {
		wp := &p.Packages[i]
		w := st.Work[wp.ID]
		if w == nil {
			continue
		}
		if r := w.RecoveryRequest; r != nil {
			if latestRecovery == nil || r.RequestedAt.After(latestRecovery.RequestedAt) {
				latestRecovery = r
			}
			if r.Pending() || r.PreparationPending() {
				row.HasPendingRecovery = true
			}
		}
		rev := w.PlanRevision
		if rev != nil {
			if rev.ApprovedAt != nil {
				row.RevisedPlans = append(row.RevisedPlans, wp.ID)
				if latestRevision == nil || rev.ApprovedAt.After(*latestRevision.ApprovedAt) {
					latestRevision = rev
				}
			}
			if rev.Status == "approved" || rev.Status == "dispatched" {
				row.HasPendingRecovery = true
			}
		}
		status, actor, rank := "in_progress", "ARUN", 1
		reason := w.Reason
		switch w.State {
		case "accepted", "verified":
			if w.State == "accepted" || !rdad.HumanGateRequired(p, wp.ID) {
				row.Completed++
				continue
			}
		case "awaiting_acceptance":
			status, actor, rank = "decision_required", p.Owner, 3
			req := st.Requests[w.RequestID]
			now := time.Now()
			switch {
			case p.Revoked || !now.Before(p.Expires) || req != nil && (!now.Before(req.Expires) || req.State == "revoked"):
				status, rank, reason = "stopped", 2, "Decision permission expired or was revoked"
			case !slices.Contains(p.Operations, "decide"):
				status, rank, reason = "stopped", 2, "Decisions are disabled for this phase"
			case req == nil || !req.MatchesCurrentWork(wp, w):
				status, rank, reason = "stopped", 2, "Decision target is no longer current"
			case len(req.AllowedDecisions) > 0:
				expires := effectiveDecisionExpiry(req, p, user)
				if time.Now().Before(expires) {
					row.Decisions = append(row.Decisions, projectDecision{WP: wp.ID, RequestID: req.ID, Expires: expires})
					actor, rank = user.Login, 4
				}
			}
		case "blocked", "failed", "rejected", "changes_requested", "canceled", "awaiting_proposal", "indeterminate":
			status, actor, rank = "stopped", p.Owner, 2
		}
		if r := w.RecoveryRequest; status == "stopped" && r != nil && r.StopID == w.StopID {
			switch r.Status {
			case "accepted", "received":
				actor = r.Agent
				if actor == "" {
					actor = "ARUN"
				}
			case "rechecking":
				actor = "ARUN"
			case "proposal":
				if r.PreparationPending() && (r.Preparation == nil || r.Preparation.Status != "undelivered") {
					actor = r.Agent
				}
				if r.Preparation != nil && r.Preparation.Status == "draft" && !p.Revoked && time.Now().Before(p.Expires) {
					row.PreparedPlans = append(row.PreparedPlans, wp.ID)
					if strings.EqualFold(user.Login, p.Owner) {
						rank = 3
					}
				}
				if r.Review == nil && !p.Revoked && time.Now().Before(p.Expires) {
					status = "decision_required"
					if strings.EqualFold(user.Login, p.Owner) {
						rank = 3
						row.ProposalReviews = append(row.ProposalReviews, wp.ID)
					}
				}
			}
		}
		if rev != nil {
			switch rev.Status {
			case "ready":
				status, actor, rank = "decision_required", p.Owner, 3
				if rev.CanApprove && strings.EqualFold(user.Login, p.Owner) && !p.Revoked {
					exp := rev.Expires
					if !user.ExpiresAt.IsZero() && user.ExpiresAt.Before(exp) {
						exp = user.ExpiresAt
					}
					if time.Now().Before(exp) {
						row.PlanApprovals = append(row.PlanApprovals, projectPlanApproval{WP: wp.ID, RevisionDigest: rev.RevisionDigest, Expires: exp})
						rank = 4
					}
				}
			case "approved", "dispatched":
				status, actor, rank = "in_progress", "ARUN", 1
			case "blocked":
				status, actor, rank, reason = "stopped", p.Owner, 2, rev.Reason
			}
		}
		if rank > priority {
			row.PlanRevision = rev
			priority = rank
			row.CurrentWP, row.Status, row.NextActor, row.Reason = wp.ID, status, actor, reason
			row.StopID, row.CanRequestRecovery, row.RecoveryRequest = w.StopID, w.CanRequestRecovery, w.RecoveryRequest
		}
	}
	if row.CurrentWP == "" {
		row.RecoveryRequest = latestRecovery
		row.PlanRevision = latestRevision
	}
}

func effectiveDecisionExpiry(req *rdad.GateRequest, p *rdad.Plan, user *authUser) time.Time {
	deadline := req.Expires
	if p.Expires.Before(deadline) {
		deadline = p.Expires
	}
	if !strings.EqualFold(user.Login, p.Owner) {
		var last time.Time
		for _, d := range p.Delegates {
			if strings.EqualFold(d.Actor, user.Login) && d.WP == req.WP && !d.Revoked && slices.Contains(d.Operations, "decide") && d.Expires.After(last) {
				last = d.Expires
			}
		}
		if last.Before(deadline) {
			deadline = last
		}
	}
	if user.ExpiresAt.Before(deadline) {
		deadline = user.ExpiresAt
	}
	return deadline
}
