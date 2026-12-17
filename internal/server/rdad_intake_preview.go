// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

var errIntakeChanged = errors.New("the approved intake selection changed")

type intakeSelection struct {
	SchemaVersion int                  `json:"schemaVersion"`
	Bundle        admission.VersionRef `json:"bundle"`
	Preset        admission.VersionRef `json:"preset"`
	Digest        string               `json:"selectionDigest"`
}

func (s *intakeSelection) valid() bool {
	digest, err := hex.DecodeString(s.Digest)
	return s.SchemaVersion == 1 && validRFCVersion(s.Bundle) && validRFCVersion(s.Preset) && err == nil && len(digest) == 32
}

type intakeOriginalView struct {
	admission.VersionRef
	Source string `json:"source"`
}

type intakeChoiceView struct {
	intakeSelection
	Approval    string               `json:"approval"`
	Originals   []intakeOriginalView `json:"originals"`
	Destination string               `json:"destination"`
	Currency    string               `json:"currency"`
	LimitMicros int64                `json:"limitMicros"`
}

func intakeView(selection *admission.Selection) (intakeChoiceView, error) {
	digest, err := admission.SelectionBindingDigest(selection)
	if err != nil || !selection.Preset.Profile.Valid() {
		return intakeChoiceView{}, admission.ErrInvalid
	}
	choice := intakeChoiceView{
		intakeSelection: intakeSelection{
			SchemaVersion: 1,
			Bundle:        admission.VersionRef{ID: selection.BundleID, Version: selection.BundleVersion},
			Preset:        admission.VersionRef{ID: selection.Preset.ID, Version: selection.Preset.Version},
			Digest:        digest,
		},
		Approval: "approved", Destination: selection.Preset.Profile.GatewayID,
		Currency: selection.Preset.Profile.Currency, LimitMicros: selection.Preset.LimitMicros,
	}
	for _, doc := range selection.Originals {
		choice.Originals = append(choice.Originals, intakeOriginalView{admission.VersionRef{ID: doc.ID, Version: doc.Version}, doc.Source})
	}
	return choice, nil
}

func (s *Server) handleIntakePreview(w http.ResponseWriter, r *http.Request, user *authUser) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		rdadFailure(w, 405, "GET が必要です。")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	repo, repoErr := strconv.ParseInt(r.URL.Query().Get("repositoryId"), 10, 64)
	generation, genErr := strconv.ParseInt(r.URL.Query().Get("generation"), 10, 64)
	if repoErr != nil || genErr != nil || repo < 1 || generation < 1 {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	if user == nil {
		remoteFailure(w, rdad.ErrForbidden)
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), user.ExpiresAt)
	defer cancel()
	id, err := s.rfcContextProject(ctx, user, s.remoteID(repo), generation, admission.CatalogOwner)
	if err != nil {
		remoteFailure(w, err)
		return
	}
	p, grant, err := s.rfcContextProjectState(ctx, user.Login, id.Project, generation, admission.CatalogOwner)
	if err != nil || !s.notificationIdentityAllowed(p, grant, user) || p.RFC == nil || p.RFC.State != "" {
		remoteFailure(w, rdad.ErrForbidden)
		return
	}
	choices := []intakeChoiceView{}
	binding, err := s.rfcAdmission.bindIntake(p)
	if err == nil {
		view, err := intakeView(&binding.Selection)
		if err != nil {
			remoteFailure(w, err)
			return
		}
		choices = append(choices, view)
	} else if !errors.Is(err, admission.ErrDenied) {
		remoteFailure(w, err)
		return
	}
	if ctx.Err() != nil {
		remoteFailure(w, rdad.ErrForbidden)
		return
	}
	_ = json.NewEncoder(w).Encode(struct {
		SchemaVersion int                `json:"schemaVersion"`
		RepositoryID  int64              `json:"repositoryId"`
		Generation    int64              `json:"generation"`
		Choices       []intakeChoiceView `json:"choices"`
	}{1, repo, generation, choices})
}
