// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/admission"
)

func TestWP02ModelPinnedDispatchAndIndependentAccounting(t *testing.T) {
	ctx := context.Background()
	origin := "合成資料"
	sum := sha256.Sum256([]byte(origin))
	base := RFCModelInput{ProjectID: "github-10", Generation: 2, Owner: "owner", SourceSHA256: strings.Repeat("c", 64), Title: "V-02 fixture"}
	execution := "rfc-" + strings.Repeat("a", 64) + "-1"
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/responses" || r.Header.Get("X-ARUN-Execution-ID") != execution ||
			!strings.Contains(string(raw), origin) || !strings.Contains(string(raw), "fixture:report") ||
			!strings.Contains(string(raw), `"num_retries":0`) || !strings.Contains(string(raw), `"disable_fallbacks":true`) {
			t.Error("fixed metadata, retry policy or source was not sent")
		}
		w.Header().Set("X-LiteLLM-Model-ID", "fixture-deployment")
		w.Header().Set("X-LiteLLM-Call-ID", "fixture-gateway-call")
		output := `{"goal":"fixture","scope":["s"],"acceptance":["a"]}`
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "response", "status": "completed",
			"id": "completion-" + execution, "model": "route/alias", "usage": map[string]int{"input_tokens": 80, "output_tokens": 64},
			"output": []any{map[string]any{"type": "message", "role": "assistant", "status": "completed",
				"content": []any{map[string]string{"type": "output_text", "text": output}}}}})
	}))
	defer srv.Close()
	f := rfcGatewayFixture(t, srv)
	profile := admission.ModelProfile{GatewayID: "fixture-gateway", Model: "route/alias", ModelVersion: "backend/pinned@fixture-deployment",
		HarnessVersion: RFCResponsesHarnessVersion, DataClass: "synthetic", Currency: "JPY",
		ContextTokens: 2048, InputTokens: 1024, OutputTokens: 128, TimeoutSeconds: 5, MaxSeconds: 30, MaxCalls: 3, MaxAttempts: 1}
	controls := f.grant["controls"].(map[string]any)
	controls["gatewayId"], controls["modelVersion"], controls["harnessVersion"] = profile.GatewayID, profile.ModelVersion, profile.HarnessVersion
	controls["gatewayDeploymentId"] = "fixture-deployment"
	controls["dataClass"], controls["contextTokens"] = profile.DataClass, profile.ContextTokens
	wp := RFCModelContext{AdmissionSHA256: strings.Repeat("d", 64), IndexSHA256: strings.Repeat("e", 64), Endpoint: srv.URL + "/v1/responses",
		Deployment: "backend/pinned", LimitMicros: 3840, Profile: &profile,
		Originals: []RFCModelOriginal{{ID: "doc", Version: "v1", Source: "fixture:report", SHA256: hex.EncodeToString(sum[:]), Body: origin}}}
	f.grant["rfc"] = map[string]any{"projectId": base.ProjectID, "generation": base.Generation,
		"admissionSHA256": wp.AdmissionSHA256, "indexSHA256": wp.IndexSHA256}
	writeProbeJSON(t, f.dir, "model-preflight-grant.json", f.grant)
	for _, mutate := range []func(*RFCModelContext){
		func(c *RFCModelContext) { c.AdmissionSHA256 = strings.Repeat("f", 64) },
		func(c *RFCModelContext) { c.IndexSHA256 = "" },
		func(c *RFCModelContext) { c.Endpoint += "?alternate=true" },
		func(c *RFCModelContext) { c.Deployment = "alternate" },
		func(c *RFCModelContext) { c.LimitMicros-- },
		func(c *RFCModelContext) {
			c.Originals = []RFCModelOriginal{{ID: "doc", Version: "v1", Source: "fixture:report", SHA256: wp.Originals[0].SHA256, Body: "changed"}}
		},
	} {
		bad := wp
		mutate(&bad)
		input := base
		input.WP02 = &bad
		if _, err := modelGatewayRFC(ctx, f.dir, execution, &input, func() error { return nil }, f.roots); err == nil || calls.Load() != 0 {
			t.Fatalf("invalid snapshot/route/limit reached TLS fixture: %v", err)
		}
	}
	if _, err := modelGatewayRFC(ctx, f.dir, execution, &base, func() error { return nil }, f.roots); err == nil {
		t.Fatal("legacy path used WP-02 approval")
	}
	input := base
	input.WP02 = &wp
	for _, tc := range []struct {
		field string
		value any
		bag   map[string]any
	}{
		{"gatewayId", "other-gateway", controls},
		{"modelVersion", "fixture-v2", controls},
		{"gatewayDeploymentId", "unapproved-deployment", controls},
		{"harnessVersion", "other-harness", controls},
		{"dataClass", "private", controls},
		{"contextTokens", 4096, controls},
		{"contextTokens", 512, controls},
		{"inputTokenCap", 1025, f.grant},
		{"outputTokenCap", 129, f.grant},
		{"timeoutSeconds", 6, f.grant},
		{"maxSeconds", 31, f.grant},
		{"maxCalls", 4, f.grant},
		{"model", "route/alternate", f.grant},
		{"currency", "USD", f.grant["pricing"].(map[string]any)},
	} {
		t.Run(tc.field, func(t *testing.T) {
			previous := tc.bag[tc.field]
			t.Cleanup(func() { tc.bag[tc.field] = previous })
			tc.bag[tc.field] = tc.value
			writeProbeJSON(t, f.dir, "model-preflight-grant.json", f.grant)
			outcome, err := modelGatewayRFC(ctx, f.dir, execution, &input, func() error {
				t.Fatal("out-of-profile execution reached the send authorization")
				return nil
			}, f.roots)
			if err == nil || outcome.Reserved || calls.Load() != 0 {
				t.Fatalf("%s exceeds or differs from the preset: %+v %v", tc.field, outcome, err)
			}
		})
	}
	writeProbeJSON(t, f.dir, "model-preflight-grant.json", f.grant)
	observed, err := modelGatewayRFC(ctx, f.dir, execution, &input, func() error { return nil }, f.roots)
	if !errors.Is(err, errAwaitingBilling) || !observed.Determinate || observed.Draft == nil || calls.Load() != 1 {
		t.Fatalf("expected one observed draft and unknown billing: %+v %v", observed, err)
	}
	wp.Originals = nil // Reconciliation never restores raw content.
	seen, err := InspectModelGatewayRFC(ctx, f.dir, execution, &input)
	if !errors.Is(err, errAwaitingBilling) || seen.Draft == nil || calls.Load() != 1 {
		t.Fatalf("inspection repeated a send: %+v %v", seen, err)
	}
	meter, err := ModelGatewayRFCAccounting(ctx, f.dir, execution, "")
	if err != nil || meter.ReservedCostMicros == nil || meter.Billing != nil {
		t.Fatalf("missing independent bill should stay held: %+v %v", meter, err)
	}
	if meter.Observation == nil || meter.Observation.Model != "route/alias" || meter.Observation.GatewayDeploymentID != "fixture-deployment" ||
		meter.Observation.GatewayCallID != "fixture-gateway-call" {
		t.Fatalf("gateway response alias and deployment evidence did not survive accounting: %+v", meter.Observation)
	}
	bill := f.bill(t, &meter, "v02-line", 80, 64, 208)
	bill["completionId"] = "wrong"
	writeProbeJSON(t, f.dir, "bill.json", bill)
	if _, err = ModelGatewayRFCAccounting(ctx, f.dir, execution, "bill.json"); err == nil {
		t.Fatal("wrong measurement joined to execution")
	}
	bill["completionId"] = "completion-" + execution
	writeProbeJSON(t, f.dir, "bill.json", bill)
	for range 2 {
		settled, err := ModelGatewayRFCAccounting(ctx, f.dir, execution, "bill.json")
		if err != nil || settled.Status != "settled" || settled.Billing == nil || settled.ReservedCostMicros != nil || calls.Load() != 1 {
			t.Fatalf("independent bill not reconciled exactly once: %+v %v", settled, err)
		}
	}
}

func TestWP02ModelUnverifiedDeploymentStaysHeld(t *testing.T) {
	for _, tc := range []struct {
		name       string
		model      string
		deployment []string
		callID     string
	}{
		{name: "missing deployment", model: "route/alias", callID: "fixture-gateway-call"},
		{name: "wrong deployment with resolved model", model: "backend/pinned", deployment: []string{"unexpected"}, callID: "fixture-gateway-call"},
		{name: "duplicate deployment", model: "route/alias", deployment: []string{"fixture-deployment", "fixture-deployment"}, callID: "fixture-gateway-call"},
		{name: "missing call identity", model: "route/alias", deployment: []string{"fixture-deployment"}},
		{name: "wrong model", model: "other/alias", deployment: []string{"fixture-deployment"}, callID: "fixture-gateway-call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sends atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				sends.Add(1)
				for _, id := range tc.deployment {
					w.Header().Add("X-LiteLLM-Model-ID", id)
				}
				if tc.callID != "" {
					w.Header().Set("X-LiteLLM-Call-ID", tc.callID)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"object": "response", "status": "completed",
					"id": "fixture-completion", "model": tc.model,
					"output": json.RawMessage(`[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"{\"goal\":\"fixture\",\"scope\":[\"s\"],\"acceptance\":[\"a\"]}"}]}]`)})
			}))
			defer srv.Close()
			f := rfcGatewayFixture(t, srv)
			controls := f.grant["controls"].(map[string]any)
			controls["gatewayId"], controls["gatewayDeploymentId"] = "fixture-gateway", "fixture-deployment"
			controls["modelVersion"], controls["harnessVersion"] = "backend/pinned@fixture-deployment", RFCResponsesHarnessVersion
			sum := sha256.Sum256([]byte("fixture"))
			wp := &RFCModelContext{AdmissionSHA256: strings.Repeat("d", 64), Endpoint: srv.URL + "/v1/responses", Deployment: "backend/pinned", LimitMicros: 3840,
				Originals: []RFCModelOriginal{{ID: "doc", Version: "v1", Source: "fixture:doc", SHA256: hex.EncodeToString(sum[:]), Body: "fixture"}}}
			input := RFCModelInput{ProjectID: "github-10", Generation: 2, Owner: "owner", SourceSHA256: strings.Repeat("c", 64), Title: "fixture", WP02: wp}
			f.grant["rfc"] = map[string]any{"projectId": input.ProjectID, "generation": input.Generation, "admissionSHA256": wp.AdmissionSHA256}
			writeProbeJSON(t, f.dir, "model-preflight-grant.json", f.grant)
			execution := "rfc-" + strings.Repeat("e", 64) + "-1"
			for range 2 {
				outcome, err := modelGatewayRFC(context.Background(), f.dir, execution, &input, func() error { return nil }, f.roots)
				if err == nil || outcome.Status != "route_mismatch" || !outcome.Reserved || outcome.Determinate || outcome.Draft != nil || sends.Load() != 1 {
					t.Fatalf("unverified response lost its reservation or became a draft: %+v %v sends=%d", outcome, err, sends.Load())
				}
			}
		})
	}
}

func TestWP02ModelMissingResponseStaysHeld(t *testing.T) {
	var sends atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	f := rfcGatewayFixture(t, srv)
	sum := sha256.Sum256([]byte("fixture"))
	wp := &RFCModelContext{AdmissionSHA256: strings.Repeat("d", 64), Endpoint: srv.URL + "/v1/responses", Deployment: "backend/pinned", LimitMicros: 3840,
		Originals: []RFCModelOriginal{{ID: "doc", Version: "v1", Source: "fixture:doc", SHA256: hex.EncodeToString(sum[:]), Body: "fixture"}}}
	input := RFCModelInput{ProjectID: "github-10", Generation: 2, Owner: "owner", SourceSHA256: strings.Repeat("c", 64), Title: "fixture", WP02: wp}
	f.grant["rfc"] = map[string]any{"projectId": input.ProjectID, "generation": input.Generation, "admissionSHA256": wp.AdmissionSHA256}
	writeProbeJSON(t, f.dir, "model-preflight-grant.json", f.grant)
	execution := "rfc-" + strings.Repeat("c", 64) + "-1"
	for range 2 {
		o, err := modelGatewayRFC(context.Background(), f.dir, execution, &input, func() error { return nil }, f.roots)
		if !errors.Is(err, errAwaitingBilling) || !o.Reserved || o.Determinate || sends.Load() != 1 {
			t.Fatalf("unknown outcome lost reservation or retried: %+v %v sends=%d", o, err, sends.Load())
		}
	}
}
