package rdad

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestResponsesProbeRequiresUsableAssistantOutput(t *testing.T) {
	const privateText = "generated-private-fixture-marker"
	const message = `[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"generated-private-fixture-marker"}]}]`
	// LiteLLM encapsulates the provider, deployment and upstream response ID
	// in standard (padded) base64, often longer than ARUN's execution IDs.
	payload := "litellm:custom_llm_provider:openai;model_id:12345678-1234-1234-1234-123456789abc;response_id:resp_" + strings.Repeat("a", 65)
	id := "resp_" + base64.StdEncoding.EncodeToString([]byte(payload))
	if len(id) <= 180 || !strings.HasSuffix(id, "=") {
		t.Fatal("expected a long, padded proxy response ID")
	}
	for _, tc := range []struct {
		name, status, output string
	}{
		{"complete", "completed", message},
		{"refused", "completed", strings.Replace(message, "output_text", "refusal", 1)},
		{"unfinished message", "completed", strings.Replace(message, "completed", "in_progress", 1)},
		{"user message", "completed", strings.Replace(message, "assistant", "user", 1)},
		{"no assistant output", "completed", `[{"type":"reasoning","summary":[]}]`},
		{"empty output", "completed", strings.Replace(message, privateText, "  ", 1)},
		{"incomplete", "incomplete", message},
		{"failed", "failed", message},
		{"queued", "queued", message},
		{"missing status", "", message},
		{"wrong model", "completed", message},
		{"upstream HTTP error", "completed", message},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sends atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				if r.URL.Path != "/v1/responses" {
					t.Errorf("wrong endpoint %q", r.URL.Path)
				}
				usage := map[string]any{"input_tokens": 3, "output_tokens": 1, "total_tokens": 4,
					"input_tokens_details": map[string]int{"cached_tokens": 1, "cache_write_tokens": 2}, "output_tokens_details": map[string]int{"reasoning_tokens": 1}}
				response := map[string]any{"object": "response", "id": id, "model": "backend/pinned", "output": json.RawMessage(tc.output), "usage": usage}
				if tc.status != "" {
					response["status"] = tc.status
				}
				if tc.name == "wrong model" {
					response["model"] = "unapproved"
				}
				if tc.name == "incomplete" {
					response["incomplete_details"] = map[string]string{"reason": "max_output_tokens"}
					delete(usage, "output_tokens")
					delete(usage, "total_tokens")
					usage["input_tokens_details"] = map[string]any{"cached_tokens": "malformed", "cache_write_tokens": 2}
				}
				w.Header().Set("X-LiteLLM-Call-ID", "gateway-response")
				if tc.name == "upstream HTTP error" {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
				_ = json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()
			fixture := installLiveProbeTest(t, server)
			fixture.grant["endpoint"] = server.URL + "/v1/responses"
			writeProbeJSON(t, fixture.dir, "model-preflight-grant.json", fixture.grant)
			first, err := fixture.run("one", "")
			o := first.Observation
			if err == nil || first.Billing != nil || first.ReservedCostMicros == nil || *first.ReservedCostMicros != 12 || o == nil ||
				o.CompletionID != id || o.GatewayCallID != "gateway-response" || o.ResponseStatus != tc.status || o.Usable != (tc.name == "complete") {
				t.Fatalf("response identity, output or financial hold: %+v %v", first, err)
			}
			if tc.name == "wrong model" {
				if first.Status != "route_mismatch" {
					t.Fatal("wrong route accepted")
				}
			} else if !errors.Is(err, errAwaitingBilling) {
				t.Fatalf("expected a financial hold: %v", err)
			}
			if o.Usage == nil || o.Usage.Input == nil || *o.Usage.Input != 3 {
				t.Fatal("lost observed input usage")
			}
			if o.Usage.CacheWriteInputTokens == nil || *o.Usage.CacheWriteInputTokens != 2 ||
				o.Usage.ReasoningOutputTokens == nil || *o.Usage.ReasoningOutputTokens != 1 {
				t.Fatal("lost valid cache-write or reasoning usage")
			}
			if tc.name == "incomplete" {
				if o.IncompleteReason != "max_output_tokens" || o.Usage.Output != nil || o.Usage.Total != nil || o.Usage.CachedInputTokens != nil {
					t.Fatal("lost partial usage or incomplete reason")
				}
			} else if o.Usage.Output == nil || *o.Usage.Output != 1 || o.Usage.Total == nil || *o.Usage.Total != 4 ||
				o.Usage.CachedInputTokens == nil || *o.Usage.CachedInputTokens != 1 {
				t.Fatal("incorrect combined usage")
			}
			if tc.name != "complete" {
				return
			}
			if repeated, err := fixture.run("one", ""); !errors.Is(err, errAwaitingBilling) || repeated.Observation.CompletionID != id || sends.Load() != 1 {
				t.Fatal("replay lost proxy identity or resent the probe")
			}
			bill := fixture.bill(t, &first, "responses-line", 3, 1, 5)
			bill["completionId"] = id
			writeProbeJSON(t, fixture.dir, "bill.json", bill)
			settled, err := fixture.run("one", "bill.json")
			if err != nil || settled.Status != "settled" || settled.Billing == nil || settled.Billing.CompletionID != id || sends.Load() != 1 {
				t.Fatalf("response billing could not match long proxy ID: %+v %v", settled, err)
			}
			raw, err := os.ReadFile(filepath.Join(fixture.dir, "model-preflight-ledger.json"))
			if err != nil || bytes.Contains(raw, []byte(privateText)) {
				t.Fatal("ledger unavailable or retained generated output")
			}
		})
	}
}
