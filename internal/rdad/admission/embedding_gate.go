// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

type EmbedBudget struct {
	Calls, MaxBytes int
	ReserveMicros   int64
}

type EmbedPolicy struct {
	Revision, Currency string
	Expires            time.Time
	TotalMicros        int64
	Original, Query    EmbedBudget
}

type EmbedResponse struct {
	Vector          []float64
	ProviderRequest string
	InputTokens     int64
}

type EmbedDispatch func(context.Context, EmbedRequest, string) (EmbedResponse, error)

// ErrEmbeddingOutcomeUnknown means a provider call may have been charged.
var ErrEmbeddingOutcomeUnknown = errors.New("embedding outcome unknown")

// EmbedGate is a single-writer, no-replay ledger for one isolated window.
// Even after a valid vector, the reservation remains held until an independent
// bill can be attributed. Reopening cannot reset a grant or a spending counter.
type EmbedGate struct {
	mu     sync.Mutex
	lock   *os.File
	dir    string
	policy EmbedPolicy
	digest string
	send   EmbedDispatch
	now    func() time.Time
}

func (p *EmbedPolicy) valid() bool {
	ok := func(b EmbedBudget) bool {
		return b.Calls >= 1 && b.Calls <= 128 && b.MaxBytes >= 1 && b.MaxBytes <= 65536 &&
			b.ReserveMicros >= 1 && b.ReserveMicros <= math.MaxInt64/int64(2*b.Calls)
	}
	return p.Revision != "" && (p.Currency == "JPY" || p.Currency == "USD") && !p.Expires.IsZero() &&
		ok(p.Original) && ok(p.Query) && int64(p.Original.Calls)*p.Original.ReserveMicros+
		int64(p.Query.Calls)*p.Query.ReserveMicros <= p.TotalMicros
}

func OpenEmbedGate(dir string, p *EmbedPolicy, send EmbedDispatch, now func() time.Time) (*EmbedGate, error) {
	if !filepath.IsAbs(dir) || !p.valid() || send == nil || now == nil || !now().Before(p.Expires) {
		return nil, ErrInvalid
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || !protectedfs.Private(dir, fi) {
		return nil, ErrDenied
	}
	lock, err := lockCatalog(filepath.Join(dir, "embedding.lock"))
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	g := &EmbedGate{lock: lock, dir: dir, policy: *p, digest: hash(raw), send: send, now: now}
	bound := filepath.Join(dir, "policy.json")
	saved, err := privateEmbedRecord(bound, 8192)
	if errors.Is(err, os.ErrNotExist) {
		items, e := os.ReadDir(dir)
		if e != nil || len(items) != 1 || items[0].Name() != "embedding.lock" {
			_ = lock.Close()
			return nil, ErrDenied
		}
		err = embedRecord(bound, raw)
	} else if err == nil && hash(saved) != g.digest {
		err = ErrDenied
	}
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	return g, nil
}

func (g *EmbedGate) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lock == nil {
		return nil
	}
	err := g.lock.Close()
	g.lock = nil
	return err
}

type embedReservation struct {
	ID, Policy, Currency, AdmissionDigest, ExecutionID, InputSHA, IndexSHA string
	Identity                                                               Identity
	Purpose                                                                Permission
	Original                                                               Original
	ReserveMicros                                                          int64
	ReservedAt                                                             time.Time
}

type embedObservation struct {
	ProviderRequest string
	InputTokens     int64
	ObservedAt      time.Time
	Vector          []float64 `json:",omitempty"`
}

func (g *EmbedGate) Execute(ctx context.Context, r *EmbedRequest, authorize func() error) ([]float64, error) {
	if authorize == nil || ctx.Err() != nil {
		return nil, ErrDenied
	}
	claim, existing, err := g.reserve(ctx, r, authorize, true)
	if err != nil {
		return nil, err
	}
	// Recheck after the durable claim. An uncertain attempt is never replayed,
	// even if revocation or timeout raced with dispatch.
	if ctx.Err() != nil || !g.now().Before(g.policy.Expires) || authorize() != nil {
		return nil, ErrDenied
	}
	if existing {
		return g.replayIndexVector(ctx, &claim, r.Index.Dimensions, authorize)
	}
	o, err := g.send(ctx, *r, claim.ID)
	if err != nil {
		return nil, errors.Join(ErrEmbeddingOutcomeUnknown, err)
	}
	if !vecOK(o.Vector, r.Index.Dimensions) || o.InputTokens < 1 || len(o.ProviderRequest) > 200 || strings.ContainsAny(o.ProviderRequest, "\r\n\t") {
		return nil, errors.Join(ErrEmbeddingOutcomeUnknown, ErrInvalid)
	}
	observation := embedObservation{ProviderRequest: o.ProviderRequest, InputTokens: o.InputTokens, ObservedAt: g.now().UTC()}
	if r.Purpose == EmbedOriginal {
		// Persist the indexed vector with the observation so an upsert can be
		// retried without a new provider call, even after the Controller restarts.
		observation.Vector = o.Vector
	}
	raw, err := json.Marshal(observation)
	if err != nil {
		return nil, errors.Join(ErrEmbeddingOutcomeUnknown, err)
	}
	if err = embedRecord(filepath.Join(g.dir, claim.ID, "observation.json"), raw); err != nil {
		return nil, errors.Join(ErrEmbeddingOutcomeUnknown, err)
	}
	if ctx.Err() != nil || !g.now().Before(g.policy.Expires) || authorize() != nil {
		return nil, ErrDenied
	}
	return o.Vector, nil
}

// ReplayOriginal restores a previously indexed vector without claiming slots
// or invoking the embedding provider.
func (g *EmbedGate) ReplayOriginal(ctx context.Context, r *EmbedRequest, authorize func() error) ([]float64, error) {
	if r.Purpose != EmbedOriginal || authorize == nil || ctx.Err() != nil {
		return nil, ErrDenied
	}
	claim, _, err := g.reserve(ctx, r, authorize, false)
	if err != nil {
		return nil, err
	}
	return g.replayIndexVector(ctx, &claim, r.Index.Dimensions, authorize)
}

func (g *EmbedGate) replayIndexVector(ctx context.Context, claim *embedReservation, dimensions int, authorize func() error) ([]float64, error) {
	vector, err := g.indexVector(claim, dimensions)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil || !g.now().Before(g.policy.Expires) || authorize() != nil {
		return nil, ErrDenied
	}
	return vector, nil
}

func (g *EmbedGate) indexVector(claim *embedReservation, dimensions int) ([]float64, error) {
	dir := filepath.Join(g.dir, claim.ID)
	raw, err := privateEmbedRecord(filepath.Join(dir, "reservation.json"), 8192)
	var saved embedReservation
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.ReservedAt.IsZero() {
		return nil, ErrDenied
	}
	saved.ReservedAt = claim.ReservedAt
	if saved != *claim {
		return nil, ErrDenied
	}
	raw, err = privateEmbedRecord(filepath.Join(dir, "observation.json"), pointPayloadLimit)
	var observation embedObservation
	if err != nil || json.Unmarshal(raw, &observation) != nil || !vecOK(observation.Vector, dimensions) ||
		observation.InputTokens < 1 || observation.ObservedAt.IsZero() {
		return nil, ErrDenied
	}
	return observation.Vector, nil
}

func (g *EmbedGate) reserve(ctx context.Context, r *EmbedRequest, authorize func() error, allowNew bool) (embedReservation, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var rec embedReservation
	if g.lock == nil || !g.now().Before(g.policy.Expires) || ctx.Err() != nil || !validCatalogIdentity(r.Identity) ||
		!validHash(r.AdmissionDigest) || !r.Index.valid() || len(r.Input) == 0 {
		return rec, false, ErrDenied
	}
	var b EmbedBudget
	switch r.Purpose {
	case EmbedOriginal:
		b = g.policy.Original
		if r.ExecutionID != "" || r.Original.ID == "" || r.Original.Version == "" || hash(r.Input) != r.Original.SHA256 {
			return rec, false, ErrInvalid
		}
	case EmbedQuery:
		b = g.policy.Query
		if r.ExecutionID == "" || r.Original != (Original{}) {
			return rec, false, ErrInvalid
		}
	default:
		return rec, false, ErrInvalid
	}
	if len(r.Input) > b.MaxBytes || authorize() != nil || ctx.Err() != nil {
		return rec, false, ErrDenied
	}
	rec = embedReservation{Policy: g.digest, Currency: g.policy.Currency, Identity: r.Identity, Purpose: r.Purpose,
		AdmissionDigest: r.AdmissionDigest, ExecutionID: r.ExecutionID, Original: r.Original,
		InputSHA: hash(r.Input), IndexSHA: r.Index.Digest(), ReserveMicros: b.ReserveMicros}
	// Query idempotency is independent of input bytes: a different query under
	// the same execution ID must not get a second reservation.
	idBase := rec
	idBase.InputSHA = ""
	if r.Purpose == EmbedQuery {
		idBase.AdmissionDigest = ""
		idBase.IndexSHA = ""
	}
	raw, err := json.Marshal(idBase)
	if err != nil {
		return rec, false, err
	}
	prefix := string(r.Purpose) + "-"
	rec.ID = prefix + hash(raw)
	rec.ReservedAt = g.now().UTC()
	dir := filepath.Join(g.dir, rec.ID)
	if info, err := os.Lstat(dir); err == nil {
		if r.Purpose == EmbedOriginal && info.IsDir() && protectedfs.Private(dir, info) {
			return rec, true, nil
		}
		return rec, false, ErrDenied
	} else if !errors.Is(err, os.ErrNotExist) {
		return rec, false, err
	}
	if !allowNew {
		return rec, false, ErrDenied
	}
	entries, err := os.ReadDir(g.dir)
	if err != nil {
		return rec, false, err
	}
	used := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			if !e.IsDir() || !validHash(strings.TrimPrefix(e.Name(), prefix)) {
				return rec, false, ErrDenied
			}
			used++
		}
	}
	if used >= b.Calls {
		return rec, false, ErrDenied
	}
	if err := protectedfs.ClaimDirectory(dir); err != nil {
		return rec, false, ErrDenied
	}
	raw, err = json.Marshal(rec)
	if err != nil {
		return rec, false, err
	}
	if err := embedRecord(filepath.Join(dir, "reservation.json"), raw); err != nil {
		return rec, false, err
	}
	return rec, false, nil
}

func privateEmbedRecord(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !protectedfs.Private(path, info) || info.Size() > limit {
		return nil, ErrDenied
	}
	return os.ReadFile(path)
}

func embedRecord(path string, raw []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".embed-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return protectedfs.Publish(f.Name(), path)
}
