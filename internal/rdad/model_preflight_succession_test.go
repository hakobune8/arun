package rdad

import (
	"bytes"
	"context"
	"crypto/sha256"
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

func TestModelGatewayPreflightSuccessor(t *testing.T) {
	for _, scenario := range []string{"two reservations", "shared money exhausted", "modified archive", "ambiguous original response", "audit for another gateway call"} {
		t.Run(scenario, func(t *testing.T) {
			var sends atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				switch id := r.Header.Get("X-ARUN-Execution-ID"); id {
				case "one":
					w.Header().Set("X-LiteLLM-Call-ID", "gateway-one")
					status := http.StatusForbidden
					if scenario == "ambiguous original response" {
						status = http.StatusGatewayTimeout
					}
					http.Error(w, "denied", status)
				case "two":
					writeLiveProbeResponse(w, id, 3, 1, "OK")
				default:
					t.Errorf("unexpected execution %q reached the gateway", id)
					http.Error(w, "unexpected execution", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			f := installLiveProbeTest(t, server)
			f.grant["executions"], f.grant["maxCalls"] = []string{"one"}, 1
			f.grant["maxTokens"], f.grant["maxSeconds"] = 8, 5
			grantPath := writeProbeJSON(t, f.dir, "model-preflight-grant.json", f.grant)
			original, err := f.run("one", "")
			if !errors.Is(err, errAwaitingBilling) || original.Observation == nil || original.Observation.GatewayCallID != "gateway-one" {
				t.Fatalf("original hold: %+v %v", original, err)
			}
			path := filepath.Join(f.dir, "model-preflight-ledger.json")
			previous, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			put := func(name string, data []byte) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(f.dir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			digest := func(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
			archive := "model-preflight-ledger-" + digest(previous) + ".json"
			put(archive, previous)
			var history probeLedger
			if err := readPreflight(path, &history); err != nil {
				t.Fatal(err)
			}
			var revised gatewayGrant
			if err := readPreflight(grantPath, &revised); err != nil {
				t.Fatal(err)
			}
			revised.Executions, revised.MaxCalls = []string{"two"}, 2
			revised.MaxTokens, revised.MaxSeconds = 16, 10
			revised.Model = "repaired-alias"
			if scenario == "shared money exhausted" {
				*revised.Pricing.MaxCostMicros = 23
			}
			control := []byte("approved repaired route bounds")
			revised.Controls.EvidenceSHA256 = digest(control)
			put("model-preflight-successor-controls.evidence", control)
			remoteID := "gateway-one"
			if scenario == "audit for another gateway call" {
				remoteID = "unrelated"
			}
			source := []byte(fmt.Sprintf(`{"requestId":%q,"executionId":"one","responseHTTP":403,"modelResponseReceived":false,"gatewayAttemptedRetries":0}`, remoteID))
			put("model-preflight-audit-"+digest(source)+".evidence", source)
			audit := rejectionEvidence{ExecutionID: "one", PolicySHA256: original.Policy, GatewayCallID: "gateway-one",
				HTTPStatus: 403, Outcome: "terminal_rejection", Source: "operator gateway audit", SourceSHA256: digest(source)}
			auditPath := writeProbeJSON(t, f.dir, "model-preflight-rejection.evidence", audit)
			auditData, err := os.ReadFile(auditPath)
			if err != nil {
				t.Fatal(err)
			}
			successor := probeSuccession{PreviousPolicySHA256: original.Policy, PreviousLedgerSHA256: digest(previous),
				PreviousExecutionID: "one", ApprovalRef: "owner-r2", AuditSHA256: digest(auditData), Grant: revised}
			writeProbeJSON(t, f.dir, "model-preflight-successor.json", successor)
			if scenario == "modified archive" {
				put(archive, append(append([]byte(nil), previous...), ' '))
			}

			inspect := func(id string) (PreflightResult, error) {
				return modelGatewayPreflightMode(context.Background(), f.dir, id, "", f.roots, true)
			}
			preview, err := inspect("two")
			if scenario != "two reservations" {
				if err == nil {
					t.Fatal("unsafe successor was ready")
				}
				if _, err := f.run("two", ""); err == nil || sends.Load() != 1 {
					t.Fatal("unsafe successor sent")
				}
				return
			}
			if err != nil || preview.Status != "ready" || preview.ReservedCostMicros != nil || preview.GoalBalance == nil ||
				preview.GoalBalance.RemainingCalls != 1 || preview.GoalBalance.RemainingCostMicros != 24 || sends.Load() != 1 {
				t.Fatalf("preview after first 12-unit hold: %+v %v", preview, err)
			}
			unmodified, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(unmodified, previous) {
				t.Fatal("inspection changed the original ledger")
			}
			if _, err := f.run("other", ""); err == nil || sends.Load() != 1 {
				t.Fatal("unnamed successor admitted")
			}
			second, err := f.run("two", "")
			if !errors.Is(err, errAwaitingBilling) || second.Observation == nil || !second.Observation.Usable || second.Policy == original.Policy ||
				second.GoalBalance == nil || second.GoalBalance.RemainingCalls != 0 || second.GoalBalance.RemainingCostMicros != 12 ||
				second.GoalBalance.RemainingTokens != 0 || second.GoalBalance.RemainingMillis != 0 || sends.Load() != 2 {
				t.Fatalf("two held executions: %+v %v", second, err)
			}
			var now probeLedger
			if err := readPreflight(path, &now); err != nil {
				t.Fatal(err)
			}
			if now.Policy != original.Policy || now.SuccessorSHA256 != second.Policy || len(now.Calls) != 2 || !reflect.DeepEqual(now.Calls[0], history.Calls[0]) {
				t.Fatal("lost original reservation or successor authorization")
			}
			for _, id := range []string{"one", "two"} {
				if _, err := inspect(id); err != nil {
					t.Fatal(err)
				}
				if _, err := f.run(id, ""); !errors.Is(err, errAwaitingBilling) || sends.Load() != 2 {
					t.Fatal("replayed an existing execution")
				}
			}
			put("model-preflight-ledger.json", previous)
			if _, err := f.run("two", ""); err == nil || sends.Load() != 2 {
				t.Fatal("rolled-back ledger reused consumed successor authorization")
			}
		})
	}
}
