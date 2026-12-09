// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

const initialDraftLimit = 64 << 10

type initialGateKind string

const (
	initialContract initialGateKind = "contract"
	initialPlan     initialGateKind = "plan"
)

type initialReviewer struct {
	github.ProjectNotificationRecipient
	Versions map[initialGateKind]string `json:"versions"`
	Expires  time.Time                  `json:"expires"`
}

type initialStartPolicy struct {
	PlanVersion string    `json:"planVersion"`
	Environment string    `json:"environment"`
	MaxBudget   int64     `json:"maxBudget"`
	Operations  []string  `json:"operations"`
	Expires     time.Time `json:"expires"`
}

type initialPlanningGrant struct {
	Generation int64                               `json:"generation"`
	Owner      github.ProjectNotificationRecipient `json:"owner"`
	Reviewers  []initialReviewer                   `json:"reviewers,omitempty"`
	Drafts     string                              `json:"drafts"`
	Phase      string                              `json:"phase"`
	Expires    time.Time                           `json:"expires"`
	Start      *initialStartPolicy                 `json:"start,omitempty"`
}

func (g *initialPlanningGrant) validate() error {
	if g == nil {
		return nil
	}
	if g.Generation < 1 || !g.Owner.Valid() || !projectIDPattern.MatchString(g.Phase) ||
		!filepath.IsAbs(g.Drafts) || filepath.Clean(g.Drafts) != g.Drafts || g.Expires.IsZero() || len(g.Reviewers) > 32 {
		return errors.New("invalid initial planning grant")
	}
	reviewers := map[int64]bool{g.Owner.UserID: true}
	for _, r := range g.Reviewers {
		if !r.Valid() || reviewers[r.UserID] || r.Expires.IsZero() ||
			len(r.Versions) == 0 || len(r.Versions) > 2 {
			return errors.New("invalid initial gate delegate")
		}
		for stage, version := range r.Versions {
			if (stage != initialContract && stage != initialPlan) || !isWorkerDigest(version) {
				return errors.New("unknown initial gate delegation")
			}
		}
		reviewers[r.UserID] = true
	}
	if s := g.Start; s != nil {
		if !isWorkerDigest(s.PlanVersion) || !validPlanningText(s.Environment) || s.MaxBudget < 1 ||
			s.Expires.IsZero() || len(s.Operations) == 0 || !slices.Contains(s.Operations, "build") {
			return errors.New("invalid initial execution policy")
		}
	}
	return nil
}

func initialSameIdentity(actor github.ProjectNotificationRecipient, id int64, login string) bool {
	return actor.UserID == id && strings.EqualFold(actor.Login, login)
}

func (g *initialPlanningGrant) decisionDeadline(kind initialGateKind, version string, id int64, login string) time.Time {
	if g == nil {
		return time.Time{}
	}
	if initialSameIdentity(g.Owner, id, login) {
		return g.Expires
	}
	for _, r := range g.Reviewers {
		if initialSameIdentity(r.ProjectNotificationRecipient, id, login) && r.Versions[kind] == version {
			return minTime(g.Expires, r.Expires)
		}
	}
	return time.Time{}
}

type initialSubject struct {
	Repository int64  `json:"repositoryId"`
	Generation int64  `json:"generation"`
	Issue      int64  `json:"issueId"`
	Source     string `json:"sourceSha256"`
	RFC        string `json:"rfcVersion"`
}

func (p *remoteProject) planningSubject(g *remoteRepositoryGrant) (initialSubject, bool) {
	if g == nil || g.Planning == nil || g.Planning.Generation != p.Generation || p.State != "active" ||
		!strings.EqualFold(g.Planning.Owner.Login, p.LinkedBy) || p.RFC == nil || p.RFC.InstallationID != g.InstallationID ||
		p.RFC.State != "adopted" || p.RFC.Decision == nil || p.RFC.Decision.Action != "adopt" ||
		!initialSameIdentity(g.Planning.Owner, p.RFC.Decision.GitHubID, p.RFC.Decision.Actor) {
		return initialSubject{}, false
	}
	for i := range p.Goals {
		goal := &p.Goals[i]
		if goal.OperationID == p.RFC.SourceOperation && goal.Issue.RepositoryID == p.RepositoryID &&
			goal.Issue.SnapshotSHA256 == p.RFC.SourceSHA && goal.Issue.ID > 0 && isWorkerDigest(p.RFC.Version) &&
			isWorkerDigest(p.RFC.SourceSHA) {
			return initialSubject{p.RepositoryID, p.Generation, goal.Issue.ID, p.RFC.SourceSHA, p.RFC.Version}, true
		}
	}
	return initialSubject{}, false
}

type initialDraft struct {
	Schema     int               `json:"schema"`
	Kind       initialGateKind   `json:"kind"`
	Subject    initialSubject    `json:"subject"`
	Contract   string            `json:"contractVersion,omitempty"`
	PhaseGrant string            `json:"phaseGrantSha256,omitempty"`
	Title      string            `json:"title"`
	Summary    string            `json:"summary"`
	Outcome    string            `json:"recommendation"`
	SelfReview string            `json:"selfReview"`
	Impact     string            `json:"impact"`
	Evidence   map[string]string `json:"evidence"`
	Blockers   []string          `json:"blockers,omitempty"`
	Work       []initialPlanWork `json:"work,omitempty"`
}

type initialPlanWork struct {
	ID        string   `json:"id"`
	DependsOn []string `json:"dependsOn,omitempty"`
}

var initialEvidence = map[initialGateKind][]string{
	initialContract: {"responsibilities", "inputsOutputs", "failureRecovery", "acceptance", "trustBoundary"},
	initialPlan:     {"day0", "stagedVerification", "finalVerification", "requiredAuthority"},
}

func validPlanningText(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 4096
}

func (d *initialDraft) valid(kind initialGateKind, subject initialSubject, parent string) bool {
	fields := initialEvidence[kind]
	if d.Schema != 1 || d.Kind != kind || d.Subject != subject || d.Contract != parent ||
		!validPlanningText(d.Title) || !validPlanningText(d.Summary) || !validPlanningText(d.Outcome) ||
		!validPlanningText(d.Impact) || !validPlanningText(d.SelfReview) || len(fields) != len(d.Evidence) || len(d.Blockers) > 16 {
		return false
	}
	for _, field := range fields {
		if !validPlanningText(d.Evidence[field]) {
			return false
		}
	}
	for _, blocker := range d.Blockers {
		if !validPlanningText(blocker) {
			return false
		}
	}
	if kind == initialContract {
		return d.PhaseGrant == "" && len(d.Work) == 0
	}
	if !isWorkerDigest(d.PhaseGrant) || len(d.Work) < 1 || len(d.Work) > 128 {
		return false
	}
	seen := make(map[string]bool, len(d.Work))
	for _, wp := range d.Work {
		if !remoteOperationID.MatchString(wp.ID) || seen[wp.ID] {
			return false
		}
		for _, dep := range wp.DependsOn {
			if !seen[dep] {
				return false
			}
		}
		seen[wp.ID] = true
	}
	return true
}

func loadInitialDraft(g *initialPlanningGrant, kind initialGateKind, subject initialSubject, parent string) (draft *initialDraft, version string) {
	resolved, err := rdadRealPath(g.Drafts)
	if err != nil || resolved != g.Drafts {
		return nil, ""
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() || !protectedfs.Private(resolved, info) {
		return nil, ""
	}
	raw, err := readWorkerRecord(filepath.Join(resolved, string(kind)+".json"), initialDraftLimit)
	if err != nil {
		return nil, ""
	}
	var d initialDraft
	if decodeProtectedBytes(raw, &d) != nil || !d.valid(kind, subject, parent) {
		return nil, ""
	}
	sum := sha256.Sum256(raw)
	return &d, hex.EncodeToString(sum[:])
}

type initialGateDecision struct {
	Action   string    `json:"action"`
	Actor    string    `json:"actor"`
	GitHubID int64     `json:"githubId"`
	At       time.Time `json:"at"`
	Reason   string    `json:"reason,omitempty"`
}

type initialGateRecord struct {
	Kind     initialGateKind      `json:"kind"`
	Request  string               `json:"requestId"`
	Version  string               `json:"version"`
	Created  time.Time            `json:"createdAt"`
	Expires  time.Time            `json:"expires"`
	Decision *initialGateDecision `json:"decision,omitempty"`
}

func (g *initialGateRecord) approved() bool {
	return g != nil && g.Decision != nil && g.Decision.Action == "approve"
}

type initialPlanningState struct {
	Subject      initialSubject       `json:"subject"`
	Sequence     uint64               `json:"sequence"`
	Contract     *initialGateRecord   `json:"contract,omitempty"`
	Plan         *initialGateRecord   `json:"plan,omitempty"`
	History      []initialGateRecord  `json:"history,omitempty"`
	Start        *initialStartRecord  `json:"start,omitempty"`
	StartHistory []initialStartRecord `json:"startHistory,omitempty"`
}

type initialDrafts struct {
	contract, plan *initialDraft
}

func (p *remoteProject) reconcileInitialPlanning(grant *remoteRepositoryGrant, now time.Time) (initialDrafts, bool) {
	var docs initialDrafts
	subject, eligible := p.planningSubject(grant)
	if !eligible || p.Planning != nil && p.Planning.Start != nil {
		return docs, false
	}
	g := grant.Planning
	if p.Planning == nil {
		if !now.Before(g.Expires) {
			return docs, false
		}
		p.Planning = &initialPlanningState{Subject: subject}
	}
	state := p.Planning
	updated := state.Subject != subject
	if updated {
		state.archive(&state.Contract)
		state.archive(&state.Plan)
		state.Subject = subject
	}
	contract, version := loadInitialDraft(g, initialContract, subject, "")
	docs.contract = contract
	contractChanged := state.replace(&state.Contract, initialContract, version, now, g.Expires)
	if contractChanged {
		state.archive(&state.Plan)
	}
	if state.Contract.approved() {
		plan, version := loadInitialDraft(g, initialPlan, subject, state.Contract.Version)
		docs.plan = plan
		updated = state.replace(&state.Plan, initialPlan, version, now, g.Expires) || updated
	}
	return docs, contractChanged || updated
}

func (s *initialPlanningState) archive(slot **initialGateRecord) {
	if *slot != nil {
		s.History = append(s.History, **slot)
		*slot = nil
	}
}

func (s *initialPlanningState) replace(slot **initialGateRecord, kind initialGateKind, version string, now, expires time.Time) bool {
	current := *slot
	if current != nil && current.Version == version && current.Expires.Equal(expires) {
		return false
	}
	if current == nil && (version == "" || !now.Before(expires)) {
		return false
	}
	s.archive(slot)
	if version != "" && now.Before(expires) {
		s.Sequence++
		identity := notificationHash([]any{s.Subject, kind, s.Sequence, version})
		*slot = &initialGateRecord{Kind: kind, Request: string(kind) + "-" + identity, Version: version, Created: now, Expires: expires}
	}
	return true
}

type initialGateView struct {
	initialGateRecord
	Draft     *initialDraft `json:"draft,omitempty"`
	CanDecide bool          `json:"canDecide"`
}

type initialPlanningView struct {
	Contract           *initialGateView      `json:"contract,omitempty"`
	Plan               *initialGateView      `json:"plan,omitempty"`
	History            []initialGateRecord   `json:"history,omitempty"`
	State              string                `json:"state"`
	Start              *initialStartView     `json:"start,omitempty"`
	DefaultModelPreset *admission.VersionRef `json:"defaultModelPreset,omitempty"`
	nextRefresh        time.Time
}

func (v *initialPlanningView) scheduleRefresh(now, deadline time.Time) {
	if deadline.After(now) && (v.nextRefresh.IsZero() || deadline.Before(v.nextRefresh)) {
		v.nextRefresh = deadline
	}
}

func (s *Server) planningView(p *remoteProject, g *remoteRepositoryGrant, user *authUser, now time.Time) *initialPlanningView {
	subject, eligible := p.planningSubject(g)
	if !eligible || !g.Planning.viewer(user, now) {
		return nil
	}
	planning := p.Planning
	grant := g.Planning
	view := &initialPlanningView{State: "preparing_contract"}
	view.scheduleRefresh(now, grant.delegateExpiry(user))
	if s.rfcContext != nil && p.RFC.Admission != nil &&
		initialSameIdentity(grant.Owner, user.GitHubID, user.Login) && now.Before(user.ExpiresAt) {
		id := admission.Identity{Project: p.ID, Generation: p.Generation}
		if preset, err := s.rfcContext.catalog.DefaultPreset(user.Login, id); err == nil && s.rfcContext.presetAllowed(id, preset) {
			view.DefaultModelPreset = &admission.VersionRef{ID: preset.ID, Version: preset.Version}
		}
	}
	if planning == nil || planning.Subject != subject {
		return view
	}
	for _, gate := range planning.History {
		if now.Before(grant.decisionDeadline(gate.Kind, gate.Version, user.GitHubID, user.Login)) ||
			initialSameIdentity(grant.Owner, user.GitHubID, user.Login) {
			view.History = append(view.History, gate)
		}
	}
	if planning.Start != nil {
		view.State = "start_authorized"
		view.Start = planning.Start.view()
		if planning.Start.StartedAt != nil {
			view.State = "started"
		} else {
			view.scheduleRefresh(now, planning.Start.Expires)
			if !now.Before(planning.Start.Expires) {
				view.State = "start_expired"
			} else if _, err := s.activeInitialStart(p.RepositoryID, planning.Start); err != nil {
				view.State = "start_held"
			}
			if view.State != "start_authorized" && planning.Contract != nil && planning.Plan != nil {
				available := initialStartAvailable(grant, planning.Start.Plan, user, now)
				gateExpiry := minTime(planning.Contract.Expires, planning.Plan.Expires)
				if available.CanStart && now.Before(gateExpiry) {
					spec := s.projects.phaseSpec(planning.Start.Phase)
					if spec != nil {
						cfg, _, err := readRDADConfigSnapshot(spec.Config)
						if err == nil && initialPhaseUnopened(&cfg) {
							view.Start = available
							view.scheduleRefresh(now, minTime(*available.Expires, gateExpiry))
						}
					}
				}
			}
		}
		if planning.Contract != nil && now.Before(grant.decisionDeadline(initialContract, planning.Contract.Version, user.GitHubID, user.Login)) {
			view.Contract = &initialGateView{initialGateRecord: *planning.Contract}
		}
		if planning.Plan != nil && now.Before(grant.decisionDeadline(initialPlan, planning.Plan.Version, user.GitHubID, user.Login)) {
			view.Plan = &initialGateView{initialGateRecord: *planning.Plan}
		}
		if view.Contract != nil || view.Plan != nil {
			view.scheduleRefresh(now, grant.Expires)
		}
		return view
	}
	parent := ""
	for _, gate := range []*initialGateRecord{planning.Contract, planning.Plan} {
		if gate == nil {
			break
		}
		draft, version := loadInitialDraft(grant, gate.Kind, subject, parent)
		if draft == nil || gate.Version != version {
			break
		}
		authorityExpiry := grant.decisionDeadline(gate.Kind, gate.Version, user.GitHubID, user.Login)
		deadline := minTime(authorityExpiry, gate.Expires)
		projected := &initialGateView{initialGateRecord: *gate, Draft: draft, CanDecide: gate.Decision == nil && now.Before(deadline)}
		if now.Before(authorityExpiry) ||
			initialSameIdentity(grant.Owner, user.GitHubID, user.Login) {
			if gate.Kind == initialContract {
				view.Contract = projected
			} else {
				view.Plan = projected
			}
		}
		if !gate.approved() {
			view.State = "awaiting_" + string(gate.Kind)
			if gate.Decision != nil {
				view.State = "held_" + string(gate.Kind)
			} else {
				expires := minTime(gate.Expires, grant.Expires)
				view.scheduleRefresh(now, expires)
				if !now.Before(expires) {
					view.State = "expired_" + string(gate.Kind)
				}
			}
			break
		}
		if gate.Kind == initialContract {
			parent = gate.Version
			view.State = "preparing_plan"
		} else {
			view.State = "awaiting_start"
			view.Start = initialStartAvailable(grant, gate.Version, user, now)
			gateExpiry := minTime(planning.Contract.Expires, gate.Expires)
			view.Start.CanStart = view.Start.CanStart && now.Before(gateExpiry)
			if view.Start.CanStart {
				view.scheduleRefresh(now, minTime(*view.Start.Expires, gateExpiry))
			}
		}
	}
	return view
}

type initialPlanningAction struct {
	Generation int64  `json:"generation"`
	RequestID  string `json:"requestId"`
	Version    string `json:"version"`
	Action     string `json:"action,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

func (s *Server) handleInitialPlanning(w http.ResponseWriter, r *http.Request, user *authUser, id, operation string) {
	var in initialPlanningAction
	if rdadJSON(r, w, &in) != nil || in.Generation < 1 || !isWorkerDigest(in.Version) ||
		!remoteOperationID.MatchString(in.RequestID) {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if operation == "start" && (in.Action != "" || in.Reason != "") ||
		operation != "start" && (!slices.Contains([]string{"approve", "return", "decline"}, in.Action) || len(in.Reason) > 2048 ||
			in.Action != "approve" && in.Reason == "") {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	_, grant, err := s.initialProjectForOperation(user, id, in.Generation)
	if err != nil {
		remoteFailure(w, err)
		return
	}
	repo, err := s.remoteGitHub().Repository(r.Context(), grant.InstallationID, grant.RepositoryID, false)
	if err != nil || repo.ID != grant.RepositoryID {
		remoteFailure(w, rdad.ErrForbidden)
		return
	}
	if operation == "start" {
		fence := s.legacyFence(grant.Planning.Phase)
		fence.Lock()
		defer fence.Unlock()
	}
	view, err := s.applyInitialPlanning(r.Context(), user, id, &in, operation, grant)
	if err != nil {
		remoteFailure(w, err)
		return
	}
	_ = json.NewEncoder(w).Encode(view)
}

func (s *Server) applyInitialPlanning(ctx context.Context, user *authUser, id string, in *initialPlanningAction, operation string, observed *remoteRepositoryGrant) (*initialPlanningView, error) {
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	p, nowGrant, err := s.initialProjectForOperation(user, id, in.Generation)
	now := time.Now().UTC()
	if err != nil || !reflect.DeepEqual(observed, nowGrant) || ctx.Err() != nil || !now.Before(user.ExpiresAt) {
		return nil, rdad.ErrForbidden
	}
	subject, eligible := p.planningSubject(nowGrant)
	if !eligible {
		return nil, rdad.ErrConflict
	}
	docs, changed := p.reconcileInitialPlanning(nowGrant, now)
	if changed {
		if err := s.saveRemoteProject(p); err != nil {
			return nil, err
		}
	}
	state := p.Planning
	if state == nil || state.Subject != subject {
		return nil, rdad.ErrConflict
	}
	if operation == "start" {
		value, err := s.authorizeInitialStart(p, nowGrant, state, docs.plan, user, in, now)
		if err != nil {
			return nil, err
		}
		return value, nil
	}
	if state.Start != nil {
		return nil, rdad.ErrConflict
	}
	gate, draft, kind := state.Contract, docs.contract, initialContract
	if operation == string(initialPlan) {
		gate, draft, kind = state.Plan, docs.plan, initialPlan
	}
	if gate == nil || draft == nil || gate.Request != in.RequestID || gate.Version != in.Version {
		return nil, rdad.ErrConflict
	}
	if !now.Before(minTime(nowGrant.Planning.decisionDeadline(kind, gate.Version, user.GitHubID, user.Login), gate.Expires)) {
		return nil, rdad.ErrForbidden
	}
	if gate.Decision != nil {
		d := gate.Decision
		if d.GitHubID != user.GitHubID || d.Action != in.Action || d.Reason != in.Reason {
			return nil, rdad.ErrConflict
		}
		return s.planningView(p, nowGrant, user, now), nil
	}
	if in.Action == "approve" && len(draft.Blockers) != 0 {
		return nil, rdad.ErrConflict
	}
	gate.Decision = &initialGateDecision{Action: in.Action, Actor: user.Login, GitHubID: user.GitHubID, Reason: in.Reason, At: now}
	if err := s.saveRemoteProject(p); err != nil {
		return nil, err
	}
	return s.planningView(p, nowGrant, user, now), nil
}

func initialPlanMatches(draft *initialDraft, config *rdadConfig) bool {
	if len(draft.Work) != len(config.Plan.Packages) || config.StartKey != "" || config.Plan.Revoked {
		return false
	}
	packages := make(map[string][]string, len(config.Plan.Packages))
	for i := range config.Plan.Packages {
		wp := &config.Plan.Packages[i]
		packages[wp.ID] = wp.DependsOn
	}
	expected := make(map[string][]string, len(draft.Work))
	for _, wp := range draft.Work {
		expected[wp.ID] = wp.DependsOn
	}
	return maps.EqualFunc(expected, packages, slices.Equal)
}

func (g *initialPlanningGrant) delegateExpiry(user *authUser) time.Time {
	for _, reviewer := range g.Reviewers {
		if initialSameIdentity(reviewer.ProjectNotificationRecipient, user.GitHubID, user.Login) {
			return minTime(reviewer.Expires, g.Expires)
		}
	}
	return time.Time{}
}

func (g *initialPlanningGrant) viewer(user *authUser, now time.Time) bool {
	return initialSameIdentity(g.Owner, user.GitHubID, user.Login) || now.Before(g.delegateExpiry(user))
}

// Gate delegates use only this boundary, never the registrar permission used
// by Issue mutation, repository linking, and the legacy project routes.
func (s *Server) initialProjectForOperation(user *authUser, id string, generation int64) (*remoteProject, *remoteRepositoryGrant, error) {
	repoID, err := remoteRepoID(id)
	if err != nil {
		return nil, nil, err
	}
	catalog, err := s.currentRemoteCatalog()
	if err != nil {
		return nil, nil, err
	}
	p, grant, err := s.currentPlanningGeneration(catalog, repoID)
	if err != nil || grant.Planning == nil || !grant.Planning.viewer(user, time.Now().UTC()) {
		return nil, nil, rdad.ErrForbidden
	}
	if p.Generation != generation || p.State != "active" || !s.notificationIdentityAllowed(p, grant, user) {
		return nil, nil, rdad.ErrConflict
	}
	return p, grant, nil
}
