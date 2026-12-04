// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

// localRFCAdmission is injected by synthetic integration tests only. Callbacks
// must be local and bounded: they run while committing admission or dispatch.
type localRFCAdmission struct {
	selectInputs func(admission.Identity) (admission.Selection, error)
	check        admission.Check
	read         admission.Reader
}

func (l *localRFCAdmission) freeze(p *remoteProject, issue *github.ProjectIssue) error {
	if l.selectInputs == nil {
		return admission.ErrDenied
	}
	id := admission.Identity{Project: p.ID, Generation: p.Generation}
	selection, err := l.selectInputs(id)
	if err != nil {
		return err
	}
	selection.Identity, selection.IssueSHA256 = id, issue.SnapshotSHA256
	frozen, digest, err := admission.Freeze(selection)
	if err != nil {
		return err
	}
	p.RFC.Admission, p.RFC.AdmissionDigest = &frozen, digest
	return nil
}

func (l *localRFCAdmission) authorize(ctx context.Context, request *rfcRequest) bool {
	if l == nil || l.check == nil || request.Admission == nil || ctx.Err() != nil {
		return false
	}
	snapshot, digest, err := admission.Freeze(*request.Admission)
	if err != nil || digest != request.AdmissionDigest || snapshot.IssueSHA256 != request.SourceSHA ||
		snapshot.Identity != (admission.Identity{Project: request.ProjectID, Generation: request.Generation}) {
		return false
	}
	for _, doc := range snapshot.Originals {
		if l.check(ctx, snapshot.Identity, doc, snapshot.Preset, admission.ReadOriginal) != nil ||
			l.check(ctx, snapshot.Identity, doc, snapshot.Preset, admission.SendOriginal) != nil {
			return false
		}
	}
	return ctx.Err() == nil
}

func (l *localRFCAdmission) prepare(ctx context.Context, request *rfcRequest) (map[string][]byte, error) {
	if !l.authorize(ctx, request) {
		return nil, admission.ErrDenied
	}
	snapshot := request.Admission
	out := make(map[string][]byte, len(snapshot.Originals))
	for _, doc := range snapshot.Originals {
		raw, err := admission.PrepareOriginal(ctx, snapshot, request.AdmissionDigest, snapshot.Identity,
			doc.ID, snapshot.Preset.Route, l.check, l.read)
		if err != nil {
			return nil, err
		}
		out[doc.ID] = raw
	}
	return out, nil
}
