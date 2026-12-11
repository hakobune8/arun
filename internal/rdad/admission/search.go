// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"encoding/json"
)

const (
	SearchOriginal Permission = "search_original"
	EmbedOriginal  Permission = "embed_original"
	EmbedQuery     Permission = "embed_query"
)

// PointRef contains only the metadata allowed in an index result.
type PointRef struct {
	Identity                     Identity
	OriginalID, Version, ChunkID string
}

type IndexConfig struct {
	Environment, Revision, Chunking, EmbedDeployment, SearchVersion, EmbedRoute string
	Dimensions, Limit                                                           int
}

func (c *IndexConfig) Digest() string {
	raw, _ := json.Marshal(c)
	return hash(raw)
}

func (c *IndexConfig) valid() bool {
	return c.Environment != "" && c.Revision != "" && c.Chunking == "whole-v1" &&
		c.EmbedDeployment != "" && c.SearchVersion != "" && c.EmbedRoute != "" &&
		c.Dimensions > 0 && c.Limit > 0
}

type Embed func(context.Context, string, []byte) ([]float64, error)

// EmbedRequest binds an embedding to exactly one admitted use. Build uses an
// empty execution identity (its frozen input is the unique work item).
type EmbedRequest struct {
	Identity                     Identity
	Purpose                      Permission
	Original                     Original
	AdmissionDigest, ExecutionID string
	Index                        IndexConfig
	Input                        []byte
}
type ScopedEmbed func(context.Context, *EmbedRequest, func() error) ([]float64, error)

// SearchIndex supplies untrusted metadata; neither its results nor its filters
// constitute permission to retrieve or send an original.
type SearchIndex interface {
	Upsert(context.Context, *IndexConfig, PointRef, []float64) error
	Search(context.Context, *IndexConfig, []PointRef, []float64) ([]PointRef, error)
}

type SearchEvidence struct {
	ExecutionID, AdmissionDigest, OriginalSHA256, OriginalSource string
	Index                                                        IndexConfig
	Point                                                        PointRef
	Model                                                        Preset
}

func (e *SearchEvidence) Digest() string {
	raw, _ := json.Marshal(e)
	return hash(raw)
}

type SearchFlow struct {
	Check         Check
	Read          Reader
	Embed         Embed
	EmbedScoped   ScopedEmbed
	Index         SearchIndex
	ValidateIndex func(context.Context, *IndexConfig) error
}

func (f *SearchFlow) embed(ctx context.Context, r *EmbedRequest, authorize func() error) ([]float64, error) {
	if f.EmbedScoped != nil {
		return f.EmbedScoped(ctx, r, authorize)
	}
	return f.Embed(ctx, r.Index.EmbedRoute, r.Input)
}

func point(id Identity, d Original) PointRef {
	// Whole-document chunks are sufficient for the local synthetic fixture.
	return PointRef{Identity: id, OriginalID: d.ID, Version: d.Version, ChunkID: "whole:0"}
}

func (f *SearchFlow) inputs(accepted *Selection, digest string, id Identity, cfg *IndexConfig) (Selection, error) {
	if accepted == nil || f.Check == nil || f.Read == nil || (f.Embed == nil) == (f.EmbedScoped == nil) || f.Index == nil || !cfg.valid() {
		return Selection{}, ErrInvalid
	}
	s, got, err := Freeze(accepted)
	if err != nil || got != digest || s.Identity != id {
		return Selection{}, ErrInvalid
	}
	return s, nil
}

func embeddingPreset(c *IndexConfig) Preset {
	return Preset{Route: c.EmbedRoute, Deployment: c.EmbedDeployment}
}

// Build reconstructs the index from the admitted originals without mutating
// earlier search evidence. It authorizes both reading and actual embedding.
func (f *SearchFlow) Build(ctx context.Context, accepted *Selection, digest string, id Identity, cfg *IndexConfig) error {
	return f.BuildAuthorized(ctx, accepted, digest, id, cfg, func() error { return nil })
}

func (f *SearchFlow) BuildAuthorized(ctx context.Context, accepted *Selection, digest string, id Identity, cfg *IndexConfig, authorize func() error) error {
	if authorize == nil {
		return ErrInvalid
	}
	s, err := f.inputs(accepted, digest, id, cfg)
	if err != nil {
		return err
	}
	for i, d := range s.Originals {
		embedding := embeddingPreset(cfg)
		if ctx.Err() != nil || authorize() != nil || f.Check(ctx, id, d, s.Preset, ReadOriginal) != nil ||
			f.Check(ctx, id, d, embedding, EmbedOriginal) != nil {
			return ErrDenied
		}
		if i == 0 && f.ValidateIndex != nil {
			if err := f.ValidateIndex(ctx, cfg); err != nil {
				return err
			}
			if ctx.Err() != nil || authorize() != nil {
				return ErrDenied
			}
		}
		raw, err := f.Read(ctx, id, d)
		if err != nil {
			return err
		}
		if hash(raw) != d.SHA256 {
			return ErrInvalid
		}
		if ctx.Err() != nil || f.Check(ctx, id, d, embedding, EmbedOriginal) != nil {
			return ErrDenied
		}
		vec, err := f.embed(ctx, &EmbedRequest{Identity: id, Purpose: EmbedOriginal, Original: d, AdmissionDigest: digest, Index: *cfg, Input: raw}, func() error {
			if authorize() != nil || f.Check(ctx, id, d, s.Preset, ReadOriginal) != nil {
				return ErrDenied
			}
			return f.Check(ctx, id, d, embedding, EmbedOriginal)
		})
		if err != nil {
			return err
		}
		if len(vec) != cfg.Dimensions {
			return ErrInvalid
		}
		if authorize() != nil || f.Check(ctx, id, d, embedding, EmbedOriginal) != nil {
			return ErrDenied
		}
		if err := f.Index.Upsert(ctx, cfg, point(id, d), vec); err != nil {
			return err
		}
	}
	return nil
}

// Lookup treats query embedding, search, original read and model use as
// distinct checks. It returns nothing when the required search cannot be
// verified and never falls back to a different original or version.
func (f *SearchFlow) Lookup(ctx context.Context, accepted *Selection, digest string, id Identity, cfg *IndexConfig, execution string, query []byte) ([]SearchEvidence, [][]byte, error) {
	return f.LookupAuthorized(ctx, accepted, digest, id, cfg, execution, query, func() error { return nil })
}

// LookupAuthorized rechecks the controller's current execution permission at
// the embedding dispatch edge and before returning the source to generation.
func (f *SearchFlow) LookupAuthorized(ctx context.Context, accepted *Selection, digest string, id Identity, cfg *IndexConfig, execution string, query []byte, authorize func() error) ([]SearchEvidence, [][]byte, error) {
	s, err := f.inputs(accepted, digest, id, cfg)
	if err != nil || execution == "" || len(query) == 0 || authorize == nil {
		return nil, nil, ErrInvalid
	}
	allowed := make(map[PointRef]Original)
	filter := make([]PointRef, 0, len(s.Originals))
	for _, d := range s.Originals {
		if ctx.Err() == nil && f.Check(ctx, id, d, s.Preset, SearchOriginal) == nil {
			ref := point(id, d)
			allowed[ref] = d
			filter = append(filter, ref)
		}
	}
	if len(filter) == 0 || ctx.Err() != nil || authorize() != nil || f.Check(ctx, id, Original{}, embeddingPreset(cfg), EmbedQuery) != nil {
		return nil, nil, ErrDenied
	}
	vec, err := f.embed(ctx, &EmbedRequest{Identity: id, Purpose: EmbedQuery, AdmissionDigest: digest, ExecutionID: execution, Index: *cfg, Input: query}, func() error {
		if authorize() != nil {
			return ErrDenied
		}
		for _, ref := range filter {
			if f.Check(ctx, id, allowed[ref], s.Preset, SearchOriginal) != nil {
				return ErrDenied
			}
		}
		return f.Check(ctx, id, Original{}, embeddingPreset(cfg), EmbedQuery)
	})
	if err != nil {
		return nil, nil, err
	}
	if len(vec) != cfg.Dimensions {
		return nil, nil, ErrInvalid
	}
	for _, ref := range filter {
		if ctx.Err() != nil || f.Check(ctx, id, allowed[ref], s.Preset, SearchOriginal) != nil {
			return nil, nil, ErrDenied
		}
	}
	if authorize() != nil {
		return nil, nil, ErrDenied
	}
	hits, err := f.Index.Search(ctx, cfg, filter, vec)
	if err != nil {
		return nil, nil, err
	}
	if len(hits) == 0 || len(hits) > cfg.Limit {
		return nil, nil, ErrInvalid
	}
	var evidence []SearchEvidence
	var bodies [][]byte
	for _, hit := range hits {
		d, ok := allowed[hit]
		if !ok {
			return nil, nil, ErrInvalid
		}
		delete(allowed, hit)
		if ctx.Err() != nil || authorize() != nil || f.Check(ctx, id, d, s.Preset, SearchOriginal) != nil {
			return nil, nil, ErrDenied
		}
		raw, err := PrepareOriginal(ctx, &s, digest, id, d.ID, s.Preset.Route, f.Check, f.Read)
		if err != nil {
			return nil, nil, err
		}
		evidence = append(evidence, SearchEvidence{ExecutionID: execution, AdmissionDigest: digest,
			OriginalSHA256: d.SHA256, OriginalSource: d.Source, Index: *cfg, Point: hit, Model: s.Preset})
		bodies = append(bodies, raw)
	}
	// A later hit may have taken time to read. Check all current permissions
	// before handing the complete set to the caller for its dispatch gate.
	for i := range evidence {
		hit := evidence[i].Point
		for _, d := range s.Originals {
			if d.ID != hit.OriginalID {
				continue
			}
			if ctx.Err() != nil || f.Check(ctx, id, d, s.Preset, SearchOriginal) != nil ||
				f.Check(ctx, id, d, s.Preset, ReadOriginal) != nil || f.Check(ctx, id, d, s.Preset, SendOriginal) != nil {
				return nil, nil, ErrDenied
			}
			break
		}
	}
	if authorize() != nil {
		return nil, nil, ErrDenied
	}
	return evidence, bodies, nil
}
