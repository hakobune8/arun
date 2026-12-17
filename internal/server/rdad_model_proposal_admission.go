// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"os"
	"reflect"
	"strings"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

// AuthorizeModelProposal uses the same protected registry as the Web
// Controller. The gateway calls it only for a new scoped model send.
func AuthorizeModelProposal(ctx context.Context, request *rdad.ModelProposalAdmission) error {
	catalog, err := readProjectCatalog(strings.TrimSpace(os.Getenv("ARUN_RDAD_PROJECTS")))
	if err != nil {
		return rdad.ErrForbidden
	}
	s := &Server{projects: catalog}
	return s.authorizeModelProposal(ctx, request)
}

func (s *Server) authorizeModelProposal(ctx context.Context, request *rdad.ModelProposalAdmission) error {
	repoID, err := s.remoteRepoID(request.Scope.Project)
	if err != nil || ctx.Err() != nil {
		return rdad.ErrForbidden
	}
	before, grant, err := s.currentModelProposalTarget(repoID, request)
	if err != nil {
		return err
	}
	owner := grant.Planning.Owner
	check, cancel := context.WithTimeout(ctx, rfcHostCheckTimeout)
	defer cancel()
	var repo github.ProjectRepository
	if s.isGitea() {
		repo, _, err = s.giteaRepo(check, grant, owner.Login, owner.UserID)
		if err == nil {
			_, _, err = s.giteaRepo(check, grant, grant.RFCPreparation.Context.Operator, 0)
		}
	} else {
		repo, err = s.remoteGitHub().RepositoryForActors(check, grant.InstallationID, repoID, false,
			github.ProjectActor{Login: owner.Login, ID: owner.UserID},
			github.ProjectActor{Login: grant.RFCPreparation.Context.Operator})
	}
	if err != nil || repo.ID != repoID || check.Err() != nil {
		return rdad.ErrForbidden
	}
	after, currentGrant, err := s.currentModelProposalTarget(repoID, request)
	if err != nil || *before.RFCContext != *after.RFCContext || !reflect.DeepEqual(grant, currentGrant) {
		return rdad.ErrForbidden
	}
	if err := admission.CheckStoredPreset(after.RFCContext.CatalogDirectory, request.Scope, request.Preset); err != nil {
		return rdad.ErrForbidden
	}
	return ctx.Err()
}

func (s *Server) currentModelProposalTarget(repoID int64, request *rdad.ModelProposalAdmission) (*projectCatalog, *remoteRepositoryGrant, error) {
	catalog, err := s.currentRemoteCatalog()
	if err != nil || catalog.RFCContext == nil {
		return nil, nil, rdad.ErrForbidden
	}
	p, grant, err := s.currentPlanningGeneration(catalog, repoID)
	if err != nil || p.Generation != request.Scope.Generation || p.LegacyProjectID != request.PhaseID || grant.RFCPreparation == nil ||
		grant.RFCPreparation.Context == nil || p.Planning == nil || p.Planning.Start == nil || p.Planning.Start.StartedAt == nil {
		return nil, nil, rdad.ErrForbidden
	}
	subject, eligible := p.planningSubject(grant)
	scope := grant.RFCPreparation.Context
	if !eligible || p.Planning.Subject != subject || p.Planning.Start.Phase != request.PhaseID || scope.Generation != p.Generation ||
		strings.EqualFold(p.LinkedBy, scope.Operator) || !catalog.canOperateRFCCatalog(grant) ||
		!catalog.RFCContext.allowsPreset(scope.DataClass, request.Preset) {
		return nil, nil, rdad.ErrForbidden
	}
	spec := catalog.phaseSpec(request.PhaseID)
	if spec == nil || !spec.PlanningOnly || spec.Config != request.PhaseGrant {
		return nil, nil, rdad.ErrForbidden
	}
	binding, err := catalog.registered(spec)
	if err != nil || binding.Config != request.PhaseGrant || binding.State != request.StateDir {
		return nil, nil, rdad.ErrForbidden
	}
	return catalog, grant, nil
}
