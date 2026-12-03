// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func rfcGatewayFixture(t *testing.T, server *httptest.Server) *liveProbeTest {
	t.Helper()
	f := installLiveProbeTest(t, server)
	f.grant["endpoint"] = server.URL + "/v1/responses"
	f.grant["workPackage"] = "RFC"
	delete(f.grant, "executions")
	f.grant["rfc"] = map[string]any{"projectId": "github-10", "generation": 2}
	f.grant["inputTokenCap"] = 1024
	f.grant["outputTokenCap"] = 128
	f.grant["maxTokens"] = 3456
	f.grant["pricing"].(map[string]any)["maxCostMicros"] = 3840
	controls := f.grant["controls"].(map[string]any)
	controls["inputTokenCap"], controls["outputTokenCap"] = 1024, 128
	writeProbeJSON(t, f.dir, "model-preflight-grant.json", f.grant)
	return f
}

func TestModelRFCBindsSourceAndHoldsCostAcrossReplay(t *testing.T) {
	input := RFCModelInput{ProjectID: "github-10", Generation: 2, Owner: "owner", SourceSHA256: strings.Repeat("c", 64),
		Title: "配送ポータル", Body: "配送状態を確認する"}
	execution := "rfc-" + strings.Repeat("d", 64) + "-1"
	var sends, allows atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil || allows.Load() != 1 || r.URL.Path != "/v1/responses" ||
			r.Header.Get("X-ARUN-Execution-ID") != execution || !strings.Contains(string(raw), input.Body) {
			t.Error("unbound or premature RFC model request")
		}
		output, _ := json.Marshal(RFCDraft{Goal: input.Title, Scope: []string{"配送状態"}, Acceptance: []string{"状態を確認できる"}})
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "response", "status": "completed",
			"id": "rfc-fixture-response", "model": "backend/pinned", "usage": map[string]int{"input_tokens": 80, "output_tokens": 64},
			"output": []any{map[string]any{"type": "message", "role": "assistant", "status": "completed",
				"content": []any{map[string]string{"type": "output_text", "text": string(output)}}}}})
	}))
	defer srv.Close()
	f := rfcGatewayFixture(t, srv)
	allow := func() error { allows.Add(1); return nil }
	ctx := context.Background()
	incorrect := input
	incorrect.Generation++
	if _, err := modelGatewayRFC(ctx, f.dir, execution, &incorrect, allow, f.roots); err == nil || sends.Load() != 0 || allows.Load() != 0 {
		t.Fatalf("unapproved generation reached the connector: %v", err)
	}
	deny := errors.New("revoked just before admission")
	if _, err := modelGatewayRFC(ctx, f.dir, execution, &input, func() error { return deny }, f.roots); !errors.Is(err, deny) || sends.Load() != 0 {
		t.Fatalf("revoked request reached the connector: %v", err)
	}
	first, err := modelGatewayRFC(ctx, f.dir, execution, &input, allow, f.roots)
	if !errors.Is(err, errAwaitingBilling) || first.Draft == nil || first.Draft.Goal != input.Title || !first.Reserved ||
		!first.Determinate || sends.Load() != 1 || allows.Load() != 1 {
		t.Fatalf("expected one bounded draft while holding cost: %+v %v", first, err)
	}
	seen, err := InspectModelGatewayRFC(ctx, f.dir, execution, &input)
	if !errors.Is(err, errAwaitingBilling) || seen.Draft == nil || seen.Draft.Goal != first.Draft.Goal || sends.Load() != 1 || allows.Load() != 1 {
		t.Fatalf("inspection changed the result or repeated the model call: %+v %v", seen, err)
	}
	next := strings.TrimSuffix(execution, "-1") + "-2"
	incorrect = input
	incorrect.SourceSHA256 = strings.Repeat("e", 64)
	if _, err := modelGatewayRFC(ctx, f.dir, next, &incorrect, allow, f.roots); err == nil || sends.Load() != 1 {
		t.Fatalf("another Issue reused the paid budget: %v", err)
	}
	if hold, err := modelGatewayRFC(ctx, f.dir, next, &input, allow, f.roots); err == nil || hold.Status != "blocked" || sends.Load() != 1 {
		t.Fatalf("a held expense failed to block a second send: %+v %v", hold, err)
	}
	if _, err := ModelGatewayRFCAccounting(ctx, f.dir, next, "bill.json"); err == nil || sends.Load() != 1 {
		t.Fatalf("accounting admitted a new execution: %v", err)
	}
	accounting, err := ModelGatewayRFCAccounting(ctx, f.dir, execution, "")
	if err != nil || accounting.ReservedCostMicros == nil || accounting.Accounting != "actual_cost_unknown" {
		t.Fatalf("budget not held: %+v %v", accounting, err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "model-rfc-"+execution+".json"), []byte(`{"goal":"tampered"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := InspectModelGatewayRFC(ctx, f.dir, execution, &input); err == nil || changed.Draft != nil || sends.Load() != 1 {
		t.Fatalf("tampered draft reached the controller: %+v %v", changed, err)
	}
}

func TestModelRFCUnknownResponseIsNeverReplayed(t *testing.T) {
	var sends atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	f := rfcGatewayFixture(t, srv)
	ledgerFile := filepath.Join(f.dir, "model-preflight-ledger.json")
	before, err := os.ReadFile(ledgerFile)
	if err != nil {
		t.Fatal(err)
	}
	input := RFCModelInput{ProjectID: "github-10", Generation: 2, Owner: "owner", SourceSHA256: strings.Repeat("c", 64), Title: "確認"}
	execution := "rfc-" + strings.Repeat("a", 64) + "-1"
	for range 2 {
		outcome, err := modelGatewayRFC(context.Background(), f.dir, execution, &input, func() error { return nil }, f.roots)
		if !errors.Is(err, errAwaitingBilling) || !outcome.Reserved || outcome.Determinate || sends.Load() != 1 {
			t.Fatalf("unexpected result for lost response or replay: %+v %v", outcome, err)
		}
	}
	if err := os.WriteFile(ledgerFile, before, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{execution, strings.TrimSuffix(execution, "-1") + "-2"} {
		outcome, err := modelGatewayRFC(context.Background(), f.dir, id, &input, func() error { return nil }, f.roots)
		if err == nil || !outcome.Reserved || sends.Load() != 1 {
			t.Fatalf("a rolled-back ledger admitted a dispatch of %s: %+v %v", id, outcome, err)
		}
	}
}
