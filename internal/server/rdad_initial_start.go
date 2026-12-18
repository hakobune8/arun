// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

type initialStartRecord struct {
	Operation   string     `json:"operationId"`
	Plan        string     `json:"planVersion"`
	Phase       string     `json:"phase"`
	PhaseGrant  string     `json:"phaseGrantSha256"`
	Policy      string     `json:"policySha256"`
	Environment string     `json:"environment"`
	MaxBudget   int64      `json:"maxBudget"`
	Operations  []string   `json:"operations"`
	Actor       string     `json:"actor"`
	GitHubID    int64      `json:"githubId"`
	Expires     time.Time  `json:"expires"`
	ApprovedAt  time.Time  `json:"approvedAt"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
}

type initialStartView struct {
	Environment string     `json:"environment,omitempty"`
	MaxBudget   int64      `json:"maxBudget,omitempty"`
	Expires     *time.Time `json:"expires,omitempty"`
	CanStart    bool       `json:"canStart"`
	Actor       string     `json:"actor,omitempty"`
	ApprovedAt  *time.Time `json:"approvedAt,omitempty"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
}

func (r *initialStartRecord) view() *initialStartView {
	return &initialStartView{Environment: r.Environment, MaxBudget: r.MaxBudget, Actor: r.Actor, ApprovedAt: &r.ApprovedAt, StartedAt: r.StartedAt, Expires: &r.Expires}
}

func initialStartAvailable(g *initialPlanningGrant, plan string, user *authUser, now time.Time) *initialStartView {
	policy := g.Start
	if policy == nil || policy.PlanVersion != plan {
		return &initialStartView{}
	}
	expiry := minTime(g.Expires, policy.Expires)
	return &initialStartView{Environment: policy.Environment, MaxBudget: policy.MaxBudget, Expires: &expiry,
		CanStart: initialSameIdentity(g.Owner, user.GitHubID, user.Login) && now.Before(minTime(expiry, user.ExpiresAt))}
}

func (cat *projectCatalog) phaseSpec(id string) *projectSpec {
	for i := range cat.Projects {
		if cat.Projects[i].ID == id {
			return &cat.Projects[i]
		}
	}
	return nil
}

func (cat *projectCatalog) validateInitialPlanning() error {
	assigned := map[string]bool{}
	for _, g := range cat.RemoteRepositories {
		if g.Planning == nil {
			continue
		}
		plan := g.Planning
		phase := cat.phaseSpec(plan.Phase)
		if phase == nil || !phase.PlanningOnly || assigned[phase.ID] ||
			overlappingRoots([]string{plan.Drafts}, []string{phase.Config, cat.Directory, cat.path}) ||
			!slices.ContainsFunc(g.Actors, func(a string) bool { return strings.EqualFold(a, plan.Owner.Login) }) {
			return errors.New("initial planning must target a distinct planning-only phase and protected drafting directory")
		}
		assigned[phase.ID] = true
	}
	return nil
}

func initialConfigAuthorized(g *initialPlanningGrant, cfg *rdadConfig, actualDigest, expected string, now time.Time) bool {
	policy := g.Start
	if policy == nil || actualDigest != expected || cfg.StartKey != "" || cfg.CodexDirectory != "" ||
		cfg.ExecutionEnvironment != policy.Environment || cfg.Plan.Revoked || cfg.Plan.Validate() != nil || !now.Before(cfg.Plan.Expires) || !strings.EqualFold(cfg.Plan.Owner, g.Owner.Login) ||
		cfg.Plan.Budget < 1 || cfg.Plan.Budget > policy.MaxBudget || !slices.Contains(cfg.Plan.Operations, "build") {
		return false
	}
	for _, op := range cfg.Plan.Operations {
		if !slices.Contains(policy.Operations, op) {
			return false
		}
	}
	for i := range cfg.Plan.Packages {
		wp := &cfg.Plan.Packages[i]
		if slices.Contains(wp.Capabilities, "engine:codex") || slices.Contains(wp.Capabilities, "codex") {
			return false
		}
	}
	return true
}

func (s *Server) initialModelScopeMatches(p *remoteProject, g *remoteRepositoryGrant, plan *rdad.Plan) bool {
	scopeActive := g.RFCPreparation != nil && g.RFCPreparation.Context != nil && g.RFCPreparation.Context.Generation == p.Generation
	if plan.ModelScope != nil {
		want := admission.Identity{Project: p.ID, Generation: p.Generation}
		return scopeActive && s.rfcContext != nil && s.rfcAdmission.applies(p) && *plan.ModelScope == want
	}
	if scopeActive || p.RFC.Admission != nil && p.RFC.Admission.Preset.Profile != nil {
		for i := range plan.Packages {
			for j := range plan.Packages[i].Attempts {
				if len(plan.Packages[i].Attempts[j].ProposalPaths) != 0 {
					return false
				}
			}
		}
	}
	return true
}

var errUnsupportedNativeTarget = errors.New("unsupported Native target")

func (s *Server) authorizeInitialStart(p *remoteProject, g *remoteRepositoryGrant, state *initialPlanningState, plan *initialDraft,
	user *authUser, in *initialPlanningAction, now time.Time) (*initialPlanningView, error) {
	if !state.Contract.approved() || !state.Plan.approved() || in.RequestID != state.Plan.Request || in.Version != state.Plan.Version {
		return nil, rdad.ErrConflict
	}
	view := initialStartAvailable(g.Planning, state.Plan.Version, user, now)
	if !view.CanStart {
		return nil, rdad.ErrForbidden
	}
	previous := state.Start
	if previous != nil {
		if previous.GitHubID != user.GitHubID {
			return nil, rdad.ErrForbidden
		}
		if previous.StartedAt != nil {
			return s.planningView(p, g, user, now), nil
		}
		if _, err := s.activeInitialStart(p.RepositoryID, previous); err == nil {
			return s.planningView(p, g, user, now), nil
		}
		_, contractVersion := loadInitialDraft(g.Planning, initialContract, state.Subject, "")
		if contractVersion != state.Contract.Version {
			return nil, rdad.ErrConflict
		}
		var version string
		plan, version = loadInitialDraft(g.Planning, initialPlan, state.Subject, contractVersion)
		if version != previous.Plan || previous.Phase != g.Planning.Phase {
			return nil, rdad.ErrConflict
		}
	}
	if plan == nil || !now.Before(state.Plan.Expires) || !now.Before(state.Contract.Expires) {
		return nil, rdad.ErrConflict
	}
	spec := s.projects.phaseSpec(g.Planning.Phase)
	if spec == nil || !spec.PlanningOnly {
		return nil, rdad.ErrForbidden
	}
	used, err := s.findRemoteGeneration(func(project *remoteProject) bool { return project.LegacyProjectID == spec.ID })
	if err != nil {
		return nil, err
	}
	if used != nil && (previous == nil || used.ID != p.ID || used.Generation != p.Generation) {
		return nil, rdad.ErrConflict
	}
	if _, err := s.projects.registered(spec); !errors.Is(err, os.ErrNotExist) && (previous == nil || err != nil) {
		return nil, rdad.ErrConflict
	}
	config, digest, err := readRDADConfigSnapshot(spec.Config)
	if err != nil {
		return nil, err
	}
	binding := bindingFor(spec, &config)
	if !initialConfigAuthorized(g.Planning, &config, digest, plan.PhaseGrant, now) || !initialPlanMatches(plan, &config) ||
		!config.matchesNativeProject(p) || !s.initialModelScopeMatches(p, g, &config.Plan) ||
		overlappingRoots([]string{g.Planning.Drafts}, binding.roots()) || !initialPhaseUnopened(&config) {
		return nil, rdad.ErrConflict
	}
	if !config.Plan.SupportsNativeTargets() {
		return nil, errUnsupportedNativeTarget
	}
	if previous != nil {
		state.StartHistory = append(state.StartHistory, *previous)
	}
	state.Start = &initialStartRecord{Operation: "initial-" + notificationHash([]string{state.Contract.Request, in.RequestID})[:40],
		Plan: in.Version, Phase: spec.ID, PhaseGrant: plan.PhaseGrant, Policy: notificationHash(g.Planning),
		Actor: user.Login, GitHubID: user.GitHubID, ApprovedAt: now, Environment: g.Planning.Start.Environment,
		MaxBudget: g.Planning.Start.MaxBudget, Operations: slices.Clone(g.Planning.Start.Operations),
		Expires: minTime(minTime(minTime(*view.Expires, user.ExpiresAt), state.Plan.Expires), state.Contract.Expires)}
	p.LegacyProjectID = spec.ID
	grant := &rdad.InitialGrant{Phase: spec.ID, Plan: &config.Plan, Expires: state.Start.Expires}
	if config.Archive != nil {
		grant.EvidenceGeneration = config.Archive.Generation
	}
	if err := s.saveRemoteStart(p, grant); err != nil {
		return nil, err
	}
	return s.planningView(p, g, user, now), nil
}

func initialPhaseUnopened(cfg *rdadConfig) bool {
	_, err := os.Lstat(filepath.Join(cfg.Directory, "controller", "phase.json"))
	return errors.Is(err, os.ErrNotExist)
}

func (s *Server) currentPlanningGeneration(catalog *projectCatalog, repoID int64) (*remoteProject, *remoteRepositoryGrant, error) {
	record, err := s.readRemoteRecord(repoID)
	if err != nil {
		return nil, nil, err
	}
	p := &record.Generations[len(record.Generations)-1]
	grant, err := catalog.remoteGrant(p.LinkedBy, repoID)
	return p, grant, err
}

func (s *Server) driveInitialPlanning(ctx context.Context, repoID int64) error {
	s.remoteMu.Lock()
	catalog, err := s.currentRemoteCatalog()
	if err != nil {
		s.remoteMu.Unlock()
		return err
	}
	p, grant, err := s.currentPlanningGeneration(catalog, repoID)
	if err != nil {
		s.remoteMu.Unlock()
		return err
	}
	_, changed := p.reconcileInitialPlanning(grant, time.Now().UTC())
	if changed {
		err = s.saveRemoteProject(p)
	}
	s.remoteMu.Unlock()
	if err != nil || p.Planning == nil || p.Planning.Start == nil || p.Planning.Start.StartedAt != nil || p.State != "active" {
		return err
	}
	return s.driveInitialStart(ctx, repoID, p.Planning.Start)
}

// The same fence protects initial launch, the existing controller driver and
// unlink. The remote record commits authorization before the controller can
// persist its idempotent start operation.
func (s *Server) driveInitialStart(ctx context.Context, repoID int64, start *initialStartRecord) error {
	if s.isGitea() {
		cat, err := s.currentRemoteCatalog()
		if err != nil {
			return err
		}
		grant, err := cat.remoteGrant(start.Actor, repoID)
		if err != nil {
			return err
		}
		if _, _, err = s.giteaRepo(ctx, grant, start.Actor, start.GitHubID); err != nil {
			return err
		}
	}
	fence := s.legacyFence(start.Phase)
	fence.Lock()
	defer fence.Unlock()
	spec := s.projects.phaseSpec(start.Phase)
	if spec == nil || !spec.PlanningOnly {
		return rdad.ErrForbidden
	}
	binding, registered := s.projects.registered(spec)
	if errors.Is(registered, os.ErrNotExist) {
		if _, err := s.activeInitialStart(repoID, start); err != nil {
			return err
		}
		if err := s.registerProjectWithPlanning(ctx, spec, start.Expires, start); err != nil {
			return err
		}
		binding, registered = s.projects.registered(spec)
	}
	if registered != nil {
		return registered
	}
	phase := s.phaseServer(binding)
	current, err := phase.readPhaseConfig()
	if err != nil {
		return err
	}
	controller, err := phase.rdadController(current)
	if err != nil {
		return err
	}
	state, err := controller.Snapshot()
	if errors.Is(err, rdad.ErrNotStarted) {
		phase.initialExecutionCheck = func(currentDigest string) error {
			if currentDigest != start.PhaseGrant {
				return rdad.ErrForbidden
			}
			_, err := s.activeInitialStart(repoID, start)
			return err
		}
		current, err = phase.readPhaseConfig()
		if err != nil {
			return err
		}
		state, err = startRDAD(ctx, &current, controller, start.Operation)
	}
	if err != nil {
		return err
	}
	if _, ok := state.Operations[start.Operation]; !ok {
		return rdad.ErrConflict
	}
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	record, err := s.readRemoteRecord(repoID)
	if err != nil {
		return err
	}
	p := &record.Generations[len(record.Generations)-1]
	if p.LegacyProjectID != start.Phase || p.Planning == nil || p.Planning.Start == nil ||
		!reflect.DeepEqual(p.Planning.Start, start) || p.State != "active" {
		return rdad.ErrConflict
	}
	if p.Planning.Start.StartedAt == nil {
		now := time.Now().UTC()
		p.Planning.Start.StartedAt = &now
	}
	return s.writeRemoteRecord(repoID, record)
}

func (s *Server) activeInitialStart(repoID int64, start *initialStartRecord) (*remoteRepositoryGrant, error) {
	now := time.Now().UTC()
	if !now.Before(start.Expires) {
		return nil, rdad.ErrForbidden
	}
	catalog, err := s.currentRemoteCatalog()
	if err != nil {
		return nil, err
	}
	p, grant, err := s.currentPlanningGeneration(catalog, repoID)
	if err != nil {
		return nil, err
	}
	subject, eligible := p.planningSubject(grant)
	spec := catalog.phaseSpec(start.Phase)
	original := s.projects.phaseSpec(start.Phase)
	if !eligible || p.LegacyProjectID != start.Phase || p.Planning == nil || p.Planning.Subject != subject ||
		p.Planning.Start == nil || !reflect.DeepEqual(p.Planning.Start, start) || grant.Planning.Start == nil ||
		notificationHash(grant.Planning) != start.Policy ||
		spec == nil || original == nil || *spec != *original || !spec.PlanningOnly {
		return nil, rdad.ErrForbidden
	}
	_, contractVersion := loadInitialDraft(grant.Planning, initialContract, subject, "")
	draft, planVersion := loadInitialDraft(grant.Planning, initialPlan, subject, contractVersion)
	if contractVersion == "" || !p.Planning.Contract.approved() || p.Planning.Contract.Version != contractVersion || planVersion != start.Plan {
		return nil, rdad.ErrForbidden
	}
	config, digest, err := readRDADConfigSnapshot(spec.Config)
	if err != nil || !initialConfigAuthorized(grant.Planning, &config, digest, start.PhaseGrant, now) ||
		!config.Plan.SupportsNativeTargets() || !config.matchesNativeProject(p) || !s.initialModelScopeMatches(p, grant, &config.Plan) ||
		!initialPlanMatches(draft, &config) {
		return nil, rdad.ErrForbidden
	}
	return grant, nil
}

func (s *Server) runInitialPlanning(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var active sync.Map
	var workers sync.WaitGroup
	defer workers.Wait()
	for ctx.Err() == nil {
		if catalog, err := s.currentRemoteCatalog(); err == nil {
			for i := range catalog.RemoteRepositories {
				row := &catalog.RemoteRepositories[i]
				if row.Planning == nil {
					continue
				}
				if _, busy := active.LoadOrStore(row.RepositoryID, struct{}{}); busy {
					continue
				}
				workers.Add(1)
				go func(repoID int64) {
					defer workers.Done()
					defer active.Delete(repoID)
					err := s.driveInitialPlanning(ctx, repoID)
					if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, rdad.ErrForbidden) &&
						!errors.Is(err, rdad.ErrBusy) && ctx.Err() == nil {
						slog.Warn("initial phase planning held", "repository", repoID, "error", err)
					}
				}(row.RepositoryID)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) initialPhaseVisible(id string) bool {
	p, err := s.findRemoteGeneration(func(project *remoteProject) bool { return project.LegacyProjectID == id })
	return err == nil && p != nil && p.Planning != nil && p.Planning.Start != nil && p.Planning.Start.StartedAt != nil
}
