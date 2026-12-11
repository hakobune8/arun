// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/x509"
	"errors"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

type v02LocalProject struct {
	Identity        admission.Identity
	Owner, Operator string
	QueryAllowed    bool
}

// v02LocalProfile is an input to the isolated boot path. There is deliberately
// no CLI/env switch that attaches it to the normal GitHub client.
type v02LocalProfile struct {
	Mode                                       string
	CatalogDirectory, EmbeddingLedgerDirectory string
	QdrantOrigin, QdrantCollection, QdrantKey  string
	GenerationEndpoint, EmbeddingKey           string
	Index                                      admission.IndexConfig
	EmbeddingBudget                            admission.EmbedPolicy
	Projects                                   []v02LocalProject
	generation                                 map[admission.Identity]v02GenerationRoute
}

type v02LocalRuntime struct {
	admission *localRFCAdmission
	catalog   *admission.Catalog
	embedding *admission.EmbedGate
	runner    rfcRunner
}

func (v *v02LocalRuntime) close() error { return errors.Join(v.embedding.Close(), v.catalog.Close()) }

func openV02LocalRuntime(p *v02LocalProfile, roots *x509.CertPool, now func() time.Time) (*v02LocalRuntime, error) {
	if p.Mode != "v02-loopback-only" || roots == nil || now == nil || len(p.Projects) != 2 ||
		p.CatalogDirectory == p.EmbeddingLedgerDirectory || !now().Before(p.EmbeddingBudget.Expires) {
		return nil, admission.ErrDenied
	}
	if _, err := admission.LoopbackEndpoint(p.QdrantOrigin, ""); err != nil {
		return nil, err
	}
	if _, err := admission.LoopbackEndpoint(p.GenerationEndpoint, "/v1/responses"); err != nil {
		return nil, err
	}
	projects := make(map[admission.Identity]v02LocalProject)
	seen := make(map[string]bool)
	for _, scope := range p.Projects {
		if scope.Identity.Project == "" || scope.Identity.Generation < 1 || scope.Owner == "" || scope.Operator == "" ||
			scope.Owner == scope.Operator || seen[scope.Identity.Project] {
			return nil, admission.ErrDenied
		}
		seen[scope.Identity.Project] = true
		projects[scope.Identity] = scope
	}
	roots = roots.Clone()
	index, err := admission.NewQdrantIndex(p.QdrantOrigin, p.QdrantCollection, p.QdrantKey, &p.Index, roots)
	if err != nil {
		return nil, err
	}
	dispatch, err := admission.NewLoopbackEmbedding(p.Index.EmbedRoute, p.Index.EmbedDeployment, p.EmbeddingKey, roots)
	if err != nil {
		return nil, err
	}
	active := func(id admission.Identity) bool {
		_, ok := projects[id]
		return ok && now().Before(p.EmbeddingBudget.Expires)
	}
	presetAllowed := func(id admission.Identity, preset admission.Preset) bool {
		if p.generation == nil {
			return preset.Route == p.GenerationEndpoint
		}
		route, ok := p.generation[id]
		return ok && preset.Equal(&route.Preset)
	}
	cat, err := admission.OpenCatalog(p.CatalogDirectory, func(actor string, id admission.Identity, role admission.CatalogRole) bool {
		scope := projects[id]
		return active(id) && (((role == admission.CatalogOwner || role == admission.CatalogReviewRFC) && actor == scope.Owner) ||
			(role == admission.CatalogOperator && actor == scope.Operator))
	}, now)
	if err != nil {
		return nil, err
	}
	embed, err := admission.OpenEmbedGate(p.EmbeddingLedgerDirectory, &p.EmbeddingBudget, dispatch, now)
	if err != nil {
		_ = cat.Close()
		return nil, err
	}
	check := func(ctx context.Context, id admission.Identity, o admission.Original, s admission.Preset, perm admission.Permission) error {
		if ctx.Err() != nil || !active(id) {
			return admission.ErrDenied
		}
		switch perm {
		case admission.EmbedQuery:
			if o != (admission.Original{}) || !projects[id].QueryAllowed || s.Route != p.Index.EmbedRoute || s.Deployment != p.Index.EmbedDeployment {
				return admission.ErrDenied
			}
			return nil
		case admission.EmbedOriginal:
			if s.Route != p.Index.EmbedRoute || s.Deployment != p.Index.EmbedDeployment {
				return admission.ErrDenied
			}
		default:
			if !presetAllowed(id, s) {
				return admission.ErrDenied
			}
		}
		return cat.Check(ctx, id, o, s, perm)
	}
	adapter := &localRFCAdmission{
		review: cat.CanReviewOriginals,
		selectForActor: func(id admission.Identity, actor string) (admission.Selection, error) {
			choice, err := cat.Candidate(actor, id)
			if err != nil || !presetAllowed(id, choice.Preset) {
				return admission.Selection{}, admission.ErrDenied
			}
			return choice, nil
		},
		check: check, read: cat.Read,
		selectSearch: func(admission.Identity) admission.IndexConfig { return p.Index },
		search:       &admission.SearchFlow{Check: check, Read: cat.Read, EmbedScoped: embed.Execute, Index: index},
	}
	return &v02LocalRuntime{admission: adapter, catalog: cat, embedding: embed, runner: func(ctx context.Context, request rfcRequest, receive func() error) (rfcResult, error) {
		id := admission.Identity{Project: request.ProjectID, Generation: request.Generation}
		if !active(id) || request.Admission == nil || !presetAllowed(id, request.Admission.Preset) || request.SearchConfig == nil ||
			*request.SearchConfig != p.Index {
			return request.modelResult(rdad.RFCModelOutcome{}, nil, true)
		}
		route, bounded := p.generation[id]
		if bounded && request.ModelBudgetDirectory != route.BudgetDirectory {
			return request.modelResult(rdad.RFCModelOutcome{}, nil, true)
		}
		return runBoundModelRFC(ctx, &request, receive, func(ctx context.Context, directory, execution string, input *rdad.RFCModelInput, authorize func() error) (rdad.RFCModelOutcome, error) {
			if bounded {
				input.Limits = &rdad.RFCModelLimits{Model: route.Model, Currency: p.EmbeddingBudget.Currency,
					Expires: p.EmbeddingBudget.Expires, Calls: route.Calls}
			}
			return rdad.ModelGatewayRFCWithTLSRoots(ctx, directory, execution, input, authorize, roots)
		})
	}}, nil
}
