// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestV02E5PurposePrefixesAndRoute(t *testing.T) {
	var calls atomic.Int32
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		var request struct {
			Model, Input     string
			NumRetries       *int `json:"num_retries"`
			MaxRetries       *int `json:"max_retries"`
			DisableFallbacks bool `json:"disable_fallbacks"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.Model != "staips-embed" ||
			r.Method != http.MethodPost || r.URL.Path != "/v1/embeddings" || r.Header.Get("Authorization") != "Bearer fixture-embedding-key" ||
			request.NumRetries == nil || *request.NumRetries != 0 || request.MaxRetries == nil || *request.MaxRetries != 0 || !request.DisableFallbacks {
			t.Error("embedding request lost its pinned dispatch settings")
		}
		if (call == 1 && request.Input != "passage: 合成本文") || (call > 1 && request.Input != "query: 合成本文") {
			t.Errorf("wrong purpose prefix: %q", request.Input)
		}
		tokens := 10
		if call == 3 {
			tokens = 513
		}
		vector := make([]float64, 768)
		vector[0] = 1
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "intfloat/multilingual-e5-base",
			"data": []any{map[string]any{"index": 0, "embedding": vector}}, "usage": map[string]int{"prompt_tokens": tokens}})
	}))
	defer fixture.Close()
	trust := x509.NewCertPool()
	trust.AddCert(fixture.Certificate())
	url := fixture.URL + "/v1/embeddings"
	embed, err := NewE5Embedding(url, "staips-embed", "intfloat/multilingual-e5-base", "fixture-embedding-key", trust)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	request := EmbedRequest{Index: IndexConfig{EmbedRoute: url, EmbedDeployment: "staips-embed"}, Input: []byte("合成本文")}
	for _, purpose := range []Permission{EmbedOriginal, EmbedQuery} {
		request.Purpose = purpose
		result, err := embed(ctx, request, "fixture")
		if err != nil || len(result.Vector) != 768 || result.InputTokens != 10 {
			t.Fatalf("fixture embedding: %v", err)
		}
	}
	if _, err := embed(ctx, request, "fixture"); !errors.Is(err, ErrInvalid) {
		t.Fatal("over-limit prompt usage accepted")
	}
	request.Input = []byte("query: 合成本文")
	if _, err := embed(ctx, request, "fixture"); !errors.Is(err, ErrDenied) || calls.Load() != 3 {
		t.Fatal("already prefixed input reached the gateway")
	}
}
