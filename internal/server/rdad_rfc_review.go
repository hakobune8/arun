// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

// The browser receives the historical identity of the submitted inputs. Raw
// originals, provider credentials and object-store addresses stay server-side.
type rfcDraftProvenance struct {
	SHA256          string                `json:"sha256,omitempty"`
	ExecutionID     string                `json:"executionId"`
	IssueSHA256     string                `json:"issueSha256"`
	AdmissionSHA256 string                `json:"admissionSha256"`
	Bundle          admission.VersionRef  `json:"bundle"`
	Preset          admission.VersionRef  `json:"preset"`
	GatewayID       string                `json:"gatewayId"`
	Deployment      string                `json:"deployment"`
	ModelVersion    string                `json:"modelVersion"`
	IndexVersion    string                `json:"indexVersion,omitempty"`
	SearchVersion   string                `json:"searchVersion,omitempty"`
	IndexSHA256     string                `json:"indexSha256,omitempty"`
	Originals       []rfcOriginalEvidence `json:"originals"`
}

func (p *rfcDraftProvenance) digest() string {
	snapshot := *p
	snapshot.SHA256 = ""
	data, _ := json.Marshal(&snapshot) // This projection contains only strings and slices of string records.
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type rfcOriginalEvidence struct {
	ID           string `json:"id"`
	Version      string `json:"version"`
	Source       string `json:"source"`
	SHA256       string `json:"sha256"`
	ChunkID      string `json:"chunkId,omitempty"`
	SearchSHA256 string `json:"searchSha256,omitempty"`
}

func (k *remoteRFC) accountingStatus(ctx context.Context) string {
	if ctx.Err() != nil || k.ModelBudgetDirectory == "" {
		return "unavailable"
	}
	result, err := rdad.ModelGatewayRFCAccounting(ctx, k.ModelBudgetDirectory, k.ExecutionID, "")
	if err != nil {
		return "unavailable"
	}
	switch result.Accounting {
	case "actual_cost_unknown", "usage_incomplete", "reconciled":
		return result.Accounting
	default:
		return "unavailable"
	}
}

func (s *Server) requiresRFCReview(k *remoteRFC) bool {
	// Only the older local fixture supplies an admission without a review
	// provider. A stored admission cannot acquire ordinary approval by being
	// loaded without its original verification context.
	return k.Admission != nil && (k.Admission.Preset.Profile != nil || s.rfcAdmission == nil || s.rfcContext != nil)
}

func (s *Server) reviewRFC(k *remoteRFC, actor string, id admission.Identity) (*rfcDraftProvenance, bool) {
	if !s.requiresRFCReview(k) {
		return nil, true
	}
	if s.rfcAdmission == nil || s.rfcAdmission.review == nil || k.Admission.Preset.Profile == nil ||
		k.ProvenanceSHA256 == "" || k.Version == "" ||
		k.Version != rfcDraftVersion(k.ExecutionID, k.Draft) {
		return nil, false
	}
	proof, used := k.provenance(id)
	if proof == nil || k.ProvenanceSHA256 != proof.digest() ||
		!s.rfcAdmission.review(actor, id, k.Admission.Preset.Route, used) {
		return nil, false
	}
	proof.SHA256 = k.ProvenanceSHA256
	return proof, true
}

func (k *remoteRFC) provenance(id admission.Identity) (*rfcDraftProvenance, []admission.Original) {
	if k.ExecutionID == "" || k.ExecutionID != k.executionTarget() {
		return nil, nil
	}
	selection, digest, err := admission.Freeze(k.Admission)
	if err != nil || digest != k.AdmissionDigest || selection.Identity != id || selection.IssueSHA256 != k.SourceSHA {
		return nil, nil
	}
	proof := &rfcDraftProvenance{ExecutionID: k.ExecutionID, IssueSHA256: k.SourceSHA, AdmissionSHA256: digest,
		Bundle:    admission.VersionRef{ID: selection.BundleID, Version: selection.BundleVersion},
		Preset:    admission.VersionRef{ID: selection.Preset.ID, Version: selection.Preset.Version},
		GatewayID: selection.Preset.Profile.GatewayID, Deployment: selection.Preset.Deployment, ModelVersion: selection.Preset.Profile.ModelVersion}
	used, ok := k.collectRFCProvenance(&selection, proof)
	if !ok {
		return nil, nil
	}
	return proof, used
}

func (k *remoteRFC) collectRFCProvenance(selection *admission.Selection, proof *rfcDraftProvenance) ([]admission.Original, bool) {
	if k.SearchConfig == nil {
		for _, doc := range selection.Originals {
			proof.Originals = append(proof.Originals, rfcOriginalEvidence{ID: doc.ID, Version: doc.Version, Source: doc.Source, SHA256: doc.SHA256})
		}
		return selection.Originals, true
	}
	index := k.SearchConfig
	proof.IndexVersion, proof.SearchVersion, proof.IndexSHA256 = index.Revision, index.SearchVersion, index.Digest()
	var used []admission.Original
	seen := make(map[string]bool)
	for i := range k.SearchEvidence {
		hit := &k.SearchEvidence[i]
		if hit.ExecutionID != k.ExecutionID {
			continue // Prior attempts remain in the record, keyed by execution.
		}
		doc, ok := rfcSearchOriginal(selection, proof.AdmissionSHA256, proof.ExecutionID, index, hit)
		if !ok || seen[doc.ID] {
			return nil, false
		}
		seen[doc.ID] = true
		used = append(used, doc)
		proof.Originals = append(proof.Originals, rfcOriginalEvidence{ID: doc.ID, Version: doc.Version, Source: doc.Source,
			SHA256: doc.SHA256, ChunkID: hit.Point.ChunkID, SearchSHA256: hit.Digest()})
	}
	return used, len(used) > 0 && len(used) <= index.Limit
}
