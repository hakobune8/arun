// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

// localRFCAdmission binds approved inputs to an RFC and rechecks access before use.
// Authority callbacks run while committing admission or dispatch and must be local.
type localRFCAdmission struct {
	review            func(string, admission.Identity, string, []admission.Original) bool
	required          func(admission.Identity) bool
	requireSearch     func(admission.Identity) bool
	selectInputs      func(admission.Identity) (admission.Selection, error)
	selectForActor    func(admission.Identity, string) (admission.Selection, error)
	check             admission.Check
	read              admission.Reader
	search            *admission.SearchFlow
	selectSearch      func(admission.Identity) admission.IndexConfig
	buildBeforeSearch bool
}

func (l *localRFCAdmission) applies(p *remoteProject) bool {
	return l != nil && (l.required == nil || l.required(admission.Identity{Project: p.ID, Generation: p.Generation}))
}

// servesContext excludes the legacy fixture and scopes that have not been
// loaded by the ordinary Controller for this project generation.
func (l *localRFCAdmission) servesContext(p *remoteProject, scope *rfcContextGrant) bool {
	return l != nil && l.required != nil && scope.Generation == p.Generation && l.applies(p)
}

// rfcIntakeBinding is written before a GitHub create. The Issue digest is
// attached to the same selection after the Issue has been read or recovered.
type rfcIntakeBinding struct {
	Selection    admission.Selection    `json:"selection"`
	SearchConfig *admission.IndexConfig `json:"searchConfig,omitempty"`
}

func (b *rfcIntakeBinding) validFor(p *remoteProject) bool {
	selection := &b.Selection
	if p.RFC == nil || p.RFC.State != "" || p.RFC.SourceOperation != p.Pending.OperationID ||
		selection.Identity != (admission.Identity{Project: p.ID, Generation: p.Generation}) ||
		selection.IssueSHA256 != "" || len(selection.Originals) == 0 {
		return false
	}
	_, err := admission.SelectionBindingDigest(selection)
	return err == nil
}

func (l *localRFCAdmission) bindIntake(p *remoteProject) (*rfcIntakeBinding, error) {
	id := admission.Identity{Project: p.ID, Generation: p.Generation}
	var selection admission.Selection
	var err error
	switch {
	case l.selectForActor != nil:
		selection, err = l.selectForActor(id, p.LinkedBy)
	case l.selectInputs != nil:
		selection, err = l.selectInputs(id)
	default:
		return nil, admission.ErrDenied
	}
	if err != nil {
		return nil, err
	}
	if l.required != nil && (selection.Identity != id || selection.IssueSHA256 != "" || len(selection.Originals) == 0) {
		return nil, admission.ErrInvalid
	}
	selection.Identity = id
	binding := &rfcIntakeBinding{Selection: selection}
	if l.selectSearch != nil && (l.requireSearch == nil || l.requireSearch(id)) {
		cfg := l.selectSearch(id)
		binding.SearchConfig = &cfg
	}
	return binding, nil
}

func (b *rfcIntakeBinding) freeze(p *remoteProject, issue *github.ProjectIssue) error {
	selection := b.Selection
	if selection.Identity != (admission.Identity{Project: p.ID, Generation: p.Generation}) {
		return admission.ErrDenied
	}
	selection.IssueSHA256 = issue.SnapshotSHA256
	frozen, digest, err := admission.Freeze(&selection)
	if err != nil {
		return err
	}
	p.RFC.SearchConfig = b.SearchConfig
	p.RFC.Admission, p.RFC.AdmissionDigest = &frozen, digest
	return nil
}

func (l *localRFCAdmission) authorize(ctx context.Context, request *rfcRequest) bool {
	if l == nil || l.check == nil || request.Admission == nil || ctx.Err() != nil {
		return false
	}
	snapshot, digest, err := admission.Freeze(request.Admission)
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

func (l *localRFCAdmission) prepare(ctx context.Context, request *rfcRequest, authorize func() error) (map[string][]byte, error) {
	if !l.authorize(ctx, request) {
		return nil, admission.ErrDenied
	}
	snapshot := request.Admission
	out := make(map[string][]byte, len(snapshot.Originals))
	for _, doc := range snapshot.Originals {
		if authorize() != nil {
			return nil, admission.ErrDenied
		}
		raw, err := admission.PrepareOriginal(ctx, snapshot, request.AdmissionDigest, snapshot.Identity,
			doc.ID, snapshot.Preset.Route, l.check, l.read)
		if err != nil {
			return nil, err
		}
		out[doc.ID] = raw
	}
	return out, nil
}

// A search selected at intake is required for this execution. Lookup uses only
// the admitted Issue body and the pinned configuration, with no direct fallback.
func (l *localRFCAdmission) prepareSearch(ctx context.Context, request *rfcRequest, authorize func() error) error {
	if l == nil || l.search == nil || request.SearchConfig == nil {
		return admission.ErrDenied
	}
	id := admission.Identity{Project: request.ProjectID, Generation: request.Generation}
	if l.buildBeforeSearch {
		if err := l.search.BuildAuthorized(ctx, request.Admission, request.AdmissionDigest, id, request.SearchConfig, authorize); err != nil {
			return err
		}
	}
	evidence, bodies, err := l.search.LookupAuthorized(ctx, request.Admission, request.AdmissionDigest, id,
		request.SearchConfig, request.ExecutionID, []byte(request.Issue.Body), authorize)
	if err != nil {
		return err
	}
	request.SearchEvidence = evidence
	request.Originals = make(map[string][]byte, len(bodies))
	for i := range evidence {
		request.Originals[evidence[i].Point.OriginalID] = bodies[i]
	}
	return nil
}

func (l *localRFCAdmission) authorizeSearch(ctx context.Context, request *rfcRequest) bool {
	if l == nil || l.check == nil || ctx.Err() != nil || request.SearchConfig == nil ||
		request.Admission == nil || len(request.SearchEvidence) == 0 {
		return false
	}
	s, digest, err := admission.Freeze(request.Admission)
	if err != nil || digest != request.AdmissionDigest || s.IssueSHA256 != request.SourceSHA ||
		s.Identity != (admission.Identity{Project: request.ProjectID, Generation: request.Generation}) {
		return false
	}
	for i := range request.SearchEvidence {
		doc, ok := rfcSearchOriginal(&s, digest, request.ExecutionID, request.SearchConfig, &request.SearchEvidence[i])
		if !ok || l.check(ctx, s.Identity, doc, s.Preset, admission.SearchOriginal) != nil ||
			l.check(ctx, s.Identity, doc, s.Preset, admission.ReadOriginal) != nil ||
			l.check(ctx, s.Identity, doc, s.Preset, admission.SendOriginal) != nil {
			return false
		}
	}
	return ctx.Err() == nil
}

func rfcSearchOriginal(s *admission.Selection, digest, execution string, index *admission.IndexConfig, e *admission.SearchEvidence) (admission.Original, bool) {
	if e.ExecutionID != execution || e.Point.Identity != s.Identity || e.Point.ChunkID == "" ||
		e.AdmissionDigest != digest || e.Index != *index || !e.Model.Equal(&s.Preset) {
		return admission.Original{}, false
	}
	for _, doc := range s.Originals {
		if doc.ID == e.Point.OriginalID && doc.Version == e.Point.Version &&
			doc.SHA256 == e.OriginalSHA256 && doc.Source == e.OriginalSource {
			return doc, true
		}
	}
	return admission.Original{}, false
}
