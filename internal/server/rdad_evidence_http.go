// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/evidence"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

func (s *Server) serveArchivedEvidence(w http.ResponseWriter, r *http.Request, c *rdad.Controller, cfg *rdadConfig, user *authUser, op string) {
	w.Header().Set("Cache-Control", "no-store")
	if cfg.Archive == nil || s.projectBinding == nil {
		rdadFailure(w, 404, "evidence unavailable")
		return
	}
	wp, id := r.URL.Query().Get("wp"), r.URL.Query().Get("manifest")
	outcome := "denied"
	logID := ""
	actor := sha256.Sum256([]byte(strings.ToLower(user.Login)))
	defer func() {
		slog.Info("archived evidence operation", "project", c.ProjectID, "generation", cfg.Archive.Generation, "actorHash", hex.EncodeToString(actor[:]), "evidence", logID, "operation", op, "outcome", outcome)
	}()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	authorize := func() (*rdad.State, error) {
		if op != "evidence" && !strings.EqualFold(user.Login, cfg.Archive.Operator) {
			return nil, rdad.ErrForbidden
		}
		return s.evidenceView(ctx, c, cfg, user, wp)
	}
	view, err := authorize()
	if err != nil {
		rdadFailure(w, 403, "evidence access unavailable")
		return
	}
	contract, result, err := recordedEvidence(cfg, view, wp, id)
	if err != nil {
		rdadFailure(w, 404, "evidence unavailable")
		return
	}
	archive := s.projectArchive(c, cfg, &verifylink.Client{Config: *cfg.IndependentVerifier})
	proof, err := archive.proof(contract, result.Manifest.Request, id)
	if err != nil {
		rdadFailure(w, 409, "evidence scope unavailable")
		return
	}
	outcome = "held"
	logID = proof.Subject.ID()
	backend, release, err := archive.open()
	if err != nil {
		rdadFailure(w, 503, "evidence installation unavailable")
		return
	}
	defer release()
	history, err := view.EvidenceHistory(wp, result)
	if err != nil {
		rdadFailure(w, 409, "reconcile decision history")
		return
	}
	recheck := func() error {
		fresh, err := authorize()
		if err != nil {
			return err
		}
		_, latest, err := recordedEvidence(cfg, fresh, wp, id)
		if err != nil {
			return err
		}
		h, err := fresh.EvidenceHistory(wp, latest)
		if err != nil || !reflect.DeepEqual(history, h) {
			return rdad.ErrConflict
		}
		return nil
	}
	if op == "evidence/delete" {
		if err := backend.DeleteOriginal(ctx, &proof, r.URL.Query().Get("version"), recheck); err != nil {
			rdadFailure(w, 409, "retain evidence: check active references, retention and legal hold")
			return
		}
		outcome = "removed"
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if op == "evidence/restore" {
		record, err := backend.Restore(ctx, &proof, recheck)
		if err != nil {
			rdadFailure(w, 409, "reconcile evidence versions, retention and approval history before retry")
			return
		}
		outcome = "restored"
		_ = json.NewEncoder(w).Encode(map[string]string{"id": proof.Subject.ID(), "sourceVersion": record.Original.Version, "restoredVersion": record.Current.Version})
		return
	}
	signed, record, err := backend.ReadRecord(ctx, &proof)
	if errors.Is(err, evidence.ErrExpired) {
		outcome = "expired"
		rdadFailure(w, 410, "retention expired; contact the evidence operator")
		return
	}
	if err != nil {
		rdadFailure(w, 409, "evidence unavailable; operator must reconcile the recorded version")
		return
	}
	if err = recheck(); err != nil {
		rdadFailure(w, 403, "evidence access unavailable")
		return
	}
	if kind := r.URL.Query().Get("kind"); kind != "" {
		name := r.URL.Query().Get("member")
		var digest string
		switch kind {
		case "condition":
			for _, row := range signed.Result.Manifest.Conditions {
				if row.ID == name {
					digest = row.ArtifactSHA256
					break
				}
			}
		case "output":
			for _, row := range signed.Result.Manifest.Outputs {
				if row.Path == name {
					digest = row.SHA256
					break
				}
			}
		}
		data, ok := signed.Files["blobs/"+digest]
		if !ok || digest == "" {
			rdadFailure(w, 404, "artifact unavailable")
			return
		}
		outcome = "preview"
		serveArtifactBytes(w, r, digest, data)
		return
	}
	if r.URL.Query().Get("download") == "1" {
		outcome = "download"
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="evidence.json"`)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Return the signed envelope, preserving its exact signature and encoding.
		_, _ = w.Write(signed.Raw)
		return
	}
	outcome = "read"
	_ = json.NewEncoder(w).Encode(map[string]any{"id": proof.Subject.ID(), "manifest": record.Manifest, "objectVersion": record.Current.Version, "retainUntil": record.Until, "verification": signed.Result, "decisions": history})
}
