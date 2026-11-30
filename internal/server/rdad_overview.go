package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
)

type rdadPlannedGate struct {
	WP        string     `json:"wp"`
	Trigger   string     `json:"trigger"`
	Judge     string     `json:"judge"`
	RequestID string     `json:"requestId,omitempty"`
	Expires   *time.Time `json:"expires,omitempty"`
}

type rdadBudget struct {
	Total     int64 `json:"total"`
	Reserved  int64 `json:"reserved"`
	Spent     int64 `json:"spent"`
	Remaining int64 `json:"remaining"`
}

type rdadOverview struct {
	Actor       string            `json:"actor"`
	Role        string            `json:"role"`
	Owner       string            `json:"owner"`
	PlanVersion string            `json:"planVersion"`
	Expires     time.Time         `json:"expires"`
	Revoked     bool              `json:"revoked"`
	Operations  []string          `json:"operations"`
	Budget      rdadBudget        `json:"budget"`
	Gates       []rdadPlannedGate `json:"gates"`
}

// A delegate's personal decision window does not close the gate for other judges.
func gateStopReason(plan *rdad.Plan, wp *rdad.Package, work *rdad.Work, req *rdad.GateRequest, now time.Time) string {
	switch {
	case plan.Revoked || !now.Before(plan.Expires) || req != nil && (!now.Before(req.Expires) || req.State == "revoked"):
		return "Decision permission expired or was revoked"
	case !slices.Contains(plan.Operations, "decide"):
		return "Decisions are disabled for this phase"
	case req == nil || !req.MatchesCurrentWork(wp, work):
		return "Decision target is no longer current"
	default:
		return ""
	}
}

func plannedGate(plan *rdad.Plan, wp *rdad.Package, view *rdad.State, now time.Time) rdadPlannedGate {
	gate := rdadPlannedGate{WP: wp.ID, Trigger: "after_verification", Judge: plan.Owner}
	if view == nil || view.Work[wp.ID] == nil {
		return gate
	}
	work := view.Work[wp.ID]
	switch work.State {
	case "awaiting_acceptance":
		req := view.Requests[work.RequestID]
		if gateStopReason(plan, wp, work, req, now) != "" {
			gate.Trigger = "blocked"
		} else {
			gate.Trigger, gate.RequestID, gate.Expires = "awaiting_decision", req.ID, &req.Expires
		}
	case "accepted", "rejected":
		gate.Trigger = "completed"
	case "failed", "blocked", "changes_requested":
		gate.Trigger = "blocked"
	}
	return gate
}

func rdadOverviewFor(ctx context.Context, c *rdad.Controller, p *rdad.Plan, actor string) (rdadOverview, error) {
	out := rdadOverview{Actor: actor, Owner: p.Owner, Role: "owner", PlanVersion: p.Version, Expires: p.Expires, Revoked: p.Revoked,
		Operations: []string{}, Gates: []rdadPlannedGate{}, Budget: rdadBudget{Total: p.Budget, Remaining: p.Budget}}
	isOwner := strings.EqualFold(actor, p.Owner)
	permitted := map[string]bool{}
	active := !p.Revoked && time.Now().Before(p.Expires)
	if isOwner {
		out.Operations = append(out.Operations, "view")
		if active {
			out.Operations = append(out.Operations, p.Operations...)
		}
	} else {
		out.Role = "delegate"
		if !active {
			return out, rdad.ErrForbidden
		}
		for _, d := range p.Delegates {
			if !strings.EqualFold(d.Actor, actor) || d.Revoked || !time.Now().Before(d.Expires) {
				continue
			}
			if slices.Contains(d.Operations, "view") || slices.Contains(d.Operations, "decide") {
				permitted[d.WP] = true
				if !slices.Contains(out.Operations, "view") {
					out.Operations = append(out.Operations, "view")
				}
				if slices.Contains(d.Operations, "decide") && slices.Contains(p.Operations, "decide") && !slices.Contains(out.Operations, "decide") {
					out.Operations = append(out.Operations, "decide")
				}
			}
		}
		if len(permitted) == 0 {
			return out, rdad.ErrForbidden
		}
	}
	view, err := c.View(ctx, actor)
	if err != nil && !errors.Is(err, rdad.ErrNotStarted) {
		return out, err
	}
	now := time.Now()
	for i := range p.Packages {
		pkg := &p.Packages[i]
		if !rdad.HumanGateRequired(p, pkg.ID) || (!isOwner && !permitted[pkg.ID]) {
			continue
		}
		out.Gates = append(out.Gates, plannedGate(p, pkg, view, now))
	}
	// Delegates see phase-level capacity, while per-package details remain scoped.
	state, err := c.Snapshot()
	if err != nil && !errors.Is(err, rdad.ErrNotStarted) {
		return out, err
	}
	if state != nil {
		for _, w := range state.Work {
			for i := range w.Attempts {
				a := &w.Attempts[i]
				if a.Spent == nil {
					out.Budget.Reserved += a.Reserved
				} else {
					out.Budget.Spent += *a.Spent
				}
			}
		}
	}
	out.Budget.Remaining = out.Budget.Total - out.Budget.Spent - out.Budget.Reserved
	return out, nil
}
