package rdad

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/llm"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func fixturePolicy(endpoint string) preflightPolicy {
	return preflightPolicy{Environment: "local-fixture", Goal: "local-wp01", Model: "fixture", Endpoint: endpoint + "/v1/chat/completions",
		Expires: time.Now().Add(time.Hour).UTC(), MaxCalls: 3, MaxTokens: 14, MaxSeconds: 30, InputTokenCap: 4, OutputTokenCap: 4, TimeoutSeconds: 2}
}

func writeProbeJSON(t *testing.T, dir, name string, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestModelPreflightSharedReservationsAndReconciliation(t *testing.T) {
	dir := rdadtest.PrivateTempDir(t)
	var requests atomic.Int32
	var policy preflightPolicy
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		var req llm.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || req.Model != "fixture" ||
			req.MaxTokens != 4 || len(req.Messages) != 1 || req.Messages[0].Content != probePrompt || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected local probe request: %+v", req)
		}
		execution := r.Header.Get("X-ARUN-Execution-ID")
		var ledger probeLedger
		if err := readPreflight(filepath.Join(dir, "model-preflight-ledger.json"), &ledger); err != nil {
			t.Errorf("dispatch preceded durable ledger: %v", err)
			return
		}
		last := ledger.Calls[len(ledger.Calls)-1]
		if last.Execution != execution || last.Receipt != nil || ledger.Policy != r.Header.Get("X-ARUN-Policy-SHA256") {
			t.Errorf("dispatch outside saved reservation: %+v", last)
		}
		if n == 2 {
			// The fixture has received the call. A missing usage record holds the reservation.
			_, _ = w.Write([]byte(`{"id":"r2","model":"fixture","choices":[{"message":{"content":"OK"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"r1","model":"fixture","usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4},"choices":[{"message":{"content":"OK"}}]}`))
	}))
	defer srv.Close()
	policy = fixturePolicy(srv.URL)
	writeProbeJSON(t, dir, "model-preflight-policy.json", policy)
	ctx := context.Background()
	got, err := ModelPreflight(ctx, dir, "first", "")
	if err != nil || got.Status != "settled" || got.Receipt.InputTokens != 3 || got.ReservedTokens != 0 {
		t.Fatalf("first: %+v %v", got, err)
	}
	replay, err := ModelPreflight(ctx, dir, "first", "")
	if err != nil || *replay.Receipt != *got.Receipt || requests.Load() != 1 {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	held, err := ModelPreflight(ctx, dir, "lost", "")
	if err == nil || held.Status != "held" || held.ReservedTokens != 8 || held.ReservedMillis != 2000 {
		t.Fatalf("unknown: %+v %v", held, err)
	}
	if _, err := ModelPreflight(ctx, dir, "lost", ""); err == nil {
		t.Fatal("unconfirmed result reported success")
	}
	if _, err := ModelPreflight(ctx, dir, "third", ""); err == nil || requests.Load() != 2 {
		t.Fatal("dispatched while outstanding")
	}
	r := ProbeReceipt{ExecutionID: "lost", PolicySHA256: held.Policy, ReceiptID: "r1", InputTokens: 3, OutputTokens: 1, ElapsedMillis: 5}
	path := writeProbeJSON(t, dir, "fixture-receipt.json", r)
	if _, err := ModelPreflight(ctx, dir, "lost", path); err == nil {
		t.Fatal("shared receipt charged twice")
	}
	r.ReceiptID = "r2"
	writeProbeJSON(t, dir, "fixture-receipt.json", r)
	for i := 0; i < 2; i++ {
		settled, err := ModelPreflight(ctx, dir, "lost", path)
		if err != nil || *settled.Receipt != r || requests.Load() != 2 {
			t.Fatalf("reconciliation: %+v %v", settled, err)
		}
	}
	r.OutputTokens++
	writeProbeJSON(t, dir, "fixture-receipt.json", r)
	if _, err := ModelPreflight(ctx, dir, "lost", path); err == nil {
		t.Fatal("conflicting receipt replaced settled observation")
	}
	if _, err := ModelPreflight(ctx, dir, "third", ""); err == nil || requests.Load() != 2 {
		t.Fatal("call exceeded remaining token ceiling")
	}
	policy.MaxTokens++
	writeProbeJSON(t, dir, "model-preflight-policy.json", policy)
	if _, err := ModelPreflight(ctx, dir, "third", ""); err == nil || requests.Load() != 2 {
		t.Fatal("modified policy reset budget")
	}
}

func TestModelPreflightRejectsUntrustedDestinationAndRedirect(t *testing.T) {
	dir := rdadtest.PrivateTempDir(t)
	var received atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { received.Add(1) }))
	defer target.Close()
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer local.Close()
	p := fixturePolicy(local.URL)
	for _, endpoint := range []string{"http://example.invalid:80/v1/chat/completions", "http://localhost:1234/v1/chat/completions", local.URL + "/wrong/path"} {
		p.Endpoint = endpoint
		writeProbeJSON(t, dir, "model-preflight-policy.json", p)
		if result, err := ModelPreflight(context.Background(), dir, "refuse", ""); err == nil || result.Status != "" {
			t.Fatal("invalid destination reached admission")
		}
	}
	p = fixturePolicy(local.URL)
	p.Expires = time.Now().Add(-time.Minute)
	writeProbeJSON(t, dir, "model-preflight-policy.json", p)
	if _, err := ModelPreflight(context.Background(), dir, "expired", ""); err == nil {
		t.Fatal("expired policy")
	}
	if _, err := os.Stat(filepath.Join(dir, "model-preflight-ledger.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preflight refusal created a reservation")
	}
	p.Expires = time.Now().Add(time.Hour)
	writeProbeJSON(t, dir, "model-preflight-policy.json", p)
	result, err := ModelPreflight(context.Background(), dir, "redirect", "")
	if err == nil || result.Status != "held" || received.Load() != 0 {
		t.Fatalf("redirect followed: %+v, %v", result, err)
	}
}

func TestModelPreflightConcurrentSendAndResponseLoss(t *testing.T) {
	dir := rdadtest.PrivateTempDir(t)
	started, release := make(chan struct{}), make(chan struct{})
	var sends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if sends.Add(1) == 1 {
			close(started)
		}
		<-release
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("fixture cannot drop response")
			return
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()
	p := fixturePolicy(srv.URL)
	p.TimeoutSeconds = 10
	writeProbeJSON(t, dir, "model-preflight-policy.json", p)
	done := make(chan error, 1)
	go func() { _, err := ModelPreflight(context.Background(), dir, "once", ""); done <- err }()
	select {
	case <-started:
	case err := <-done:
		close(release)
		t.Fatalf("initial send: %v", err)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("fixture did not start")
	}
	_, err := ModelPreflight(context.Background(), dir, "once", "")
	close(release)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent sender: %v", err)
	}
	if err := <-done; err == nil {
		t.Fatal("response loss was reported as success")
	}
	result, err := ModelPreflight(context.Background(), dir, "once", "")
	if err == nil || result.Status != "held" || sends.Load() != 1 {
		t.Fatalf("restarted sender: %+v %v", result, err)
	}
	r := ProbeReceipt{ExecutionID: "once", PolicySHA256: result.Policy, ReceiptID: "no-generation", ElapsedMillis: 5}
	path := writeProbeJSON(t, dir, "receipt.json", r)
	var fields map[string]any
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &fields) != nil {
		t.Fatal("fixture receipt unavailable")
	}
	delete(fields, "outputTokens")
	writeProbeJSON(t, dir, "receipt.json", fields)
	if _, err = ModelPreflight(context.Background(), dir, "once", path); err == nil {
		t.Fatal("missing usage settled as zero")
	}
	writeProbeJSON(t, dir, "receipt.json", r)
	zero, err := ModelPreflight(context.Background(), dir, "once", path)
	if err != nil || zero.Receipt == nil || *zero.Receipt != r || sends.Load() != 1 {
		t.Fatalf("explicit zero generation: %+v %v", zero, err)
	}
}

func TestModelPreflightRecordsExcessUsageOnce(t *testing.T) {
	for _, tc := range []struct {
		name          string
		input, output int
		total         uint64
	}{
		{"input reservation", 5, 1, 6},
		{"output reservation", 1, 5, 6},
		{"input overrun with explicit zero output", 5, 0, 5},
		{"both above entire goal", math.MaxInt, math.MaxInt, 2 * math.MaxInt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := rdadtest.PrivateTempDir(t)
			var sends atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				sends.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "meter-one", "model": "fixture", "choices": []llm.Choice{{Message: llm.Message{Content: "OK"}}},
					"usage": map[string]any{"prompt_tokens": tc.input, "completion_tokens": tc.output, "total_tokens": tc.total},
				})
			}))
			defer srv.Close()
			policy := fixturePolicy(srv.URL)
			writeProbeJSON(t, dir, "model-preflight-policy.json", policy)
			ctx := context.Background()
			for i := 0; i < 2; i++ {
				result, err := ModelPreflight(ctx, dir, "excess", "")
				if !errors.Is(err, errProbeOverrun) || result.Status != "over_budget" || result.OverrunExecution != "excess" ||
					result.Receipt == nil || result.Receipt.InputTokens != tc.input || result.Receipt.OutputTokens != tc.output ||
					result.ReservedTokens != 0 || result.ReservedMillis != 0 {
					t.Fatalf("confirmed excess: %+v, %v", result, err)
				}
			}
			blocked, err := ModelPreflight(ctx, dir, "new", "")
			if !errors.Is(err, errProbeOverrun) || blocked.Status != "blocked_by_overrun" || blocked.OverrunExecution != "excess" ||
				blocked.ReservedTokens != 0 || blocked.Receipt != nil || sends.Load() != 1 {
				t.Fatalf("excess allowed another dispatch: %+v, %v, sends=%d", blocked, err, sends.Load())
			}
			var ledger probeLedger
			if err := readPreflight(filepath.Join(dir, "model-preflight-ledger.json"), &ledger); err != nil || len(ledger.Calls) != 1 || ledger.Calls[0].Receipt.ReceiptID != "meter-one" {
				t.Fatalf("overrun not recorded exactly once: %+v, %v", ledger, err)
			}
		})
	}
}

func TestModelPreflightReconcilesOverrunAfterResponseLoss(t *testing.T) {
	dir := rdadtest.PrivateTempDir(t)
	var sends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		// A mismatched total is not a complete observation, even when a
		// component is larger than the reservation.
		_, _ = w.Write([]byte(`{"id":"bad","model":"fixture","choices":[{"message":{"content":"OK"}}],"usage":{"prompt_tokens":20,"completion_tokens":1,"total_tokens":1}}`))
	}))
	defer srv.Close()
	writeProbeJSON(t, dir, "model-preflight-policy.json", fixturePolicy(srv.URL))
	ctx := context.Background()
	held, err := ModelPreflight(ctx, dir, "late", "")
	if err == nil || held.Status != "held" || held.ReservedTokens != 8 || held.Receipt != nil {
		t.Fatalf("invalid observation: %+v %v", held, err)
	}
	original := ProbeReceipt{ExecutionID: "late", PolicySHA256: held.Policy, ReceiptID: "p1", InputTokens: 3, OutputTokens: 1, ElapsedMillis: math.MaxInt64}
	for _, field := range []string{"execution", "policy", "receipt", "negative usage"} {
		wrong := original
		switch field {
		case "execution":
			wrong.ExecutionID = "other"
		case "policy":
			wrong.PolicySHA256 = "other"
		case "receipt":
			wrong.ReceiptID = ""
		case "negative usage":
			wrong.OutputTokens = -1
		}
		path := writeProbeJSON(t, dir, "receipt.json", wrong)
		if got, err := ModelPreflight(ctx, dir, "late", path); err == nil || got.Status != "held" || got.Receipt != nil {
			t.Fatalf("%s reconciled the wrong charge: %+v, %v", field, got, err)
		}
	}
	path := writeProbeJSON(t, dir, "receipt.json", original)
	for _, retry := range []string{path, path, ""} {
		got, err := ModelPreflight(ctx, dir, "late", retry)
		if !errors.Is(err, errProbeOverrun) || got.Status != "over_budget" || got.Receipt == nil || *got.Receipt != original || got.ReservedMillis != 0 {
			t.Fatalf("excess time reconciliation: %+v, %v", got, err)
		}
	}
	altered := original
	altered.ElapsedMillis = 1
	writeProbeJSON(t, dir, "receipt.json", altered)
	got, err := ModelPreflight(ctx, dir, "late", path)
	if err == nil || got.Status != "over_budget" || got.Receipt == nil || *got.Receipt != original {
		t.Fatalf("changed an existing overrun: %+v, %v", got, err)
	}
	if got, err := ModelPreflight(ctx, dir, "new", ""); !errors.Is(err, errProbeOverrun) || got.Status != "blocked_by_overrun" || sends.Load() != 1 {
		t.Fatalf("resent after excess time: %+v, %v", got, err)
	}
}

func TestModelPreflightRejectsMismatchedOverrunResponse(t *testing.T) {
	for _, header := range []string{"X-ARUN-Execution-ID", "X-ARUN-Policy-SHA256"} {
		t.Run(header, func(t *testing.T) {
			dir := rdadtest.PrivateTempDir(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set(header, "another-operation")
				_, _ = w.Write([]byte(`{"id":"wrong","model":"fixture","choices":[{"message":{"content":"OK"}}],"usage":{"prompt_tokens":18,"completion_tokens":1,"total_tokens":19}}`))
			}))
			defer srv.Close()
			writeProbeJSON(t, dir, "model-preflight-policy.json", fixturePolicy(srv.URL))
			got, err := ModelPreflight(context.Background(), dir, "one", "")
			if err == nil || errors.Is(err, errProbeOverrun) || got.Status != "held" || got.Receipt != nil {
				t.Fatalf("mismatched fixture receipt attributed to this call: %+v %v", got, err)
			}
		})
	}
}

func TestModelPreflightRestoresAggregateOverrun(t *testing.T) {
	for _, dimension := range []string{"tokens", "time"} {
		t.Run(dimension, func(t *testing.T) {
			dir := rdadtest.PrivateTempDir(t)
			p := fixturePolicy("http://127.0.0.1:1")
			if dimension == "tokens" {
				p.MaxTokens = 10
			} else {
				p.MaxSeconds = 3
			}
			writeProbeJSON(t, dir, "model-preflight-policy.json", p)
			digest, err := fingerprint(p)
			if err != nil {
				t.Fatal(err)
			}
			ledger := probeLedger{Policy: digest}
			for _, id := range []string{"first", "second"} {
				receipt := &ProbeReceipt{ExecutionID: id, PolicySHA256: digest, ReceiptID: id, InputTokens: 3, OutputTokens: 3, ElapsedMillis: 1800}
				ledger.Calls = append(ledger.Calls, probeCall{Execution: id, Receipt: receipt})
			}
			writeProbeJSON(t, dir, "model-preflight-ledger.json", ledger)
			ctx := context.Background()
			if got, err := ModelPreflight(ctx, dir, "first", ""); err != nil || got.Status != "settled" || got.Receipt.ReceiptID != "first" {
				t.Fatalf("lost earlier observation: %+v %v", got, err)
			}
			if got, err := ModelPreflight(ctx, dir, "second", ""); !errors.Is(err, errProbeOverrun) || got.Status != "over_budget" || got.Receipt.ReceiptID != "second" {
				t.Fatalf("missed cumulative excess: %+v %v", got, err)
			}
			if got, err := ModelPreflight(ctx, dir, "third", ""); !errors.Is(err, errProbeOverrun) || got.Status != "blocked_by_overrun" || got.OverrunExecution != "second" {
				t.Fatalf("ignored cumulative excess on startup: %+v %v", got, err)
			}
		})
	}
}

func TestModelPreflightAccountsForUnsuccessfulCompletion(t *testing.T) {
	for _, tc := range []struct {
		name          string
		choices       string
		input, output int
		code          int
		wantOverrun   bool
	}{
		{"absent choices exceed input cap", "", 9, 0, 200, true},
		{"empty choices", "[]", 2, 0, 200, false},
		{"empty output", `[{"message":{"content":null}}]`, 2, 1, 200, false},
		{"refusal", `[{"message":{"refusal":"Declined","content":"Unavailable"}}]`, 2, 1, 200, false},
		{"filtered", `[{"finish_reason":"content_filter","message":{"content":"Partial"}}]`, 2, 1, 200, false},
		{"explicit zero for unsuccessful call", "", 0, 0, 400, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := rdadtest.PrivateTempDir(t)
			var sends atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if sends.Add(1) > 1 {
					_, _ = w.Write([]byte(`{"id":"next","model":"fixture","choices":[{"message":{"content":"OK"}}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
					return
				}
				w.WriteHeader(tc.code)
				body := map[string]any{"id": "charged", "model": "fixture",
					"usage": map[string]int{"prompt_tokens": tc.input, "completion_tokens": tc.output, "total_tokens": tc.input + tc.output}}
				if tc.choices != "" {
					body["choices"] = json.RawMessage(tc.choices)
				}
				if err := json.NewEncoder(w).Encode(body); err != nil {
					t.Error(err)
				}
			}))
			defer srv.Close()
			writeProbeJSON(t, dir, "model-preflight-policy.json", fixturePolicy(srv.URL))
			ctx := context.Background()
			wantStatus, wantErr := "no_completion", errProbeNoCompletion
			if tc.wantOverrun {
				wantStatus, wantErr = "over_budget", errProbeOverrun
			}
			for i := 0; i < 2; i++ {
				got, err := ModelPreflight(ctx, dir, "one", "")
				if !errors.Is(err, wantErr) || got.Status != wantStatus || !got.NoCompletion || got.ReservedTokens != 0 ||
					got.Receipt == nil || got.Receipt.ReceiptID != "charged" || got.Receipt.InputTokens != tc.input || got.Receipt.OutputTokens != tc.output || sends.Load() != 1 {
					t.Fatalf("lost accounting or probe outcome: %+v %v, sends=%d", got, err, sends.Load())
				}
			}
			got, err := ModelPreflight(ctx, dir, "two", "")
			if tc.wantOverrun {
				if !errors.Is(err, errProbeOverrun) || got.Status != "blocked_by_overrun" || got.OverrunExecution != "one" || sends.Load() != 1 {
					t.Fatalf("sent after excess: %+v %v", got, err)
				}
			} else if err != nil || got.Status != "settled" || got.NoCompletion || sends.Load() != 2 {
				t.Fatalf("unexpected remaining budget: %+v %v", got, err)
			}
		})
	}
}
