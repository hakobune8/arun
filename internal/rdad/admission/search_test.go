// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

type memorySearch struct {
	points   map[IndexConfig]map[PointRef][]float64
	queries  int
	hits     []PointRef
	onSearch func()
}

func (m *memorySearch) Upsert(_ context.Context, cfg *IndexConfig, ref PointRef, vector []float64) error {
	if m.points[*cfg] == nil {
		m.points[*cfg] = make(map[PointRef][]float64)
	}
	m.points[*cfg][ref] = vector
	return nil
}

func (m *memorySearch) Search(_ context.Context, cfg *IndexConfig, scope []PointRef, _ []float64) ([]PointRef, error) {
	m.queries++
	if m.onSearch != nil {
		m.onSearch()
	}
	if m.hits != nil {
		return m.hits, nil
	}
	var found []PointRef
	for _, ref := range scope {
		if _, ok := m.points[*cfg][ref]; ok {
			found = append(found, ref)
		}
	}
	return found, nil
}

func TestAC08LocalSearchRebuildAndLiveAuthorization(t *testing.T) {
	ctx := context.Background()
	original := []byte("同じ内容の合成原本")
	a := Identity{Project: "alpha", Generation: 1}
	b := Identity{Project: "beta", Generation: 2}
	doc := Original{ID: "shared", Version: "1", SHA256: hash(original), Source: "fixture:source"}
	cfg := IndexConfig{Environment: "local", Revision: "r1", Chunking: "whole-v1", EmbedDeployment: "fixture-v1", SearchVersion: "search-1", EmbedRoute: "fixture-embed", Dimensions: 2, Limit: 4}
	permitted := map[Identity]map[Permission]bool{
		a: {ReadOriginal: true, SearchOriginal: true, EmbedOriginal: true, EmbedQuery: true, SendOriginal: true},
		b: {ReadOriginal: true, SearchOriginal: true, EmbedOriginal: true, EmbedQuery: true, SendOriginal: false},
	}
	selection := func(id Identity) (Selection, string) {
		s, digest, err := Freeze(&Selection{Identity: id, IssueSHA256: strings.Repeat("a", 64), BundleID: "bundle", BundleVersion: "1",
			Originals: []Original{doc}, Preset: Preset{ID: "default", Version: "1", Route: "fixture-model", Deployment: "draft", LimitMicros: 50}})
		if err != nil {
			t.Fatal(err)
		}
		return s, digest
	}
	sa, da := selection(a)
	sb, db := selection(b)
	var reads, embeddings, simulatedSends int
	content := original
	index := &memorySearch{points: make(map[IndexConfig]map[PointRef][]float64)}
	flow := SearchFlow{
		Index: index,
		Check: func(_ context.Context, id Identity, ref Original, dest Preset, use Permission) error {
			if !permitted[id][use] {
				return ErrDenied
			}
			if use == EmbedOriginal || use == EmbedQuery {
				if dest.Route != cfg.EmbedRoute || dest.Deployment != cfg.EmbedDeployment {
					t.Fatal("embedding target changed")
				}
			}
			if use == SendOriginal && dest.Route != "fixture-model" {
				t.Fatal("model target changed")
			}
			if use != EmbedQuery && ref != doc {
				t.Fatal("unexpected original reference")
			}
			return nil
		},
		Read: func(_ context.Context, id Identity, ref Original) ([]byte, error) {
			reads++
			if ref != doc || id != a && id != b {
				t.Fatal("unexpected direct original retrieval")
			}
			return content, nil
		},
		Embed: func(_ context.Context, route string, _ []byte) ([]float64, error) {
			embeddings++
			if route != cfg.EmbedRoute {
				t.Fatal("unexpected embedding route")
			}
			return []float64{1, 0}, nil
		},
	}
	for _, x := range []struct {
		s      *Selection
		digest string
		id     Identity
	}{{&sa, da, a}, {&sb, db, b}} {
		if err := flow.Build(ctx, x.s, x.digest, x.id, &cfg); err != nil {
			t.Fatal(err)
		}
	}
	run := func(s *Selection, digest string, id Identity, c IndexConfig, execution string) ([]SearchEvidence, error) {
		records, bodies, err := flow.Lookup(ctx, s, digest, id, &c, execution, []byte("合成検索語"))
		if err == nil {
			if len(bodies) != 1 || !bytes.Equal(bodies[0], original) {
				t.Fatal("incorrect original")
			}
			simulatedSends++
		} else if records != nil || bodies != nil {
			t.Fatal("failure returned material or partial evidence")
		}
		return records, err
	}
	t.Run("same content, separate rights", func(t *testing.T) {
		start := reads
		if _, err := run(&sb, db, b, cfg, "beta-example"); !errors.Is(err, ErrDenied) || reads != start || simulatedSends != 0 {
			t.Fatalf("unauthorized original was read or sent: %v", err)
		}
		if len(index.points[cfg]) != 2 {
			t.Fatal("same content collapsed project records")
		}
	})
	var prior SearchEvidence
	t.Run("rebuild preserves source and past evidence", func(t *testing.T) {
		results, err := run(&sa, da, a, cfg, "alpha-1")
		if err != nil || len(results) != 1 {
			t.Fatalf("first lookup: %v", err)
		}
		prior = results[0]
		seal := prior.Digest()
		if seal == "" || prior.OriginalSHA256 != doc.SHA256 || prior.OriginalSource != doc.Source || prior.Point != point(a, doc) {
			t.Fatal("untraceable evidence")
		}
		next := cfg
		next.Revision = "r2"
		index.points = make(map[IndexConfig]map[PointRef][]float64)
		if err := flow.Build(ctx, &sa, da, a, &next); err != nil {
			t.Fatal(err)
		}
		results, err = run(&sa, da, a, next, "alpha-2")
		if err != nil || len(results) != 1 || results[0].OriginalSHA256 != prior.OriginalSHA256 ||
			results[0].Point != prior.Point || results[0].Index.Revision != "r2" ||
			results[0].Digest() == seal || prior.Digest() != seal || prior.Index.Revision != "r1" {
			t.Fatalf("invalid rebuild provenance: %v", err)
		}
	})
	t.Run("stale metadata after revocation", func(t *testing.T) {
		index.hits = []PointRef{point(a, doc)}
		defer func() { index.hits = nil }()
		permitted[a][ReadOriginal] = false
		permitted[a][SendOriginal] = false
		start, sent := reads, simulatedSends
		if _, err := run(&sa, da, a, cfg, "alpha-stale"); !errors.Is(err, ErrDenied) || reads != start || simulatedSends != sent {
			t.Fatalf("stale entry authorized a read: %v", err)
		}
		permitted[a][ReadOriginal] = true
		permitted[a][SendOriginal] = true
	})
	t.Run("cross-project or mismatched version metadata", func(t *testing.T) {
		defer func() { index.hits = nil }()
		wrong := point(a, doc)
		wrong.Version = "2"
		for _, hit := range []PointRef{point(b, doc), wrong} {
			index.hits = []PointRef{hit}
			start, sent := reads, simulatedSends
			if _, err := run(&sa, da, a, cfg, "alpha-mismatch"); !errors.Is(err, ErrInvalid) || reads != start || simulatedSends != sent {
				t.Fatalf("mismatched metadata was used: %v", err)
			}
		}
	})
	t.Run("original mismatch or missing required hit", func(t *testing.T) {
		defer func() { index.hits = nil; content = original }()
		index.hits = []PointRef{}
		if _, err := run(&sa, da, a, cfg, "alpha-empty"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("missing search fell back: %v", err)
		}
		index.hits = []PointRef{point(a, doc)}
		content = []byte("別の合成内容")
		if _, err := run(&sa, da, a, cfg, "alpha-hash"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("hash mismatch was not rejected: %v", err)
		}
	})
	t.Run("embedding checks distinguish query and original", func(t *testing.T) {
		start, queries, firstRead := embeddings, index.queries, reads
		permitted[a][EmbedQuery] = false
		if _, err := run(&sa, da, a, cfg, "alpha-noquery"); !errors.Is(err, ErrDenied) || embeddings != start || index.queries != queries {
			t.Fatalf("unauthorized search query embedded: %v", err)
		}
		permitted[a][EmbedQuery] = true
		permitted[a][EmbedOriginal] = false
		if err := flow.Build(ctx, &sa, da, a, &cfg); !errors.Is(err, ErrDenied) || embeddings != start || reads != firstRead {
			t.Fatalf("unauthorized original reached embedder: %v", err)
		}
		permitted[a][EmbedOriginal] = true
	})
	t.Run("revocation after search before reading", func(t *testing.T) {
		index.hits = []PointRef{point(a, doc)}
		index.onSearch = func() { permitted[a][ReadOriginal] = false; permitted[a][SendOriginal] = false }
		defer func() {
			index.hits = nil
			index.onSearch = nil
			permitted[a][ReadOriginal] = true
			permitted[a][SendOriginal] = true
		}()
		start, sent := reads, simulatedSends
		if _, err := run(&sa, da, a, cfg, "alpha-race"); !errors.Is(err, ErrDenied) || reads != start || simulatedSends != sent {
			t.Fatalf("late revocation not enforced: %v", err)
		}
	})
	if simulatedSends != 2 {
		t.Fatalf("only the two permitted lookups should proceed: got %d", simulatedSends)
	}
}
