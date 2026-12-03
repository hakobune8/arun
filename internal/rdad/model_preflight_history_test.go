package rdad

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
)

func historyDigest(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func readHistoryFile(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeHistoryFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Install the same operator inputs that the ordinary CLI reads for a revision.
// Both the normalized rejection and its underlying gateway audit are pinned.
func installHistoryRevision(t *testing.T, f *liveProbeTest, old *PreflightResult, grant *gatewayGrant, maxReservation int64, fault string) []byte {
	t.Helper()
	archive := readHistoryFile(t, f.dir, "model-preflight-ledger.json")
	hash := historyDigest(archive)
	writeHistoryFile(t, f.dir, "model-preflight-ledger-"+hash+".json", archive)
	name, controls, rejection := "model-preflight-successor.json", "model-preflight-successor-controls.evidence", "model-preflight-rejection.evidence"
	if grant.MaxCalls == 3 {
		name, controls, rejection = "model-preflight-revision-3.json", "model-preflight-revision-3-controls.evidence", "model-preflight-revision-3-rejection.evidence"
	}
	evidence := []byte("operator-confirmed effective controls for " + grant.Executions[0])
	grant.Controls.EvidenceSHA256 = historyDigest(evidence)
	writeHistoryFile(t, f.dir, controls, evidence)
	o := old.Observation
	requestID := o.GatewayCallID
	if fault == "mismatched audit" {
		requestID = "another-call"
	}
	raw := []byte(fmt.Sprintf(`{"executionId":%q,"requestId":%q,"responseHTTP":%d,"modelResponseReceived":false,"gatewayAttemptedRetries":0}`, old.Execution, requestID, o.HTTPStatus))
	rawHash := historyDigest(raw)
	writeHistoryFile(t, f.dir, "model-preflight-audit-"+rawHash+".evidence", raw)
	writeProbeJSON(t, f.dir, rejection, rejectionEvidence{ExecutionID: old.Execution, PolicySHA256: old.Policy, GatewayCallID: o.GatewayCallID,
		HTTPStatus: o.HTTPStatus, Outcome: "terminal_rejection", Source: "operator gateway audit", SourceSHA256: rawHash})
	wrapper := map[string]any{"previousPolicySHA256": old.Policy, "previousLedgerSHA256": hash, "previousExecutionId": old.Execution,
		"approvalRef": "owner-approved-" + grant.Executions[0], "auditSHA256": historyDigest(readHistoryFile(t, f.dir, rejection)), "grant": grant}
	if grant.MaxCalls == 3 {
		wrapper["protocol"], wrapper["maxReservationMicros"] = "responses", maxReservation
		switch fault {
		case "wrong protocol":
			wrapper["protocol"] = "chat"
		case "insufficient per-call authorization":
			wrapper["maxReservationMicros"] = maxReservation - 1
		case "numbering gap":
			name = "model-preflight-revision-4.json"
		case "substituted archive":
			writeHistoryFile(t, f.dir, "model-preflight-ledger-"+hash+".json", []byte(`{"calls":[]}`))
		}
	}
	writeProbeJSON(t, f.dir, name, wrapper)
	return archive
}

func TestModelGatewayPreflightThirdExecution(t *testing.T) {
	for _, scenario := range []string{"full history", "missing r2 authorization", "missing r2 claim", "substituted archive", "numbering gap",
		"wrong protocol", "insufficient per-call authorization", "mismatched audit"} {
		t.Run(scenario, func(t *testing.T) {
			var sends atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				id := r.Header.Get("X-ARUN-Execution-ID")
				w.Header().Set("X-LiteLLM-Call-ID", "gateway-"+id)
				switch id {
				case "first", "second":
					if r.URL.Path != "/v1/chat/completions" {
						t.Errorf("historical path %s", r.URL.Path)
					}
					status := http.StatusForbidden
					if id == "second" {
						status = http.StatusUnauthorized
					}
					http.Error(w, "terminal gateway rejection", status)
				case "third":
					if r.URL.Path != "/v1/responses" {
						t.Errorf("third path %s", r.URL.Path)
					}
					_, _ = w.Write([]byte(`{"object":"response","id":"resp_third","model":"backend/pinned","status":"completed","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`))
				default:
					t.Errorf("unapproved request %q", id)
				}
			}))
			defer server.Close()
			f := installLiveProbeTest(t, server)
			f.grant["executions"], f.grant["maxCalls"], f.grant["maxTokens"], f.grant["maxSeconds"] = []string{"first"}, 1, 8, 5
			f.grant["pricing"].(map[string]any)["maxCostMicros"] = 100
			grantPath := writeProbeJSON(t, f.dir, "model-preflight-grant.json", f.grant)
			first, err := f.run("first", "")
			if !errors.Is(err, errAwaitingBilling) || first.Observation == nil || first.Observation.HTTPStatus != 403 {
				t.Fatalf("first: %+v %v", first, err)
			}
			var grant gatewayGrant
			if err := readPreflight(grantPath, &grant); err != nil {
				t.Fatal(err)
			}
			grant.MaxCalls, grant.Executions, grant.MaxTokens, grant.MaxSeconds = 2, []string{"second"}, 16, 8
			grant.Model = "repaired-chat"
			grant.InputTokenCap, grant.OutputTokenCap, grant.TimeoutSeconds = 5, 3, 3
			grant.Controls.InputTokenCap, grant.Controls.OutputTokenCap, grant.Controls.TimeoutSeconds = 5, 3, 3
			*grant.Pricing.InputMicrosPerMillion, *grant.Pricing.OutputMicrosPerMillion = 2_000_000, 3_000_000
			installHistoryRevision(t, f, &first, &grant, 0, "")
			second, err := f.run("second", "")
			if !errors.Is(err, errAwaitingBilling) || second.Observation == nil || second.Observation.HTTPStatus != 401 || sends.Load() != 2 {
				t.Fatalf("second: %+v %v", second, err)
			}
			grant.MaxCalls, grant.Executions, grant.MaxTokens, grant.MaxSeconds = 3, []string{"third"}, 24, 12
			grant.Model, grant.Endpoint = "responses-alias", server.URL+"/v1/responses"
			grant.InputTokenCap, grant.OutputTokenCap, grant.TimeoutSeconds = 4, 4, 4
			grant.Controls.InputTokenCap, grant.Controls.OutputTokenCap, grant.Controls.TimeoutSeconds = 4, 4, 4
			*grant.Pricing.InputMicrosPerMillion, *grant.Pricing.OutputMicrosPerMillion = 3_000_000, 5_000_000
			r2Ledger := installHistoryRevision(t, f, &second, &grant, 32, scenario)
			switch scenario {
			case "missing r2 authorization":
				if err := os.Remove(filepath.Join(f.dir, "model-preflight-successor.json")); err != nil {
					t.Fatal(err)
				}
			case "missing r2 claim":
				if err := os.Remove(filepath.Join(f.dir, "model-preflight-successor.claim")); err != nil {
					t.Fatal(err)
				}
			}
			inspect := func(id string) (PreflightResult, error) {
				return modelGatewayPreflightMode(context.Background(), f.dir, id, "", f.roots, true)
			}
			preview, err := inspect("third")
			if scenario != "full history" {
				if err == nil {
					t.Fatalf("invalid history readied: %+v", preview)
				}
				if _, err := f.run("third", ""); err == nil || sends.Load() != 2 {
					t.Fatal("unexpected third dispatch")
				}
				return
			}
			if err != nil || preview.Status != "ready" || preview.ReservedCostMicros != nil || preview.GoalBalance == nil ||
				preview.GoalBalance.RemainingCostMicros != 69 || preview.GoalBalance.RemainingTokens != 8 || preview.GoalBalance.RemainingMillis != 4000 ||
				preview.GoalBalance.RemainingCalls != 1 || !bytes.Equal(readHistoryFile(t, f.dir, "model-preflight-ledger.json"), r2Ledger) {
				t.Fatalf("preview did not retain original holds (12 + 19): %+v %v", preview, err)
			}
			third, err := f.run("third", "")
			if !errors.Is(err, errAwaitingBilling) || third.Observation == nil || !third.Observation.Usable || third.GoalBalance == nil ||
				third.GoalBalance.RemainingCostMicros != 37 || third.GoalBalance.RemainingCalls != 0 || third.GoalBalance.RemainingMillis != 0 || third.GoalBalance.RemainingTokens != 0 || sends.Load() != 3 {
				t.Fatalf("third reservation (32): %+v %v", third, err)
			}
			var before, after probeLedger
			if err := json.Unmarshal(r2Ledger, &before); err != nil {
				t.Fatal(err)
			}
			current := readHistoryFile(t, f.dir, "model-preflight-ledger.json")
			if err := json.Unmarshal(current, &after); err != nil {
				t.Fatal(err)
			}
			if after.Policy != first.Policy || after.SuccessorSHA256 != second.Policy ||
				len(after.RevisionSHA256s) != 1 || after.RevisionSHA256s[0] != third.Policy || len(after.Calls) != 3 || !reflect.DeepEqual(after.Calls[:2], before.Calls) {
				t.Fatal("source policies or original execution records changed")
			}
			for _, id := range []string{"first", "second", "third"} {
				if _, err := inspect(id); err != nil {
					t.Fatal(err)
				}
				if _, err := f.run(id, ""); !errors.Is(err, errAwaitingBilling) || sends.Load() != 3 {
					t.Fatal("resubmitted a consumed execution")
				}
			}
			if _, err := f.run("fourth", ""); err == nil || sends.Load() != 3 {
				t.Fatal("unexpected fourth call")
			}
			// Settle only the new use (3*3 + 1*5) against its own tariff.
			// The first two holds and their recorded tariffs still consume 31.
			bill := f.bill(t, &third, "third-line", 3, 1, 14)
			bill["completionId"] = "resp_third"
			writeProbeJSON(t, f.dir, "third-bill.json", bill)
			for _, receipt := range []string{"third-bill.json", "third-bill.json", ""} {
				paid, err := f.run("third", receipt)
				if err != nil || paid.Status != "settled" || paid.GoalBalance == nil || paid.GoalBalance.RemainingCostMicros != 55 ||
					paid.GoalBalance.RemainingTokens != 4 || paid.GoalBalance.RemainingCalls != 0 || sends.Load() != 3 {
					t.Fatalf("settling third affected prior reservations: %+v %v", paid, err)
				}
			}
			writeHistoryFile(t, f.dir, "model-preflight-ledger.json", r2Ledger)
			if _, err := f.run("third", ""); err == nil || sends.Load() != 3 {
				t.Fatal("rollback allowed a second Responses request")
			}
		})
	}
}
