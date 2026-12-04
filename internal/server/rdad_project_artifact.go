// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

// Gate membership supplies the artifact identity. The browser cannot select
// a repository path or an arbitrary blob from the evidence store.
func (s *Server) serveProjectArtifact(w http.ResponseWriter, r *http.Request, c *rdad.Controller, cfg *rdadConfig, user *authUser) {
	ctx := r.Context()
	view, err := c.View(ctx, user.Login)
	if err != nil {
		rdadStateResponse(w, nil, err)
		return
	}
	q := r.URL.Query()
	gate := view.Requests[q.Get("request")]
	if gate == nil {
		rdadFailure(w, 404, "review artifact unavailable")
		return
	}
	work := view.Work[gate.WP]
	if work != nil && work.RequestID == gate.ID && work.BlockedKind == rdad.SignedEvidenceHold {
		rdadFailure(w, 409, "verification evidence unavailable")
		return
	}
	idx := slices.IndexFunc(cfg.Plan.Packages, func(p rdad.Package) bool { return p.ID == gate.WP })
	if idx < 0 || !gate.MatchesCurrentWork(&cfg.Plan.Packages[idx], work) || gate.Target.ManifestSHA256 != q.Get("manifest") {
		rdadFailure(w, 409, "review target changed")
		return
	}
	digest := q.Get("digest")
	if !slices.ContainsFunc(gate.Target.Artifacts, func(a rdad.Artifact) bool { return a.SHA256 == digest }) {
		rdadFailure(w, 404, "review artifact unavailable")
		return
	}
	contract, _, req, ok := rdad.CurrentVerification(&cfg.Plan.Packages[idx], work)
	if !ok || c.CheckEvidence(ctx, contract, req, gate.Target.ManifestSHA256) != nil {
		rdadFailure(w, 409, "verification evidence unavailable")
		return
	}
	evidence := filepath.Join(cfg.Directory, "evidence")
	var data []byte
	if cfg.Archive != nil {
		w.Header().Set("Cache-Control", "no-store")
		data, err = s.archivedArtifact(ctx, c, cfg, user, contract, req, gate.Target.ManifestSHA256, digest, gate.WP)
	} else if cfg.IndependentVerifier != nil {
		client := verifylink.Client{Config: *cfg.IndependentVerifier, Store: filepath.Join(evidence, "independent")}
		data, err = client.ReadArtifact(contract, req, digest)
	} else {
		data, err = verify.ReadArtifact(evidence, digest)
	}
	if err != nil {
		rdadFailure(w, 409, "verification evidence unavailable")
		return
	}
	serveArtifactBytes(w, r, digest, data)
}

func serveArtifactBytes(w http.ResponseWriter, r *http.Request, digest string, data []byte) {
	q := r.URL.Query()
	imageType := reviewImageType(data)
	if q.Get("view") == "image" {
		if imageType == "" {
			rdadFailure(w, http.StatusUnsupportedMediaType, "image preview unavailable")
			return
		}
		w.Header().Set("Content-Type", imageType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		_, _ = w.Write(data)
		return
	}
	result := map[string]string{"digest": digest}
	switch {
	case imageType != "":
		result["format"] = "image"
	case len(data) > 64*1024:
		result["format"] = "large"
	case !utf8.Valid(data) || strings.ContainsFunc(string(data), func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r'
	}):
		result["format"] = "binary"
	default:
		result["format"], result["text"] = "text", string(data)
	}
	_ = json.NewEncoder(w).Encode(result)
}

// Identify previewable raster images from their bytes. Bound the decoded
// dimensions independently of the verifier's limit on stored bytes.
func reviewImageType(data []byte) string {
	mediaType := http.DetectContentType(data)
	var config image.Config
	var err error
	switch mediaType {
	case "image/png":
		config, err = png.DecodeConfig(bytes.NewReader(data))
	case "image/jpeg":
		config, err = jpeg.DecodeConfig(bytes.NewReader(data))
	default:
		return ""
	}
	const maxPixels = 32 * 1024 * 1024
	if err != nil || config.Width <= 0 || config.Height <= 0 || config.Width > maxPixels/config.Height {
		return ""
	}
	return mediaType
}
