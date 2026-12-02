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

type projectRevisionLink struct {
	WP             string `json:"wp"`
	RevisionDigest string `json:"revisionDigest"`
	Status         string `json:"status"`
	RequestID      string `json:"requestId,omitempty"`
}

type projectWork struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

type projectProgress struct {
	Notification  *notificationStatus   `json:"notification,omitempty"`
	PlanRevision  *rdad.PlanRevision    `json:"planRevision,omitempty"`
	PlanApprovals []projectPlanApproval `json:"planApprovals,omitempty"`
	RevisedPlans  []string              `json:"revisedPlans,omitempty"`
	RevisionLinks []projectRevisionLink `json:"revisionLinks,omitempty"`
	projectName
	Owner                 string                `json:"owner"`
	Phase                 string                `json:"phase"`
	Status                string                `json:"status"`
	CurrentWP             string                `json:"currentWP"`
	Reason                string                `json:"reason"`
	NextActor             string                `json:"nextActor"`
	Total                 int                   `json:"total"`
	Completed             int                   `json:"completed"`
	Work                  []projectWork         `json:"work,omitempty"`
	Decisions             []projectDecision     `json:"decisions"`
	HasPendingRecovery    bool                  `json:"hasPendingRecovery,omitempty"`
	HasPendingProposal    bool                  `json:"hasPendingProposal,omitempty"`
	PreparingProposal     bool                  `json:"preparingProposal,omitempty"`
	PreparedPlans         []string              `json:"preparedPlans,omitempty"`
	ProposalReviews       []string              `json:"proposalReviews,omitempty"`
	RemoteHistoryOnly     bool                  `json:"remoteHistoryOnly,omitempty"`
	CanStart              bool                  `json:"canStart"`
	StopID                string                `json:"stopId,omitempty"`
	CanRequestRecovery    bool                  `json:"canRequestRecovery"`
	RecoverySetupRequired bool                  `json:"recoverySetupRequired,omitempty"`
	RecoveryRequest       *rdad.RecoveryRequest `json:"recoveryRequest,omitempty"`
}

type projectList struct {
	Projects   []projectProgress `json:"projects"`
	Candidates []projectName     `json:"candidates"`
}

func (s *Server) listProjects(ctx context.Context, user *authUser) projectList {
	list := projectList{Projects: []projectProgress{}, Candidates: []projectName{}}
	for i := range s.projects.Projects {
		p := &s.projects.Projects[i]
		if p.PlanningOnly && !s.initialPhaseVisible(p.ID) {
			continue
		}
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
		notice, validIdentity := s.legacyProjectNotification(p.ID, user)
		if !validIdentity {
			continue
		}
		row := projectProgress{projectName: p.projectName, Owner: cfg.Plan.Owner, Phase: cfg.Plan.Phase, Decisions: []projectDecision{}, Status: "unavailable", Notification: notice}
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
				for i := range cfg.Plan.Packages {
					wp := &cfg.Plan.Packages[i]
					if cfg.Plan.CanViewWP(user.Login, wp.ID) {
						row.Work = append(row.Work, projectWork{ID: wp.ID, Status: "not_started"})
					}
				}
				_, mapped, mapErr := s.legacyMapping(p.ID)
				row.RemoteHistoryOnly = mapped
				row.CanStart = mapErr == nil && !mapped && strings.EqualFold(user.Login, cfg.Plan.Owner) && !cfg.Plan.Revoked && time.Now().Before(cfg.Plan.Expires)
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
		if w.State == "awaiting_proposal" {
			row.HasPendingProposal = true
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
		if rev != nil && rev.ApprovedAt != nil && (latestRevision == nil || rev.ApprovedAt.After(*latestRevision.ApprovedAt)) {
			latestRevision = rev
		}
		status, actor, rank := "in_progress", "ARUN", 1
		reason := w.Reason
		var pending *rdad.GateRequest
		switch w.State {
		case "accepted", "verified":
			if w.State == "accepted" || !rdad.HumanGateRequired(p, wp.ID) {
				row.Completed++
				row.Work = append(row.Work, projectWork{ID: wp.ID, Status: "complete"})
				continue
			}
		case "awaiting_acceptance":
			status, actor, rank = "decision_required", p.Owner, 3
			req := st.Requests[w.RequestID]
			now := time.Now()
			if why := gateStopReason(p, wp, w, req, now); why != "" {
				status, rank, reason = "stopped", 2, why
			} else {
				pending = req
				if len(req.AllowedDecisions) > 0 {
					expires := effectiveDecisionExpiry(req, p, user)
					if now.Before(expires) {
						row.Decisions = append(row.Decisions, projectDecision{WP: wp.ID, RequestID: req.ID, Expires: expires})
						actor, rank = user.Login, 4
					}
				}
			}
		case "cancel_requested":
			status, actor, rank = "stopping", "ARUN", 2
			row.HasPendingRecovery = true
		case "awaiting_proposal":
			if w.StopID != "" {
				status, actor, rank = "stopped", p.Owner, 2
			}
		case "blocked", "failed", "rejected", "changes_requested", "canceled", "indeterminate":
			status, actor, rank = "stopped", p.Owner, 2
		}
		if r := w.RecoveryRequest; status == "stopped" && w.BlockedKind != rdad.SignedEvidenceHold && r != nil && r.StopID == w.StopID {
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
		if rev != nil && w.State != "cancel_requested" && w.BlockedKind != rdad.SignedEvidenceHold {
			link := currentRevisionLink(st.ActivePlanSHA256, w, pending)
			if link != nil {
				row.RevisionLinks = append(row.RevisionLinks, *link)
			}
			switch rev.Status {
			case "ready":
				row.HasPendingRecovery = true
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
				if link != nil {
					row.RevisedPlans = append(row.RevisedPlans, wp.ID)
					row.HasPendingRecovery = true
					status, actor, rank = "in_progress", "ARUN", 1
				}
			case "blocked":
				if rev.ApprovedAt == nil || link != nil {
					status, actor, rank, reason = "stopped", p.Owner, 2, rev.Reason
				}
			}
		}
		workStatus := status
		preparingProposal := w.State == "awaiting_proposal" && w.StopID == "" && status == "in_progress"
		if w.State == "pending" && status == "in_progress" {
			workStatus = "pending"
		} else if preparingProposal {
			workStatus = "awaiting_proposal"
		}
		row.Work = append(row.Work, projectWork{ID: wp.ID, Status: workStatus})
		if rank > priority {
			row.PlanRevision = rev
			priority = rank
			row.CurrentWP, row.Status, row.NextActor, row.Reason = wp.ID, status, actor, reason
			row.PreparingProposal, row.RecoverySetupRequired = preparingProposal, w.RecoverySetupRequired
			row.StopID, row.CanRequestRecovery, row.RecoveryRequest = w.StopID, w.CanRequestRecovery, w.RecoveryRequest
		}
	}
	if row.CurrentWP == "" {
		row.RecoveryRequest = latestRecovery
		row.PlanRevision = latestRevision
	}
}

// The persisted approval remains history after its candidate is resolved.
// Only the active plan of the visible work can contribute a current list link.
func currentRevisionLink(active string, work *rdad.Work, pending *rdad.GateRequest) *projectRevisionLink {
	r := work.PlanRevision
	if r == nil || r.ApprovedAt == nil || r.RevisionDigest == "" || active == "" || r.NewPlanSHA256 != active || r.WP != work.ID {
		return nil
	}
	switch work.State {
	case "accepted", "changes_requested", "rejected", "canceled":
		return nil
	}
	link := &projectRevisionLink{WP: work.ID, RevisionDigest: r.RevisionDigest, Status: r.Status}
	switch r.Status {
	case "approved", "dispatched", "blocked":
		return link
	case "resumed":
		if pending != nil && pending.Target.CandidateSHA == r.CandidateSHA && pending.Target.ManifestSHA256 == r.ManifestSHA256 {
			link.Status, link.RequestID = "result", pending.ID
			return link
		}
	}
	return nil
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
