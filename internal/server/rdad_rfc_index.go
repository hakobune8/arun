// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

func (s *Server) handleRFCIndexRebuild(w http.ResponseWriter, r *http.Request, user *authUser, project string) {
	var in struct {
		SchemaVersion int    `json:"schemaVersion"`
		Generation    int64  `json:"generation"`
		ExecutionID   string `json:"executionId"`
	}
	if rdadJSON(r, w, &in) != nil || in.SchemaVersion != 1 || in.Generation < 1 || !remoteOperationID.MatchString(in.ExecutionID) {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), user.ExpiresAt)
	defer cancel()
	id, err := s.rfcContextProject(ctx, user, project, in.Generation, admission.CatalogOperator)
	if err != nil {
		remoteFailure(w, err)
		return
	}
	load := func() (*remoteRFC, error) {
		p, repo, err := s.rfcContextProjectState(ctx, user.Login, project, in.Generation, admission.CatalogOperator)
		if err != nil {
			return nil, err
		}
		k := p.RFC
		if k == nil || k.ExecutionID != in.ExecutionID || k.InstallationID != repo.InstallationID ||
			k.SearchConfig == nil || *k.SearchConfig != s.projects.RFCContext.Index || k.Admission == nil ||
			k.Admission.Preset.Profile == nil || k.Version == "" || k.ProvenanceSHA256 == "" {
			return nil, rdad.ErrConflict
		}
		check, cancel := context.WithTimeout(ctx, rfcHostCheckTimeout)
		defer cancel()
		current, err := s.repositoryForActor(check, repo, false, user.Login, user.GitHubID)
		if err != nil || current.ID != p.RepositoryID || check.Err() != nil {
			return nil, rdad.ErrForbidden
		}
		return k, nil
	}
	k, err := load()
	if err != nil {
		remoteFailure(w, err)
		return
	}
	proof, _ := k.provenance(id)
	if proof == nil || proof.digest() != k.ProvenanceSHA256 || rfcDraftVersion(k.ExecutionID, k.Draft) != k.Version {
		remoteFailure(w, rdad.ErrConflict)
		return
	}
	flow := *s.rfcContext.admission.search
	flow.EmbedScoped = s.rfcContext.embedding.ReplayOriginal
	if err := flow.BuildAuthorized(ctx, k.Admission, k.AdmissionDigest, id, k.SearchConfig, func() error {
		current, err := load()
		if err != nil || current.ProvenanceSHA256 != k.ProvenanceSHA256 || current.Version != k.Version {
			return admission.ErrDenied
		}
		return nil
	}); err != nil {
		rfcContextFailure(w, ctx, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
