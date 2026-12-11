// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

const pointPayloadLimit = 1 << 20

var safeCollection = regexp.MustCompile(`^[A-Za-z0-9_-]{1,120}$`)

// QdrantIndex is bound to a single pre-provisioned collection and index
// configuration. The index carries metadata, never original document bytes.
type QdrantIndex struct {
	base, key, collection string
	cfg                   IndexConfig
	client                *http.Client
}

func NewQdrantIndex(origin, collection, key string, cfg *IndexConfig, roots *x509.CertPool) (*QdrantIndex, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || !safeCollection.MatchString(collection) || key == "" || !cfg.valid() {
		return nil, ErrInvalid
	}
	if roots != nil {
		roots = roots.Clone()
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &QdrantIndex{base: u.String(), key: key, collection: collection, cfg: *cfg, client: client}, nil
}

type pointPayload struct {
	Project    string `json:"project_id"`
	Generation int64  `json:"generation"`
	Original   string `json:"original_id"`
	Version    string `json:"original_version"`
	Chunk      string `json:"chunk_id"`
}

func payload(r PointRef) pointPayload {
	return pointPayload{r.Identity.Project, r.Identity.Generation, r.OriginalID, r.Version, r.ChunkID}
}
func (p pointPayload) ref() PointRef {
	return PointRef{Identity: Identity{Project: p.Project, Generation: p.Generation}, OriginalID: p.Original, Version: p.Version, ChunkID: p.Chunk}
}
func (p pointPayload) valid() bool {
	return p.Project != "" && p.Generation > 0 && p.Original != "" && p.Version != "" && p.Chunk != ""
}
func vecOK(v []float64, n int) bool {
	if len(v) != n {
		return false
	}
	for _, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return false
		}
	}
	return true
}

func (q *QdrantIndex) request(ctx context.Context, method, suffix string, body, out any) error {
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil || len(raw) > pointPayloadLimit {
			return ErrInvalid
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, q.base+"/collections/"+q.collection+suffix, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("api-key", q.key)
	resp, err := q.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ErrDenied
	}
	raw, err = io.ReadAll(io.LimitReader(resp.Body, pointPayloadLimit+1))
	if err != nil || len(raw) > pointPayloadLimit {
		return ErrInvalid
	}
	return json.Unmarshal(raw, out)
}

// ValidateCollection confirms that the provisioned collection accepts the
// single unnamed dense cosine vector used by this index configuration.
func (q *QdrantIndex) ValidateCollection(ctx context.Context, cfg *IndexConfig) error {
	if cfg == nil || q.cfg != *cfg {
		return ErrInvalid
	}
	var result struct {
		Status string
		Result struct {
			Config struct {
				Params struct {
					Vectors struct {
						Size        int
						Distance    string
						Multivector *struct{} `json:"multivector_config"`
					}
					SparseVectors map[string]json.RawMessage `json:"sparse_vectors"`
				}
			}
		}
	}
	if err := q.request(ctx, http.MethodGet, "", nil, &result); err != nil {
		return err
	}
	params := result.Result.Config.Params
	if result.Status != "ok" || params.Vectors.Size != cfg.Dimensions || params.Vectors.Distance != "Cosine" ||
		params.Vectors.Multivector != nil || len(params.SparseVectors) != 0 {
		return ErrInvalid
	}
	return nil
}

func (q *QdrantIndex) Upsert(ctx context.Context, cfg *IndexConfig, r PointRef, v []float64) error {
	p := payload(r)
	if q.cfg != *cfg || !p.valid() || !vecOK(v, cfg.Dimensions) {
		return ErrInvalid
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	h := sha256.Sum256(raw)
	h[6] = (h[6] & 0x0f) | 0x40
	h[8] = (h[8] & 0x3f) | 0x80
	id := uuidString(h[:16])
	var result struct {
		Status string
		Result struct{ Status string }
	}
	body := map[string]any{"points": []any{map[string]any{"id": id, "vector": v, "payload": p}}}
	if err := q.request(ctx, http.MethodPut, "/points?wait=true", body, &result); err != nil {
		return err
	}
	if result.Status != "ok" || result.Result.Status != "completed" {
		return ErrInvalid
	}
	return nil
}

func uuidString(h []byte) string {
	const hex = "0123456789abcdef"
	b := make([]byte, 0, 36)
	for i, x := range h {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			b = append(b, '-')
		}
		b = append(b, hex[x>>4], hex[x&15])
	}
	return string(b)
}

func (q *QdrantIndex) Search(ctx context.Context, cfg *IndexConfig, allow []PointRef, v []float64) ([]PointRef, error) {
	if q.cfg != *cfg || len(allow) == 0 || len(allow) > 128 || !vecOK(v, cfg.Dimensions) {
		return nil, ErrDenied
	}
	var should []any
	permitted := make(map[PointRef]bool, len(allow))
	for _, r := range allow {
		p := payload(r)
		if !p.valid() || r.Identity != allow[0].Identity || permitted[r] {
			return nil, ErrDenied
		}
		permitted[r] = true
		match := func(key string, val any) any {
			return map[string]any{"key": key, "match": map[string]any{"value": val}}
		}
		should = append(should, map[string]any{"must": []any{match("project_id", p.Project), match("generation", p.Generation),
			match("original_id", p.Original), match("original_version", p.Version), match("chunk_id", p.Chunk)}})
	}
	body := map[string]any{"query": v, "filter": map[string]any{"should": should},
		"limit": cfg.Limit, "with_vector": false,
		"with_payload": []string{"project_id", "generation", "original_id", "original_version", "chunk_id"}}
	var result struct {
		Status string
		Result struct {
			Points []struct{ Payload pointPayload }
		}
	}
	if err := q.request(ctx, http.MethodPost, "/points/query", body, &result); err != nil {
		return nil, err
	}
	if result.Status != "ok" || len(result.Result.Points) > cfg.Limit {
		return nil, ErrInvalid
	}
	out := make([]PointRef, 0, len(result.Result.Points))
	for _, hit := range result.Result.Points {
		r := hit.Payload.ref()
		if !permitted[r] {
			return nil, ErrDenied
		}
		delete(permitted, r)
		out = append(out, r)
	}
	return out, nil
}
