// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

type rfcOriginalInput struct {
	SchemaVersion int                    `json:"schemaVersion"`
	Generation    int64                  `json:"generation"`
	ID            string                 `json:"id"`
	Version       string                 `json:"version"`
	Source        string                 `json:"source,omitempty"`
	Body          string                 `json:"body,omitempty"`
	ExpiresAt     time.Time              `json:"expiresAt,omitempty"`
	Purposes      []admission.Permission `json:"purposes,omitempty"`
}

func (in *rfcOriginalInput) valid(action string) bool {
	if in.SchemaVersion != 1 || in.Generation < 1 || !remoteOperationID.MatchString(in.ID) || !remoteOperationID.MatchString(in.Version) {
		return false
	}
	switch action {
	case "register":
		return strings.TrimSpace(in.Source) != "" && in.Body != "" && !in.ExpiresAt.IsZero() && len(in.Purposes) != 0
	case "approve", "revoke":
		return in.Source == "" && in.Body == "" && in.ExpiresAt.IsZero() && len(in.Purposes) == 0
	default:
		return false
	}
}

func (s *Server) handleRFCOriginal(w http.ResponseWriter, r *http.Request, user *authUser, project, action string) {
	if user == nil {
		remoteFailure(w, rdad.ErrForbidden)
		return
	}
	var in rfcOriginalInput
	if rdadJSON(r, w, &in) != nil || !in.valid(action) {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), user.ExpiresAt)
	defer cancel()
	id, err := s.rfcContextProject(ctx, user.Login, project, in.Generation, admission.CatalogOperator)
	if err != nil {
		remoteFailure(w, err)
		return
	}
	ref, err := s.changeRFCOriginal(ctx, user.Login, id, action, &in)
	if err != nil {
		rfcContextFailure(w, ctx, err)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"id": ref.ID, "version": ref.Version, "sha256": ref.SHA256, "source": ref.Source})
}

func rfcContextFailure(w http.ResponseWriter, ctx context.Context, err error) {
	if errors.Is(err, admission.ErrInvalid) {
		err = rdad.ErrInvalid
	}
	if errors.Is(err, admission.ErrDenied) || ctx.Err() != nil {
		err = rdad.ErrForbidden
	}
	remoteFailure(w, err)
}

func (s *Server) rfcContextProject(ctx context.Context, actor, project string, generation int64, role admission.CatalogRole) (admission.Identity, error) {
	p, repo, err := s.rfcContextProjectState(ctx, actor, project, generation, role)
	if err != nil {
		return admission.Identity{}, err
	}
	verified, err := s.remoteGitHub().Repository(ctx, repo.InstallationID, p.RepositoryID, false)
	if err != nil || verified.ID != p.RepositoryID || ctx.Err() != nil {
		return admission.Identity{}, rdad.ErrForbidden
	}
	return admission.Identity{Project: p.ID, Generation: p.Generation}, nil
}

func (s *Server) rfcContextProjectState(ctx context.Context, actor, project string, generation int64, role admission.CatalogRole) (*remoteProject, *remoteRepositoryGrant, error) {
	if s.rfcContext == nil || ctx.Err() != nil {
		return nil, nil, rdad.ErrForbidden
	}
	repoID, err := remoteRepoID(project)
	if err != nil {
		return nil, nil, err
	}
	cat, err := s.currentRemoteCatalog()
	if err != nil {
		return nil, nil, err
	}
	repo, err := cat.remoteGrant(actor, repoID)
	if err != nil && role == admission.CatalogOperator {
		repo, err = cat.catalogOnlyRFCGrant(actor, repoID, generation)
	}
	if err != nil {
		return nil, nil, err
	}
	p, err := s.activeRemoteProject(repoID, generation)
	if err != nil {
		return nil, nil, err
	}
	if !s.rfcAdmission.applies(p) || repo.RFCPreparation == nil || repo.RFCPreparation.Context == nil {
		return nil, nil, rdad.ErrForbidden
	}
	operator := strings.EqualFold(repo.RFCPreparation.Context.Operator, actor)
	owner := strings.EqualFold(p.LinkedBy, actor)
	allowed := role == admission.CatalogOperator && operator && !owner || role == admission.CatalogOwner && owner && !operator
	if !allowed {
		return nil, nil, rdad.ErrForbidden
	}
	return p, repo, nil
}

func (s *Server) changeRFCOriginal(ctx context.Context, actor string, id admission.Identity, action string, in *rfcOriginalInput) (admission.Original, error) {
	cat := s.rfcContext.catalog
	if action != "register" {
		ref, err := cat.OriginalVersion(actor, id, in.ID, in.Version)
		if err != nil {
			return admission.Original{}, err
		}
		if ctx.Err() != nil {
			return admission.Original{}, rdad.ErrForbidden
		}
		if action == "approve" {
			return ref, cat.ApproveOriginal(actor, id, ref)
		}
		// Commit revocation and a scoped RFC decision under the same writer lock.
		s.remoteMu.Lock()
		defer s.remoteMu.Unlock()
		if ctx.Err() != nil {
			return admission.Original{}, rdad.ErrForbidden
		}
		return ref, cat.RevokeOriginal(actor, id, ref)
	}
	c := s.projects.RFCContext
	now := time.Now()
	if !in.ExpiresAt.After(now) || in.ExpiresAt.After(now.AddDate(0, 0, c.Originals.RetentionDays)) {
		return admission.Original{}, rdad.ErrInvalid
	}
	routes := make(map[admission.Permission]string, len(in.Purposes))
	for _, purpose := range in.Purposes {
		if routes[purpose] != "" {
			return admission.Original{}, rdad.ErrInvalid
		}
		switch purpose {
		case admission.ReadOriginal, admission.SearchOriginal, admission.SendOriginal:
			routes[purpose] = c.ResponsesEndpoint
		case admission.EmbedOriginal:
			routes[purpose] = c.Index.EmbedRoute
		default:
			return admission.Original{}, rdad.ErrInvalid
		}
	}
	body := []byte(in.Body)
	ref := admission.Original{ID: in.ID, Version: in.Version, Source: in.Source, SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	return ref, cat.RegisterStoredOriginal(ctx, actor, id, ref, body, in.ExpiresAt, routes)
}
