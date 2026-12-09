// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

type rfcPresetInput struct {
	SchemaVersion int                     `json:"schemaVersion"`
	Generation    int64                   `json:"generation"`
	ID            string                  `json:"id"`
	Version       string                  `json:"version"`
	Deployment    string                  `json:"deployment,omitempty"`
	LimitMicros   int64                   `json:"limitMicros,omitempty"`
	Profile       *admission.ModelProfile `json:"profile,omitempty"`
}

func (in *rfcPresetInput) valid(action string) bool {
	if in.SchemaVersion != 1 || in.Generation < 1 || !validRFCVersion(admission.VersionRef{ID: in.ID, Version: in.Version}) {
		return false
	}
	switch action {
	case "issue":
		return in.Deployment != "" && in.LimitMicros > 0 && in.Profile.Valid()
	case "revoke":
		return in.Deployment == "" && in.LimitMicros == 0 && in.Profile == nil
	default:
		return false
	}
}

func (s *Server) handleRFCPreset(w http.ResponseWriter, r *http.Request, user *authUser, project, action string) {
	if user == nil {
		remoteFailure(w, rdad.ErrForbidden)
		return
	}
	var in rfcPresetInput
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
	if action == "issue" {
		preset := admission.Preset{ID: in.ID, Version: in.Version, Deployment: in.Deployment, LimitMicros: in.LimitMicros,
			Route: s.projects.RFCContext.ResponsesEndpoint, Profile: in.Profile}
		if !s.rfcContext.presetAllowed(id, preset) {
			remoteFailure(w, rdad.ErrForbidden)
			return
		}
		err = s.rfcContext.catalog.IssuePreset(user.Login, id, &preset)
	} else {
		err = s.rfcContext.catalog.RevokePresetVersion(user.Login, id, admission.VersionRef{ID: in.ID, Version: in.Version})
	}
	if err != nil {
		rfcContextFailure(w, ctx, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type rfcBundleInput struct {
	SchemaVersion int                    `json:"schemaVersion"`
	Generation    int64                  `json:"generation"`
	Bundle        admission.VersionRef   `json:"bundle"`
	Preset        *admission.VersionRef  `json:"preset,omitempty"`
	Originals     []admission.VersionRef `json:"originals,omitempty"`
	Approve       *bool                  `json:"approve,omitempty"`
}

func validRFCVersion(ref admission.VersionRef) bool {
	return remoteOperationID.MatchString(ref.ID) && remoteOperationID.MatchString(ref.Version)
}

func (in *rfcBundleInput) valid(action string) bool {
	if in.SchemaVersion != 1 || in.Generation < 1 || !validRFCVersion(in.Bundle) {
		return false
	}
	switch action {
	case "request":
		if in.Approve != nil || in.Preset == nil || !validRFCVersion(*in.Preset) || len(in.Originals) == 0 || len(in.Originals) > 128 {
			return false
		}
		for _, doc := range in.Originals {
			if !validRFCVersion(doc) {
				return false
			}
		}
		return true
	case "resolve":
		return in.Approve != nil && in.Preset == nil && len(in.Originals) == 0
	default:
		return false
	}
}

func (s *Server) handleRFCBundle(w http.ResponseWriter, r *http.Request, user *authUser, project, action string) {
	if user == nil {
		remoteFailure(w, rdad.ErrForbidden)
		return
	}
	var in rfcBundleInput
	if rdadJSON(r, w, &in) != nil || !in.valid(action) {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	role := admission.CatalogOperator
	if action == "request" {
		role = admission.CatalogOwner
	}
	ctx, cancel := context.WithDeadline(r.Context(), user.ExpiresAt)
	defer cancel()
	id, err := s.rfcContextProject(ctx, user.Login, project, in.Generation, role)
	if err != nil {
		remoteFailure(w, err)
		return
	}
	if action == "request" {
		err = s.rfcContext.catalog.RequestVersions(user.Login, id, in.Bundle, *in.Preset, in.Originals)
	} else {
		err = s.rfcContext.catalog.Resolve(user.Login, id, in.Bundle.ID, in.Bundle.Version, *in.Approve)
	}
	if err != nil {
		rfcContextFailure(w, ctx, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
