// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"

	"github.com/hakobune8/arun/internal/rdad"
)

func (r *rfcRequest) modelInput() *rdad.RFCModelInput {
	return &rdad.RFCModelInput{ProjectID: r.ProjectID, Generation: r.Generation, Owner: r.Owner,
		SourceSHA256: r.SourceSHA, Title: r.Issue.Title, Body: r.Issue.Body}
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
	// These snapshots are exercised only by the local fixture until the
	// real model adapter can enforce the pinned route and budget contract.
	if request.Admission != nil || request.AdmissionDigest != "" || request.SearchConfig != nil {
		return request.modelResult(rdad.RFCModelOutcome{}, nil, true)
	}
	if request.ModelBudgetDirectory == "" {
		return request.modelResult(rdad.RFCModelOutcome{}, nil, true)
	}
	outcome, err := rdad.ModelGatewayRFC(ctx, request.ModelBudgetDirectory, request.ExecutionID, request.modelInput(), receive)
	return request.modelResult(outcome, err, true)
}

//nolint:gocritic // The inspector receives the frozen request by value.
func inspectModelRFC(ctx context.Context, request rfcRequest) (rfcResult, error) {
	if request.Admission != nil || request.AdmissionDigest != "" || request.SearchConfig != nil {
		return request.modelResult(rdad.RFCModelOutcome{}, nil, false)
	}
	outcome, err := rdad.InspectModelGatewayRFC(ctx, request.ModelBudgetDirectory, request.ExecutionID, request.modelInput())
	return request.modelResult(outcome, err, false)
}
