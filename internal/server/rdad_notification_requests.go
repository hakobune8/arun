// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
)

type notificationRequest struct {
	ID, Version, Kind, Fragment string
	At, Expires                 time.Time
}

func notificationHash(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func requestFragment(path string, query url.Values) string {
	return projectReturnFragment("#" + path + "?" + query.Encode())
}

func (s *Server) rfcNotification(p *remoteProject, actor string, now time.Time) (notificationRequest, bool) {
	rfc := p.RFC
	if rfc == nil || rfc.ActionNeededAt == nil || !strings.EqualFold(p.LinkedBy, actor) || rfc.Decision != nil {
		return notificationRequest{}, false
	}
	grant, reason := s.rfcGrant(p)
	if reason != "" {
		return notificationRequest{}, false
	}
	request := notificationRequest{At: *rfc.ActionNeededAt, Expires: minTime(rfc.Expires, grant.Expires)}
	switch rfc.State {
	case "ready":
		request.ID, request.Version, request.Kind = "rfc-"+rfc.Version, rfc.Version, "rfc"
	case "stopped":
		directory := grant.ModelBudgetDirectory
		if rfc.Version != "" || rfc.ReservedUnits > 0 || rfc.TotalUsedUnits >= grant.Units || s.rfcRunner == nil ||
			s.rfcInspect != nil && (directory == "" || rfc.ModelBudgetDirectory != "" && rfc.ModelBudgetDirectory != directory) {
			return notificationRequest{}, false
		}
		request.Version, request.Kind = rfc.executionTarget(), "rfc_stop"
		request.ID = "rfc-stop-" + request.Version
	default:
		return notificationRequest{}, false
	}
	request.Fragment = requestFragment("repositories/"+p.ID+"/"+strconv.FormatInt(p.Generation, 10), url.Values{"request": {request.ID}})
	return request, request.Version != "" && request.Fragment != "" && now.Before(request.Expires)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func phaseRequestEvent(state *rdad.State, requestID, action string) time.Time {
	for i := len(state.Events) - 1; i >= 0; i-- {
		event := &state.Events[i]
		if event.RequestID == requestID && event.Action == action {
			return event.At
		}
	}
	return time.Time{}
}

func phaseNotificationRequests(p *remoteProject, cfg *rdadConfig, state *rdad.State, actor string, now time.Time) []notificationRequest {
	requests := []notificationRequest{}
	isOwner := strings.EqualFold(cfg.Plan.Owner, actor)
	path := "projects/" + p.LegacyProjectID
	for i := range cfg.Plan.Packages {
		wp := &cfg.Plan.Packages[i]
		work := state.Work[wp.ID]
		if work == nil {
			continue
		}
		request := state.Requests[work.RequestID]
		if work.State == "awaiting_acceptance" && gateStopReason(&cfg.Plan, wp, work, request, now) == "" &&
			len(request.AllowedDecisions) > 0 {
			expires := effectiveDecisionExpiry(request, &cfg.Plan, &authUser{Login: actor, ExpiresAt: cfg.Plan.Expires})
			requests = append(requests, notificationRequest{ID: request.ID, Kind: "artifact", Version: notificationHash(request.Target),
				At: phaseRequestEvent(state, request.ID, "gate_requested"), Expires: expires,
				Fragment: requestFragment(path, url.Values{"request": {request.ID}})})
		}
		if !isOwner || work.BlockedKind == rdad.SignedEvidenceHold {
			continue
		}
		recovery := work.RecoveryRequest
		if recovery == nil || recovery.StopID != work.StopID || recovery.Status != "proposal" {
			continue
		}
		if recovery.Review == nil && recovery.ProposalDigest != "" {
			requests = append(requests, notificationRequest{ID: recovery.ID, Kind: "recovery_proposal", Version: recovery.ProposalDigest,
				At: phaseRequestEvent(state, recovery.ID, "recovery_result"), Expires: cfg.Plan.Expires,
				Fragment: requestFragment(path, url.Values{"proposal": {wp.ID}, "target": {strings.Join([]string{recovery.StopID, recovery.ID, recovery.ProposalDigest}, ":")}})})
		}
		revision := work.PlanRevision
		if revision != nil && revision.CanApprove && revision.Status == "ready" && revision.ApprovedAt == nil &&
			recovery.Review != nil && recovery.Preparation != nil && recovery.Preparation.Result != nil {
			requests = append(requests, notificationRequest{ID: "revision-" + revision.RevisionDigest, Kind: "restart_plan", Version: revision.RevisionDigest,
				At: phaseRequestEvent(state, recovery.Preparation.ID, "recovery_preparation_draft"), Expires: minTime(cfg.Plan.Expires, revision.Expires),
				Fragment: requestFragment(path, url.Values{"execution": {wp.ID}, "revision": {revision.RevisionDigest}})})
		}
	}
	progress := projectProgress{}
	progress.summarize(state, &cfg.Plan, &authUser{Login: actor, ExpiresAt: cfg.Plan.Expires})
	if isOwner && progress.Status == "stopped" && progress.CanRequestRecovery && progress.StopID != "" &&
		(progress.RecoveryRequest == nil || progress.RecoveryRequest.StopID != progress.StopID) {
		for i := len(state.Events) - 1; i >= 0; i-- {
			event := &state.Events[i]
			if event.WP == progress.CurrentWP && slices.Contains([]string{"blocked", "failed", "gate_decided", "gate_closed",
				"canceled", "awaiting_proposal", "reserve_and_dispatch", "reverified", "verified"}, event.Action) {
				requests = append(requests, notificationRequest{ID: progress.StopID, Kind: "stop", Version: progress.StopID,
					At: event.At, Expires: cfg.Plan.Expires, Fragment: requestFragment(path, url.Values{"stop": {progress.StopID}})})
				break
			}
		}
	}
	return requests
}

func (s *Server) notificationRequests(ctx context.Context, p *remoteProject, grant *remoteRepositoryGrant, recipient github.ProjectNotificationRecipient, now time.Time) ([]notificationRequest, error) {
	var requests []notificationRequest
	if request, ok := s.rfcNotification(p, recipient.Login, now); ok {
		requests = append(requests, request)
	}
	if p.Planning != nil {
		actor := &authUser{Login: recipient.Login, GitHubID: recipient.UserID}
		view := s.planningView(p, grant, actor, now)
		if view != nil {
			for _, gate := range []*initialGateView{view.Contract, view.Plan} {
				if gate != nil && gate.CanDecide {
					requests = append(requests, notificationRequest{ID: gate.Request, Version: gate.Version, Kind: "initial_" + string(gate.Kind),
						At: gate.Created, Expires: minTime(gate.Expires, grant.Planning.decisionDeadline(gate.Kind, gate.Version, recipient.UserID, recipient.Login)),
						Fragment: requestFragment("repositories/"+p.ID+"/"+strconv.FormatInt(p.Generation, 10), url.Values{"request": {gate.Request}})})
				}
			}
		}
	}
	if p.LegacyProjectID == "" || p.Planning != nil && p.Planning.Start != nil && p.Planning.Start.StartedAt == nil {
		return requests, nil
	}
	phase, cfg, err := s.legacyPhase(p.LegacyProjectID, p.LinkedBy)
	if err != nil {
		return nil, err
	}
	controller, err := phase.rdadController(*cfg)
	if err != nil {
		return nil, err
	}
	state, err := controller.View(ctx, recipient.Login)
	if errors.Is(err, rdad.ErrNotStarted) || errors.Is(err, rdad.ErrForbidden) || errors.Is(err, os.ErrNotExist) {
		return requests, nil
	}
	if err != nil {
		return nil, err
	}
	return append(requests, phaseNotificationRequests(p, cfg, state, recipient.Login, now)...), nil
}
