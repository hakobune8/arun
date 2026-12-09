// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// LoopbackEndpoint is the non-deployable destination boundary for the
// isolated startup profile. No DNS or proxy resolution is permitted.
func LoopbackEndpoint(raw, path string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Path != path || u.RawPath != "" ||
		u.Port() == "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return "", ErrDenied
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return "", ErrDenied
	}
	return "https://" + u.Host, nil
}

func NewLoopbackEmbedding(endpoint, model, bearer string, roots *x509.CertPool) (EmbedDispatch, error) {
	if _, err := LoopbackEndpoint(endpoint, "/v1/embeddings"); err != nil {
		return nil, ErrDenied
	}
	return newHTTPSEmbedding(endpoint, model, model, bearer, roots, false)
}

// NewE5Embedding adds the E5 purpose prefix at the dispatch edge, after the
// unmodified original or query has been checked and reserved by EmbedGate.
func NewE5Embedding(endpoint, model, responseModel, bearer string, roots *x509.CertPool) (EmbedDispatch, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Path != "/v1/embeddings" || endpoint != "https://"+u.Host+u.Path {
		return nil, ErrDenied
	}
	return newHTTPSEmbedding(endpoint, model, responseModel, bearer, roots, true)
}

func newHTTPSEmbedding(endpoint, model, responseModel, bearer string, roots *x509.CertPool, e5 bool) (EmbedDispatch, error) {
	if model == "" || responseModel == "" || bearer == "" ||
		strings.ContainsAny(bearer, "\r\n\t ") || roots == nil {
		return nil, ErrDenied
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots.Clone()}}}
	return func(ctx context.Context, r EmbedRequest, execution string) (EmbedResponse, error) {
		var out EmbedResponse
		if r.Index.EmbedRoute != endpoint || r.Index.EmbedDeployment != model || ctx.Err() != nil {
			return out, ErrDenied
		}
		text := string(r.Input)
		if e5 {
			if strings.HasPrefix(text, "passage: ") || strings.HasPrefix(text, "query: ") {
				return out, ErrDenied
			}
			switch r.Purpose {
			case EmbedOriginal:
				text = "passage: " + text
			case EmbedQuery:
				text = "query: " + text
			default:
				return out, ErrDenied
			}
		}
		body, err := json.Marshal(map[string]any{"model": model, "input": text, "num_retries": 0, "max_retries": 0, "disable_fallbacks": true})
		if err != nil {
			return out, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return out, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("X-ARUN-Embedding-ID", execution)
		response, err := client.Do(req)
		if err != nil {
			return out, err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return out, ErrDenied
		}
		raw, err := io.ReadAll(io.LimitReader(response.Body, pointPayloadLimit+1))
		if err != nil || len(raw) > pointPayloadLimit {
			return out, ErrInvalid
		}
		var reply struct {
			Model string
			Data  []struct {
				Embedding []float64
				Index     int
			}
			Usage struct {
				PromptTokens int64 `json:"prompt_tokens"`
			}
		}
		if json.Unmarshal(raw, &reply) != nil || reply.Model != responseModel || len(reply.Data) != 1 || reply.Data[0].Index != 0 ||
			(e5 && reply.Usage.PromptTokens > 512) {
			return out, ErrInvalid
		}
		return EmbedResponse{Vector: reply.Data[0].Embedding, ProviderRequest: response.Header.Get("X-Request-ID"), InputTokens: reply.Usage.PromptTokens}, nil
	}, nil
}
