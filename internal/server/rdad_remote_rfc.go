// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

const rfcHostCheckTimeout = 6 * time.Second

type rfcPreparationGrant struct {
	Expires              time.Time        `json:"expires"`
	Units                int64            `json:"units"`
	ModelBudgetDirectory string           `json:"modelBudgetDirectory,omitempty"`
	Context              *rfcContextGrant `json:"context,omitempty"`
}

type remoteRFC struct {
	SearchConfig         *admission.IndexConfig     `json:"searchConfig,omitempty"`
	SearchEvidence       []admission.SearchEvidence `json:"searchEvidence,omitempty"`
	Admission            *admission.Selection       `json:"admission,omitempty"`
	AdmissionDigest      string                     `json:"admissionDigest,omitempty"`
	ProvenanceSHA256     string                     `json:"provenanceSha256,omitempty"`
	OriginalOperation    string                     `json:"originalOperation"`
	SourceOperation      string                     `json:"sourceOperation"`
	InstallationID       int64                      `json:"installationId"`
	Expires              time.Time                  `json:"expires"`
	SourceSHA            string                     `json:"sourceSha,omitempty"`
	SourceActorID        int64                      `json:"sourceActorId,omitempty"`
	ReceiptID            string                     `json:"receiptId,omitempty"`
	Attempt              int                        `json:"attempt,omitempty"`
	TotalUsedUnits       int64                      `json:"totalUsedUnits,omitempty"`
	State                string                     `json:"state,omitempty"`
	ActionNeededAt       *time.Time                 `json:"actionNeededAt,omitempty"`
	ExecutionID          string                     `json:"executionId,omitempty"`
	ModelBudgetDirectory string                     `json:"modelBudgetDirectory,omitempty"`
	ReservedUnits        int64                      `json:"reservedUnits,omitempty"`
	UsedUnits            *int64                     `json:"usedUnits,omitempty"`
	Reason               string                     `json:"reason,omitempty"`
	Version              string                     `json:"version,omitempty"`
	Draft                *rfcDraft                  `json:"draft,omitempty"`
	Decision             *rfcDecision               `json:"decision,omitempty"`
	Cancellation         *rfcDecision               `json:"cancellation,omitempty"`
	History              []rfcAttempt               `json:"history,omitempty"`
}

type rfcAttempt struct {
	Target           string       `json:"target"`
	State            string       `json:"state"`
	Reason           string       `json:"reason,omitempty"`
	UsedUnits        *int64       `json:"usedUnits,omitempty"`
	Cancellation     *rfcDecision `json:"cancellation,omitempty"`
	RestartedBy      string       `json:"restartedBy"`
	RestartedAt      time.Time    `json:"restartedAt"`
	Version          string       `json:"version,omitempty"`
	Draft            *rfcDraft    `json:"draft,omitempty"`
	Decision         *rfcDecision `json:"decision,omitempty"`
	ProvenanceSHA256 string       `json:"provenanceSha256,omitempty"`
}

type rfcDraft = rdad.RFCDraft

type rfcDecision struct {
	Action   string    `json:"action"`
	Actor    string    `json:"actor"`
	GitHubID int64     `json:"githubId,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	At       time.Time `json:"at"`
}

type remoteRFCView struct {
	Provenance       *rfcDraftProvenance `json:"provenance,omitempty"`
	Accounting       string              `json:"accounting,omitempty"`
	DraftRestricted  bool                `json:"draftRestricted,omitempty"`
	State            string              `json:"state"`
	SourceOperation  string              `json:"sourceOperation"`
	SourceCanceled   bool                `json:"sourceCanceled,omitempty"`
	Reason           string              `json:"reason,omitempty"`
	Version          string              `json:"version,omitempty"`
	Draft            *rfcDraft           `json:"draft,omitempty"`
	Decision         *rfcDecision        `json:"decision,omitempty"`
	DecisionDeadline *time.Time          `json:"decisionDeadline,omitempty"`
	CanDecide        bool                `json:"canDecide,omitempty"`
	CanStop          bool                `json:"canStop,omitempty"`
	CanRestart       bool                `json:"canRestart,omitempty"`
	ExecutionTarget  string              `json:"executionTarget,omitempty"`
	Cancellation     *rfcDecision        `json:"cancellation,omitempty"`
}

// A trusted adapter binds its response to the exact request. Authorization
// and preparation-unit metering remain in the controller.
type rfcRequest struct {
	SearchConfig         *admission.IndexConfig
	SearchEvidence       []admission.SearchEvidence
	Admission            *admission.Selection
	AdmissionDigest      string
	Originals            map[string][]byte
	ProjectID            string
	Generation           int64
	ExecutionID          string
	SourceSHA            string
	Owner                string
	ModelBudgetDirectory string
	Issue                github.ProjectIssue
}

type rfcResult struct {
	ProjectID     string
	Generation    int64
	ExecutionID   string
	SourceSHA     string
	UsedUnits     *int64
	Terminated    bool
	NotSentReason string
	Draft         rfcDraft
}

type rfcRunner func(context.Context, rfcRequest, func() error) (rfcResult, error)

func (p *remoteProject) originalIssueOperation() string {
	if p.RFC == nil {
		return ""
	}
	return p.RFC.OriginalOperation
}

func (p *remoteProject) rfcView() *remoteRFCView {
	k := p.RFC
	if k == nil {
		return nil
	}
	return &remoteRFCView{
		State: k.State, SourceOperation: k.SourceOperation,
		SourceCanceled: slices.Contains(p.CanceledIssueOperations, k.SourceOperation),
		Reason:         k.Reason, Version: k.Version, Draft: k.Draft, Decision: k.Decision,
		ExecutionTarget: k.executionTarget(), Cancellation: k.Cancellation,
	}
}

func (p *remoteProject) rfcHoldReason() string {
	if p.RFC == nil {
		return ""
	}
	if p.RFC.ReservedUnits > 0 {
		return "RFC 準備の結果または予算が未照合です。運用担当者が照合してください。"
	}
	switch p.RFC.State {
	case "queued", "running", "stopping":
		return "RFC を準備中です。結果を確認してから解除してください。"
	case "ready":
		return "RFC 案について、所管者が判断を記録してください。"
	default:
		return ""
	}
}

// Called under remoteMu after the prior operation has been durably canceled by
// the existing Issue reconciliation path.
func (s *Server) replaceRFCSource(p *remoteProject, op *issueOperation) error {
	previous := op.input.PreviousSourceOperation
	if previous == "" {
		return nil
	}
	k := p.RFC
	if k == nil || !strings.EqualFold(p.LinkedBy, op.actor) ||
		!slices.Contains(p.CanceledIssueOperations, previous) {
		return rdad.ErrConflict
	}
	if k.SourceOperation == op.input.OperationID {
		return nil
	}
	if k.State != "" || p.Pending != nil || k.SourceOperation != previous {
		return rdad.ErrConflict
	}
	k.SourceOperation = op.input.OperationID
	k.Expires = op.expires
	return s.saveRemoteProject(p)
}

func (s *Server) acceptRFCSource(p *remoteProject, op *issueOperation, issue *github.ProjectIssue) error {
	k := p.RFC
	if k == nil || k.State != "" || k.SourceOperation != op.input.OperationID || !strings.EqualFold(p.LinkedBy, op.actor) {
		return nil
	}
	if op.admission != nil {
		if err := op.admission.freeze(p, issue); err != nil {
			return err
		}
	} else if s.rfcAdmission.applies(p) && s.rfcAdmission.required == nil {
		binding, err := s.rfcAdmission.bindIntake(p)
		if err != nil {
			return err
		}
		if err := binding.freeze(p, issue); err != nil {
			return err
		}
	}
	k.SourceSHA = issue.SnapshotSHA256
	if s.isGitea() || (k.Admission != nil && k.Admission.Preset.Profile != nil) {
		k.SourceActorID = op.githubID
	}
	receipt := fmt.Sprintf("%s/%d/%s/%s", p.ID, p.Generation, k.SourceOperation, k.SourceSHA)
	if k.AdmissionDigest != "" {
		receipt += "/" + k.AdmissionDigest
	}
	if k.SearchConfig != nil {
		receipt += "/" + k.SearchConfig.Digest()
	}
	k.ReceiptID = fmt.Sprintf("rfc-%x", sha256.Sum256([]byte(receipt)))
	k.State = "queued"
	k.Attempt = 1
	k.Expires = op.expires
	return nil
}

func (s *Server) runRemoteRFCs(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var workers sync.WaitGroup
	defer workers.Wait()
	var active sync.Map
	for ctx.Err() == nil {
		for _, id := range s.remoteRFCWork(ctx) {
			if _, busy := active.LoadOrStore(id, struct{}{}); busy {
				continue
			}
			workers.Add(1)
			go func(repoID int64) {
				defer workers.Done()
				defer active.Delete(repoID)
				if err := s.driveRemoteRFC(ctx, repoID); err != nil && !errors.Is(err, context.Canceled) {
					slog.Warn("RFC preparation could not be advanced", "repository", repoID, "error", err)
				}
			}(id)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) remoteRFCWork(ctx context.Context) []int64 {
	var ids []int64
	if s.control != nil {
		regs, err := s.control.Registrations(ctx)
		if err != nil {
			return nil
		}
		for id := range regs {
			ids = append(ids, id)
		}
	} else {
		dir, err := s.remoteDir(false)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				slog.Warn("RFC registry unavailable", "error", err)
			}
			return nil
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			slog.Warn("RFC registry cannot be listed", "error", err)
			return nil
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				break
			}
			name, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok {
				continue
			}
			id, err := s.remoteRepoID(name)
			if err != nil {
				continue
			}
			ids = append(ids, id)
		}
	}
	var work []int64
	for _, id := range ids {
		record, err := s.readRemoteRecord(id)
		if err != nil {
			slog.Warn("RFC preparation record unavailable", "repository", id, "error", err)
			continue
		}
		p := record.Generations[len(record.Generations)-1]
		if p.State == "active" && p.RFC != nil &&
			(p.RFC.State == "queued" || p.RFC.State == "running" || p.RFC.State == "stopping") {
			work = append(work, id)
		}
	}
	return work
}

func (s *Server) driveRemoteRFC(ctx context.Context, id int64) error {
	record, err := s.readRemoteRecord(id)
	if err != nil {
		return err
	}
	p := &record.Generations[len(record.Generations)-1]
	k := p.RFC
	if p.State != "active" || k == nil || (k.State != "queued" && k.State != "running" && k.State != "stopping") {
		return nil
	}

	update := func(change func(*remoteProject) error) error {
		s.remoteMu.Lock()
		defer s.remoteMu.Unlock()
		current, err := s.readRemoteRecord(id)
		if err != nil {
			return err
		}
		active := &current.Generations[len(current.Generations)-1]
		if active.State != "active" || active.Generation != p.Generation || active.RFC == nil ||
			active.RFC.ReceiptID != k.ReceiptID {
			return rdad.ErrConflict
		}
		if err := change(active); err != nil {
			return err
		}
		return s.saveRemoteProject(active)
	}
	if k.ExecutionID != "" {
		if s.rfcInspect != nil && k.ModelBudgetDirectory != "" {
			source := slices.IndexFunc(p.Goals, func(goal remoteGoal) bool {
				return goal.OperationID == k.SourceOperation && goal.Issue.SnapshotSHA256 == k.SourceSHA
			})
			if source >= 0 {
				request := makeRFCRequest(p, &p.Goals[source].Issue)
				if s.sameRFCModelBudget(p, &request) {
					if result, err := s.rfcInspect(ctx, request); err == nil {
						return update(func(active *remoteProject) error {
							if active.RFC.ExecutionID != k.ExecutionID || active.RFC.State != k.State {
								return rdad.ErrConflict
							}
							return s.finishRFC(active, &request, &result, nil)
						})
					}
				}
			}
		}
		return update(func(active *remoteProject) error {
			if active.RFC.State != k.State || active.RFC.ExecutionID != k.ExecutionID {
				return rdad.ErrConflict
			}
			active.RFC.stop("outcome_unknown")
			return nil
		})
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var registered string
	defer func() {
		if registered != "" {
			s.rfcCancels.Delete(registered)
		}
	}()
	var request rfcRequest
	var reason string
	if s.rfcRunner == nil {
		reason = "runner_unavailable"
	} else {
		reason = s.rfcPermission(p)
		if reason == "" && s.verifyRFCHostAccess(runCtx, p, true) != nil {
			reason = "access_denied"
		}
	}
	err = update(func(active *remoteProject) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		k := active.RFC
		if k.State != "queued" || k.ExecutionID != "" {
			return rdad.ErrConflict
		}
		var grant *rfcPreparationGrant
		if reason == "" {
			grant, reason = s.rfcDispatchGrant(active)
		}
		if reason != "" {
			k.stop(reason)
			return nil
		}
		if k.ModelBudgetDirectory != "" && k.ModelBudgetDirectory != grant.ModelBudgetDirectory {
			k.stop("access_denied")
			return nil
		}
		k.ModelBudgetDirectory = grant.ModelBudgetDirectory
		i := slices.IndexFunc(active.Goals, func(goal remoteGoal) bool {
			return goal.OperationID == k.SourceOperation && goal.Issue.SnapshotSHA256 == k.SourceSHA
		})
		if i < 0 {
			k.stop("source_unavailable")
			return nil
		}
		request = makeRFCRequest(active, &active.Goals[i].Issue)
		request.ExecutionID = k.executionTarget()
		k.ExecutionID = request.ExecutionID
		k.ReservedUnits = 1
		s.rfcCancels.Store(k.ExecutionID, cancel)
		registered = k.ExecutionID
		return nil
	})
	if err != nil || request.ExecutionID == "" {
		return err
	}

	// Object reads, HTTPS search and embedding must not hold the project writer lock.
	// Persist the execution fence first. An interruption cannot invent a fresh
	// attempt or release a separate, possibly charged embedding reservation.
	current := func() error {
		active, err := s.activeRemoteProject(id, request.Generation)
		if err != nil {
			return rdad.ErrForbidden
		}
		k := active.RFC
		if k == nil || k.State != "queued" || k.ExecutionID != request.ExecutionID || k.AdmissionDigest != request.AdmissionDigest ||
			k.SourceActorID != p.RFC.SourceActorID || !sameRFCSearchConfig(k.SearchConfig, request.SearchConfig) {
			return rdad.ErrForbidden
		}
		grant, reason := s.rfcDispatchGrant(active)
		if reason != "" || grant.ModelBudgetDirectory != request.ModelBudgetDirectory {
			return rdad.ErrForbidden
		}
		return s.verifyRFCHostAccess(runCtx, active, false)
	}
	if request.SearchConfig != nil {
		if err := s.rfcAdmission.prepareSearch(runCtx, &request, current); err != nil {
			return update(func(active *remoteProject) error {
				k := active.RFC
				if (k.State != "queued" && k.State != "stopping") || k.ExecutionID != request.ExecutionID {
					return rdad.ErrConflict
				}
				if errors.Is(err, admission.ErrEmbeddingOutcomeUnknown) {
					// Retain the RFC preparation hold so a restart cannot allocate
					// a new execution ID while the embedding remains unconfirmed.
					k.stop("outcome_unknown")
					return nil
				}
				k.ReservedUnits = 0 // No generation dispatched, embedding has its own ledger.
				k.stop("search_unavailable")
				return nil
			})
		}
	} else if request.Admission != nil || request.AdmissionDigest != "" || (s.rfcAdmission != nil && s.rfcAdmission.required == nil) {
		originals, err := s.rfcAdmission.prepare(runCtx, &request, current)
		if err != nil || runCtx.Err() != nil {
			return update(func(active *remoteProject) error {
				k := active.RFC
				if (k.State != "queued" && k.State != "stopping") || k.ExecutionID != request.ExecutionID {
					return rdad.ErrConflict
				}
				k.ExecutionID, k.ReservedUnits = "", 0
				if k.State == "stopping" {
					k.State = "canceled"
					return nil
				}
				k.stop("admission_unavailable")
				return nil
			})
		}
		request.Originals = originals
	}

	if current() != nil {
		return update(func(active *remoteProject) error {
			k := active.RFC
			if k.ExecutionID != request.ExecutionID || k.State != "queued" && k.State != "stopping" {
				return rdad.ErrConflict
			}
			k.ReservedUnits = 0
			if k.State == "stopping" {
				k.State = "canceled"
			} else {
				k.stop("access_denied")
			}
			return nil
		})
	}
	result, runErr := s.rfcRunner(runCtx, request, func() error {
		if err := current(); err != nil {
			return err
		}
		return update(func(active *remoteProject) error {
			k := active.RFC
			if runCtx.Err() != nil || k.State != "queued" || k.ExecutionID != request.ExecutionID ||
				k.SourceActorID != p.RFC.SourceActorID || s.rfcPermission(active) != "" || !s.sameRFCModelBudget(active, &request) {
				return rdad.ErrForbidden
			}
			if k.AdmissionDigest != request.AdmissionDigest {
				return rdad.ErrForbidden
			}
			if k.SearchConfig != nil || request.SearchConfig != nil {
				if k.SearchConfig == nil || request.SearchConfig == nil || *k.SearchConfig != *request.SearchConfig ||
					!s.rfcAdmission.authorizeSearch(runCtx, &request) {
					return rdad.ErrForbidden
				}
				k.SearchEvidence = append(k.SearchEvidence, request.SearchEvidence...)
			} else if request.Admission != nil && !s.rfcAdmission.authorize(runCtx, &request) {
				return rdad.ErrForbidden
			}
			if k.Admission != nil && k.Admission.Preset.Profile != nil {
				proof, _ := k.provenance(admission.Identity{Project: request.ProjectID, Generation: request.Generation})
				if proof == nil {
					return rdad.ErrForbidden
				}
				k.ProvenanceSHA256 = proof.digest()
			}
			k.State = "running"
			return nil
		})
	})
	return update(func(active *remoteProject) error {
		return s.finishRFC(active, &request, &result, runErr)
	})
}

func sameRFCSearchConfig(a, b *admission.IndexConfig) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func makeRFCRequest(p *remoteProject, issue *github.ProjectIssue) rfcRequest {
	return rfcRequest{ProjectID: p.ID, Generation: p.Generation, ExecutionID: p.RFC.ExecutionID,
		SourceSHA: p.RFC.SourceSHA, Owner: p.LinkedBy, ModelBudgetDirectory: p.RFC.ModelBudgetDirectory, Issue: *issue,
		Admission: p.RFC.Admission, AdmissionDigest: p.RFC.AdmissionDigest, SearchConfig: p.RFC.SearchConfig}
}

func (s *Server) sameRFCModelBudget(p *remoteProject, request *rfcRequest) bool {
	grant, reason := s.rfcGrant(p)
	return reason == "" && grant.ModelBudgetDirectory == request.ModelBudgetDirectory
}

func (s *Server) finishRFC(active *remoteProject, request *rfcRequest, result *rfcResult, runErr error) error {
	k := active.RFC
	if (k.State != "running" && k.State != "queued" && k.State != "stopping") || k.ExecutionID != request.ExecutionID {
		return rdad.ErrConflict
	}
	canceling := k.State == "stopping"
	if (runErr != nil && !canceling) || (canceling && !result.Terminated) ||
		result.ExecutionID != request.ExecutionID || result.ProjectID != request.ProjectID ||
		result.Generation != request.Generation || result.SourceSHA != request.SourceSHA ||
		result.UsedUnits == nil || *result.UsedUnits < 0 || *result.UsedUnits > k.ReservedUnits {
		k.stop("outcome_unknown")
		return nil
	}
	k.UsedUnits, k.ReservedUnits = result.UsedUnits, 0
	k.TotalUsedUnits += *result.UsedUnits
	if canceling {
		k.State = "canceled"
		return nil
	}
	if !s.sameRFCModelBudget(active, request) {
		k.stop("access_denied")
		return nil
	}
	if result.NotSentReason != "" && *result.UsedUnits == 0 {
		k.stop(result.NotSentReason)
		return nil
	}
	version := rfcDraftVersion(k.ExecutionID, &result.Draft)
	if k.State != "running" || version == "" {
		k.stop("draft_unavailable")
		return nil
	}
	k.Version = version
	draft := result.Draft
	k.State, k.Draft = "ready", &draft
	now := time.Now().UTC()
	k.ActionNeededAt = &now
	return nil
}

func rfcDraftVersion(execution string, draft *rfcDraft) string {
	if execution == "" || draft == nil || !draft.Valid() {
		return ""
	}
	data, err := json.Marshal(draft)
	if err != nil || len(data) > rdad.MaxRFCDraftBytes {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(append([]byte(execution+"\x00"), data...)))
}

func (k *remoteRFC) stop(reason string) {
	k.State, k.Reason = "stopped", reason
	now := time.Now().UTC()
	k.ActionNeededAt = &now
}

func (k *remoteRFC) executionTarget() string {
	if k.ReceiptID == "" {
		return ""
	}
	return fmt.Sprintf("%s-%d", k.ReceiptID, k.Attempt)
}

func (s *Server) rfcPermission(p *remoteProject) string {
	_, reason := s.rfcDispatchGrant(p)
	return reason
}

func (s *Server) rfcDispatchGrant(p *remoteProject) (preparation *rfcPreparationGrant, reason string) {
	grant, reason := s.rfcGrant(p)
	if reason != "" {
		return nil, reason
	}
	if scope := grant.Context; scope != nil {
		k := p.RFC
		// A legacy intake can still reconcile its GitHub result. It has no
		// frozen context authorizing dispatch under the current WP-02 grant.
		if !s.rfcAdmission.servesContext(p, scope) || k.Admission == nil || k.AdmissionDigest == "" ||
			k.Admission.Preset.Profile == nil || scope.Search != (k.SearchConfig != nil) {
			return nil, "admission_unavailable"
		}
	}
	if grant.Units <= p.RFC.TotalUsedUnits {
		return nil, "budget_unavailable"
	}
	return grant, ""
}

func (s *Server) rfcGrant(p *remoteProject) (preparation *rfcPreparationGrant, reason string) {
	grant, reason := s.rfcRepositoryGrant(p)
	if reason != "" {
		return nil, reason
	}
	return grant.RFCPreparation, ""
}

func (s *Server) rfcRepositoryGrant(p *remoteProject) (repository *remoteRepositoryGrant, reason string) {
	cat, err := s.currentRemoteCatalog()
	if err != nil || !time.Now().Before(p.RFC.Expires) {
		return nil, "access_denied"
	}
	grant, err := cat.remoteGrant(p.LinkedBy, p.RepositoryID)
	if err != nil || grant.InstallationID != p.RFC.InstallationID ||
		grant.RFCPreparation == nil || !time.Now().Before(grant.RFCPreparation.Expires) {
		return nil, "access_denied"
	}
	return grant, ""
}

// Recheck live host permissions outside the project writer lock. Legacy
// preparations retain their initial installation check.
func (s *Server) verifyRFCHostAccess(ctx context.Context, p *remoteProject, initial bool) error {
	grant, reason := s.rfcRepositoryGrant(p)
	if reason != "" || ctx.Err() != nil {
		return rdad.ErrForbidden
	}
	if s.isGitea() {
		_, _, err := s.giteaRepo(ctx, grant, p.LinkedBy, p.RFC.SourceActorID)
		if scope := grant.RFCPreparation.Context; err == nil && scope != nil {
			_, _, err = s.giteaRepo(ctx, grant, scope.Operator, 0)
		}
		return err
	}
	if grant.RFCPreparation.Context == nil && !initial {
		return nil
	}
	client := s.remoteGitHub()
	check := ctx
	var repo github.ProjectRepository
	var err error
	if scope := grant.RFCPreparation.Context; scope != nil {
		var cancel context.CancelFunc
		check, cancel = context.WithTimeout(ctx, rfcHostCheckTimeout)
		defer cancel()
		repo, err = client.RepositoryForActors(check, grant.InstallationID, p.RepositoryID, false,
			github.ProjectActor{Login: p.LinkedBy, ID: p.RFC.SourceActorID}, github.ProjectActor{Login: scope.Operator})
	} else {
		repo, err = client.Repository(check, grant.InstallationID, p.RepositoryID, false)
	}
	if err != nil || repo.ID != p.RepositoryID || check.Err() != nil {
		return rdad.ErrForbidden
	}
	return nil
}

func (s *Server) handleRemoteRFCDecision(w http.ResponseWriter, r *http.Request, user *authUser, id string) {
	var input struct {
		Generation int64  `json:"generation"`
		Version    string `json:"version"`
		Action     string `json:"action"`
		Reason     string `json:"reason,omitempty"`
	}
	if rdadJSON(r, w, &input) != nil || input.Generation < 1 || input.Version == "" {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	input.Reason = strings.TrimSpace(input.Reason)
	if len(input.Reason) > 2048 ||
		(input.Action != "adopt" && input.Action != "return" && input.Action != "decline") ||
		(input.Action != "adopt" && input.Reason == "") {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	_, err := s.changeRemoteRFC(r, user, id, input.Generation, func(k *remoteRFC) error {
		if k.Version != input.Version {
			return rdad.ErrConflict
		}
		if k.Decision != nil {
			if k.Decision.Action != input.Action || k.Decision.Reason != input.Reason ||
				!strings.EqualFold(k.Decision.Actor, user.Login) {
				return rdad.ErrConflict
			}
			return nil
		}
		if k.State != "ready" {
			return rdad.ErrConflict
		}
		if _, ok := s.reviewRFC(k, user.Login, admission.Identity{Project: id, Generation: input.Generation}); !ok {
			return rdad.ErrForbidden
		}
		k.State = map[string]string{"adopt": "adopted", "return": "returned", "decline": "declined"}[input.Action]
		k.Decision = &rfcDecision{Action: input.Action, Actor: user.Login, GitHubID: user.GitHubID, Reason: input.Reason, At: time.Now().UTC()}
		return nil
	})
	if err != nil {
		remoteFailure(w, err)
		return
	}
	_ = json.NewEncoder(w).Encode(struct{}{})
}

func (s *Server) handleRemoteRFCStop(w http.ResponseWriter, r *http.Request, user *authUser, id string) {
	var input struct {
		Generation  int64  `json:"generation"`
		ExecutionID string `json:"executionId"`
		Reason      string `json:"reason"`
	}
	if rdadJSON(r, w, &input) != nil || input.Generation < 1 || input.ExecutionID == "" {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	input.Reason = strings.TrimSpace(input.Reason)
	if input.Reason == "" || len(input.Reason) > 2048 {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	executionID, err := s.changeRemoteRFC(r, user, id, input.Generation, func(k *remoteRFC) error {
		if k.executionTarget() != input.ExecutionID {
			return rdad.ErrConflict
		}
		if k.Cancellation != nil {
			if k.Cancellation.Reason != input.Reason || !strings.EqualFold(k.Cancellation.Actor, user.Login) {
				return rdad.ErrConflict
			}
			return nil
		}
		if k.State != "queued" && k.State != "running" {
			return rdad.ErrConflict
		}
		k.Cancellation = &rfcDecision{Action: "stop", Actor: user.Login, GitHubID: user.GitHubID, Reason: input.Reason, At: time.Now().UTC()}
		k.State = "canceled"
		if k.ExecutionID != "" {
			k.State = "stopping"
		}
		return nil
	})
	if err != nil {
		remoteFailure(w, err)
		return
	}
	if cancel, ok := s.rfcCancels.Load(executionID); ok {
		cancel.(context.CancelFunc)()
	}
	_ = json.NewEncoder(w).Encode(struct{}{})
}

func (s *Server) handleRemoteRFCRestart(w http.ResponseWriter, r *http.Request, user *authUser, id string) {
	var input struct {
		Generation  int64  `json:"generation"`
		ExecutionID string `json:"executionId"`
	}
	if rdadJSON(r, w, &input) != nil || input.Generation < 1 || input.ExecutionID == "" {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	_, err := s.changeRemoteRFC(r, user, id, input.Generation, func(k *remoteRFC) error {
		if k.Attempt > 1 && input.ExecutionID == fmt.Sprintf("%s-%d", k.ReceiptID, k.Attempt-1) {
			return nil
		}
		if k.executionTarget() != input.ExecutionID || k.ReservedUnits > 0 ||
			(k.State != "canceled" && k.State != "stopped" && k.State != "returned") {
			return rdad.ErrConflict
		}
		k.History = append(k.History, rfcAttempt{Target: k.executionTarget(), State: k.State, Reason: k.Reason,
			UsedUnits: k.UsedUnits, Cancellation: k.Cancellation, RestartedBy: user.Login, RestartedAt: time.Now().UTC(),
			Version: k.Version, Draft: k.Draft, Decision: k.Decision, ProvenanceSHA256: k.ProvenanceSHA256})
		k.Expires = user.ExpiresAt
		k.Attempt++
		k.State, k.ExecutionID, k.Reason = "queued", "", ""
		k.Cancellation, k.UsedUnits = nil, nil
		k.Version, k.Draft, k.Decision = "", nil, nil
		k.ProvenanceSHA256 = ""
		return nil
	})
	if err != nil {
		remoteFailure(w, err)
		return
	}
	_ = json.NewEncoder(w).Encode(struct{}{})
}

func (s *Server) changeRemoteRFC(r *http.Request, user *authUser, id string, generation int64, change func(*remoteRFC) error) (string, error) {
	p, grant, err := s.remoteProjectForOperation(user.Login, id, generation)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(p.LinkedBy, user.Login) {
		return "", rdad.ErrForbidden
	}
	repo, err := s.repositoryForActor(r.Context(), grant, false, user.Login, user.GitHubID)
	if err != nil || repo.ID != p.RepositoryID {
		return "", rdad.ErrForbidden
	}
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	if !time.Now().Before(user.ExpiresAt) || r.Context().Err() != nil {
		return "", rdad.ErrForbidden
	}
	current, currentGrant, err := s.remoteProjectForOperation(user.Login, id, generation)
	if err != nil {
		return "", err
	}
	if currentGrant.InstallationID != grant.InstallationID || !strings.EqualFold(current.LinkedBy, user.Login) ||
		currentGrant.Planning != nil && !initialSameIdentity(currentGrant.Planning.Owner, user.GitHubID, user.Login) ||
		!s.notificationIdentityAllowed(current, currentGrant, user) {
		return "", rdad.ErrForbidden
	}
	k := current.RFC
	if k == nil || k.InstallationID != currentGrant.InstallationID {
		return "", rdad.ErrConflict
	}
	if k.SourceActorID != 0 && k.SourceActorID != user.GitHubID {
		return "", rdad.ErrForbidden
	}
	if err := change(k); err != nil {
		return "", err
	}
	if err := s.saveRemoteProject(current); err != nil {
		return "", err
	}
	return k.ExecutionID, nil
}
