// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"sort"

	"github.com/hakobune8/arun/internal/rdad/admission"

	"github.com/hakobune8/arun/internal/rdad"
)

func (r *rfcRequest) modelInput() *rdad.RFCModelInput {
	return &rdad.RFCModelInput{ProjectID: r.ProjectID, Generation: r.Generation, Owner: r.Owner,
		SourceSHA256: r.SourceSHA, Title: r.Issue.Title, Body: r.Issue.Body}
}

func (r *rfcRequest) admittedModelInput(inspect bool) (*rdad.RFCModelInput, error) {
	input := r.modelInput()
	if r.Admission == nil && r.AdmissionDigest == "" && r.SearchConfig == nil {
		return input, nil
	}
	if r.Admission == nil {
		return nil, admission.ErrInvalid
	}
	fixed, digest, err := admission.Freeze(r.Admission)
	if err != nil || digest != r.AdmissionDigest || fixed.IssueSHA256 != r.SourceSHA ||
		fixed.Identity != (admission.Identity{Project: r.ProjectID, Generation: r.Generation}) {
		return nil, admission.ErrInvalid
	}
	wp := &rdad.RFCModelContext{AdmissionSHA256: digest, Endpoint: fixed.Preset.Route, Deployment: fixed.Preset.Deployment,
		LimitMicros: fixed.Preset.LimitMicros, Profile: fixed.Preset.Profile}
	wp.SelectionSHA256, err = admission.SelectionBindingDigest(&fixed)
	if err != nil {
		return nil, err
	}
	if r.SearchConfig != nil {
		wp.IndexSHA256 = r.SearchConfig.Digest()
	}
	input.WP02 = wp
	if inspect {
		return input, nil
	} // Never load originals or send when reconciling.
	selected := make(map[string]admission.Original, len(fixed.Originals))
	for _, o := range fixed.Originals {
		selected[o.ID] = o
	}
	if r.SearchConfig != nil && len(r.SearchEvidence) != len(r.Originals) {
		return nil, admission.ErrInvalid
	}
	reviewed := make(map[string]bool)
	for i := range r.SearchEvidence {
		e := &r.SearchEvidence[i]
		id := e.Point.OriginalID
		o, ok := selected[id]
		if !ok || reviewed[id] || r.SearchConfig == nil || *r.SearchConfig != e.Index || e.ExecutionID != r.ExecutionID ||
			e.AdmissionDigest != digest || e.Point.Identity != fixed.Identity || e.Point.Version != o.Version ||
			e.OriginalSource != o.Source || e.OriginalSHA256 != o.SHA256 || !e.Model.Equal(&fixed.Preset) {
			return nil, admission.ErrInvalid
		}
		reviewed[id] = true
	}
	if r.SearchConfig == nil && len(r.Originals) != len(fixed.Originals) {
		return nil, admission.ErrInvalid
	}
	for id, raw := range r.Originals {
		o, ok := selected[id]
		if !ok || (r.SearchConfig != nil && !reviewed[id]) {
			return nil, admission.ErrInvalid
		}
		wp.Originals = append(wp.Originals, rdad.RFCModelOriginal{ID: o.ID, Version: o.Version, Source: o.Source, SHA256: o.SHA256, Body: string(raw)})
	}
	if len(wp.Originals) == 0 {
		return nil, admission.ErrInvalid
	}
	sort.Slice(wp.Originals, func(i, j int) bool { return wp.Originals[i].ID < wp.Originals[j].ID })
	return input, nil
}

func (r *rfcRequest) modelResult(outcome rdad.RFCModelOutcome, err error, sending bool) (rfcResult, error) {
	result := rfcResult{ProjectID: r.ProjectID, Generation: r.Generation, ExecutionID: r.ExecutionID, SourceSHA: r.SourceSHA}
	if !outcome.Reserved {
		if !sending {
			return result, errors.New("no durable receipt for the RFC model execution")
		}
		result.UsedUnits = new(int64)
		result.Terminated = true
		result.NotSentReason = "runner_unavailable"
		if outcome.Status == "blocked" || outcome.Status == "blocked_by_overrun" || outcome.Status == "blocked_by_route" {
			result.NotSentReason = "budget_unavailable"
		}
		return result, nil
	}
	if !outcome.Determinate {
		if err == nil {
			err = errors.New("RFC model outcome could not be confirmed")
		}
		return result, err
	}
	units := int64(1)
	result.UsedUnits, result.Terminated = &units, true
	if outcome.Draft != nil {
		result.Draft = *outcome.Draft
	}
	return result, nil
}

//nolint:gocritic // The runner receives the frozen request by value.
func runModelRFC(ctx context.Context, request rfcRequest, receive func() error) (rfcResult, error) {
	return runBoundModelRFC(ctx, &request, receive, rdad.ModelGatewayRFC)
}

type rfcModelConnector func(context.Context, string, string, *rdad.RFCModelInput, func() error) (rdad.RFCModelOutcome, error)

func runBoundModelRFC(ctx context.Context, request *rfcRequest, receive func() error, gateway rfcModelConnector) (rfcResult, error) {
	input, err := request.admittedModelInput(false)
	if err != nil || request.ModelBudgetDirectory == "" {
		return request.modelResult(rdad.RFCModelOutcome{}, nil, true)
	}
	outcome, err := gateway(ctx, request.ModelBudgetDirectory, request.ExecutionID, input, receive)
	return request.modelResult(outcome, err, true)
}

//nolint:gocritic // The inspector receives the frozen request by value.
func inspectModelRFC(ctx context.Context, request rfcRequest) (rfcResult, error) {
	input, err := request.admittedModelInput(true)
	if err != nil {
		return request.modelResult(rdad.RFCModelOutcome{}, err, false)
	}
	outcome, err := rdad.InspectModelGatewayRFC(ctx, request.ModelBudgetDirectory, request.ExecutionID, input)
	return request.modelResult(outcome, err, false)
}
