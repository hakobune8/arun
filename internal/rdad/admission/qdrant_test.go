// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestWP02QdrantCollectionContract(t *testing.T) {
	cfg := IndexConfig{Environment: "v02", Revision: "r1", Chunking: "whole-v1", EmbedDeployment: "fixture", SearchVersion: "v1", EmbedRoute: "mock", Dimensions: 2, Limit: 1}
	for _, test := range []struct {
		name, params string
		ok           bool
	}{
		{"single cosine", `{"vectors":{"size":2,"distance":"Cosine"},"sparse_vectors":{}}`, true},
		{"wrong size", `{"vectors":{"size":3,"distance":"Cosine"}}`, false},
		{"wrong distance", `{"vectors":{"size":2,"distance":"Dot"}}`, false},
		{"named vector", `{"vectors":{"named":{"size":2,"distance":"Cosine"}}}`, false},
		{"multi-vector", `{"vectors":{"size":2,"distance":"Cosine","multivector_config":{"comparator":"max_sim"}}}`, false},
		{"sparse vector", `{"vectors":{"size":2,"distance":"Cosine"},"sparse_vectors":{"named":{}}}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/collections/v02_r1" ||
					r.ContentLength != 0 || r.Header.Get("api-key") != "local-fixture" {
					t.Error("collection inspection must be an authenticated GET without a body")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = fmt.Fprintf(w, `{"status":"ok","result":{"config":{"params":%s}}}`, test.params)
			}))
			defer server.Close()
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			q, err := NewQdrantIndex(server.URL, "v02_r1", "local-fixture", &cfg, roots)
			if err != nil {
				t.Fatal(err)
			}
			if err := q.ValidateCollection(context.Background(), &cfg); (err == nil) != test.ok {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
}

func TestWP02QdrantTLSMetadataContract(t *testing.T) {
	cfg := IndexConfig{Environment: "v02", Revision: "r1", Chunking: "whole-v1", EmbedDeployment: "fixture", SearchVersion: "v1", EmbedRoute: "mock", Dimensions: 2, Limit: 1}
	scope := PointRef{Identity: Identity{Project: "p1", Generation: 2}, OriginalID: "report", Version: "v1", ChunkID: "whole:0"}
	var calls atomic.Int32
	var wrong atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("api-key") != "local-fixture" || r.TLS == nil {
			t.Error("missing bound TLS/API key")
		}
		switch r.Method + " " + r.URL.RequestURI() {
		case "PUT /collections/v02_r1/points?wait=true":
			var body struct {
				Points []struct {
					ID      string
					Vector  []float64
					Payload map[string]any
				}
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Points) != 1 {
				t.Error("invalid upsert")
				w.WriteHeader(400)
				return
			}
			p := body.Points[0]
			if len(p.ID) != 36 || len(p.Vector) != 2 || len(p.Payload) != 5 || p.Payload["original_id"] != "report" {
				t.Error("upsert did not carry metadata only")
			}
			_, _ = w.Write([]byte(`{"status":"ok","result":{"status":"completed"}}`))
		case "POST /collections/v02_r1/points/query":
			var body struct {
				Query  []float64
				Limit  int
				Filter struct {
					Should []struct {
						Must []struct {
							Key   string
							Match struct{ Value any }
						}
					}
				}
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Filter.Should) != 1 {
				t.Error("query has no project filter")
				w.WriteHeader(400)
				return
			}
			got := map[string]any{}
			for _, m := range body.Filter.Should[0].Must {
				got[m.Key] = m.Match.Value
			}
			if body.Limit != 1 || len(body.Query) != 2 || len(got) != 5 || got["project_id"] != "p1" || got["generation"] != float64(2) ||
				got["original_id"] != "report" || got["original_version"] != "v1" || got["chunk_id"] != "whole:0" {
				t.Errorf("wrong exact filters: %v", got)
			}
			hit := payload(scope)
			if wrong.Load() {
				hit.Project = "p2"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "result": map[string]any{"points": []any{map[string]any{"payload": hit}}}})
		default:
			t.Error("unexpected request")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	q, err := NewQdrantIndex(server.URL, "v02_r1", "local-fixture", &cfg, roots)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = q.Upsert(ctx, &cfg, scope, []float64{1, 0}); err != nil {
		t.Fatal(err)
	}
	got, err := q.Search(ctx, &cfg, []PointRef{scope}, []float64{0, 1})
	if err != nil || len(got) != 1 || got[0] != scope {
		t.Fatalf("expected exact match: %v, %v", got, err)
	}
	unexpected := cfg
	unexpected.Revision = "r2"
	if _, err = q.Search(ctx, &unexpected, []PointRef{scope}, []float64{0, 1}); err == nil {
		t.Fatal("wrong collection config sent")
	}
	if _, err = q.Search(ctx, &cfg, nil, []float64{0, 1}); err == nil {
		t.Fatal("empty scope sent")
	}
	foreign := scope
	foreign.Identity.Project = "p2"
	if _, err = q.Search(ctx, &cfg, []PointRef{scope, foreign}, []float64{0, 1}); err == nil || calls.Load() != 2 {
		t.Fatal("mixed identity or preflight rejection reached Qdrant")
	}
	wrong.Store(true)
	got, err = q.Search(ctx, &cfg, []PointRef{scope}, []float64{0, 1})
	if err == nil || len(got) != 0 || calls.Load() != 3 {
		t.Fatal("wrong hit was accepted")
	}
}
