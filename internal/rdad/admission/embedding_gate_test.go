// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestV02EmbeddingPurposeBudgetAndRestart(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("isolated ledger requires Linux or macOS")
	}
	ctx := context.Background()
	now := time.Now()
	clock := func() time.Time { return now }
	policy := EmbedPolicy{Revision: "fixture", Currency: "JPY", Expires: now.Add(time.Hour), TotalMicros: 45,
		Original: EmbedBudget{Calls: 1, MaxBytes: 64, ReserveMicros: 15}, Query: EmbedBudget{Calls: 2, MaxBytes: 64, ReserveMicros: 15}}
	dir := rdadtest.PrivateTempDir(t)
	var calls atomic.Int32
	transport := func(_ context.Context, r EmbedRequest, id string) (EmbedResponse, error) {
		calls.Add(1)
		if !strings.HasPrefix(id, string(r.Purpose)+"-") {
			t.Error("reservation has wrong purpose")
		}
		if r.ExecutionID == "unknown" {
			return EmbedResponse{}, context.DeadlineExceeded
		}
		return EmbedResponse{Vector: []float64{1, 0}, InputTokens: 8, ProviderRequest: "fixture-id"}, nil
	}
	bad := policy
	bad.TotalMicros--
	if _, err := OpenEmbedGate(dir, &bad, transport, clock); err == nil {
		t.Fatal("inconsistent upper limit accepted")
	}
	g, err := OpenEmbedGate(dir, &policy, transport, clock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = g.Close() }()
	original := []byte("original")
	r := EmbedRequest{Identity: Identity{"p", 2}, Purpose: EmbedOriginal, AdmissionDigest: hash(nil),
		Index:    IndexConfig{Environment: "v02", Revision: "r1", Chunking: "whole-v1", EmbedDeployment: "fixture", SearchVersion: "v1", EmbedRoute: "mock", Dimensions: 2, Limit: 1},
		Original: Original{"a", "v1", hash(original), "fixture:doc"}, Input: original}
	allow := func() error { return nil }
	if _, err = g.Execute(ctx, &r, func() error { return ErrDenied }); !errors.Is(err, ErrDenied) || calls.Load() != 0 {
		t.Fatalf("denied embedding sent: %v", err)
	}
	if _, err = g.ReplayOriginal(ctx, &r, allow); !errors.Is(err, ErrDenied) || calls.Load() != 0 {
		t.Fatalf("rebuilding without a cached vector dispatched: %v", err)
	}
	if _, err = g.Execute(ctx, &r, allow); err != nil || calls.Load() != 1 {
		t.Fatalf("first index reservation: %v", err)
	}
	another := r
	another.Original.ID = "b"
	if _, err = g.Execute(ctx, &another, allow); !errors.Is(err, ErrDenied) || calls.Load() != 1 {
		t.Fatal("query budget used for indexing")
	}
	query := r
	query.Purpose, query.Original, query.ExecutionID, query.Input = EmbedQuery, Original{}, "unknown", []byte("term")
	if _, err = g.Execute(ctx, &query, allow); !errors.Is(err, context.DeadlineExceeded) || calls.Load() != 2 {
		t.Fatalf("missing response not preserved: %v", err)
	}
	if err = g.Close(); err != nil {
		t.Fatal(err)
	}
	changed := policy
	changed.Revision = "v2"
	if _, err = OpenEmbedGate(dir, &changed, transport, clock); !errors.Is(err, ErrDenied) {
		t.Fatalf("changing budget resets the ledger: %v", err)
	}
	g, err = OpenEmbedGate(dir, &policy, transport, clock)
	if err != nil {
		t.Fatal(err)
	}
	if vector, err := g.ReplayOriginal(ctx, &r, allow); err != nil || !vecOK(vector, 2) || vector[0] != 1 || calls.Load() != 2 {
		t.Fatalf("rebuilding with a cached vector did not reuse its reservation: %v, %v", vector, err)
	}
	query.Input = []byte("changed")
	query.Index.Revision = "changed"
	query.AdmissionDigest = hash([]byte("changed"))
	if _, err = g.Execute(ctx, &query, allow); !errors.Is(err, ErrDenied) || calls.Load() != 2 {
		t.Fatal("uncertain query replayed")
	}
	query.ExecutionID = "another"
	if _, err = g.Execute(ctx, &query, allow); err != nil || calls.Load() != 3 {
		t.Fatalf("other query failed: %v", err)
	}
	query.ExecutionID = "one-too-many"
	if _, err = g.Execute(ctx, &query, allow); !errors.Is(err, ErrDenied) || calls.Load() != 3 {
		t.Fatal("query exceeded initial slots")
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var observed, reserved int
	for _, f := range files {
		if f.IsDir() {
			if _, e := os.Stat(dir + "/" + f.Name() + "/reservation.json"); e == nil {
				reserved++
			}
			if _, e := os.Stat(dir + "/" + f.Name() + "/observation.json"); e == nil {
				observed++
			}
		}
	}
	if reserved != 3 || observed != 2 {
		t.Fatalf("possible charge was not retained: %d reservations %d observations", reserved, observed)
	}
}

func TestV02EmbeddingRechecksRevocationAfterDurableReservation(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("isolated ledger requires Linux or macOS")
	}
	g, err := OpenEmbedGate(rdadtest.PrivateTempDir(t), &EmbedPolicy{Revision: "deny", Currency: "USD", Expires: time.Now().Add(time.Hour), TotalMicros: 2,
		Original: EmbedBudget{Calls: 1, MaxBytes: 32, ReserveMicros: 1}, Query: EmbedBudget{Calls: 1, MaxBytes: 32, ReserveMicros: 1}},
		func(context.Context, EmbedRequest, string) (EmbedResponse, error) {
			t.Error("revoked request dispatched")
			return EmbedResponse{}, ErrInvalid
		}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	r := EmbedRequest{Identity: Identity{"p", 1}, Purpose: EmbedQuery, AdmissionDigest: hash(nil), ExecutionID: "blocked",
		Index: IndexConfig{Environment: "v02", Revision: "r1", Chunking: "whole-v1", EmbedDeployment: "fixture", SearchVersion: "v1", EmbedRoute: "mock", Dimensions: 2, Limit: 1}, Input: []byte("term")}
	count := 0
	_, err = g.Execute(context.Background(), &r, func() error {
		count++
		if count > 1 {
			return ErrDenied
		}
		return nil
	})
	if !errors.Is(err, ErrDenied) || count != 2 {
		t.Fatalf("permission was not repeated at dispatch: %v %d", err, count)
	}
}
