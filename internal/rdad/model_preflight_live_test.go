package rdad

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/llm"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

type liveProbeTest struct {
	dir   string
	roots *x509.CertPool
	grant map[string]any
}

func installLiveProbeTest(t *testing.T, srv *httptest.Server) *liveProbeTest {
	t.Helper()
	dir := rdadtest.PrivateTempDir(t)
	key := filepath.Join(dir, "test-key")
	if err := os.WriteFile(key, []byte("key-not-for-the-ledger"), 0o600); err != nil {
		t.Fatal(err)
	}
	evidence := []byte("synthetic upstream bound")
	if err := os.WriteFile(filepath.Join(dir, "model-preflight-controls.evidence"), evidence, 0o600); err != nil {
		t.Fatal(err)
	}
	grant := map[string]any{
		"directory": dir, "workPackage": "WP-01", "environment": "rancher-desktop", "goal": "model-goal", "owner": "owner", "operator": "operator",
		"executions": []string{"one", "two", "three"}, "contractSHA256": strings.Repeat("b", 64), "provider": "stapis-k3s", "keyFile": key,
		"model": "route/alias", "resolvedModel": "backend/pinned", "endpoint": srv.URL + "/v1/chat/completions",
		"expires": time.Now().Add(time.Hour).UTC(), "maxCalls": 3, "maxTokens": 24, "maxSeconds": 30, "inputTokenCap": 4, "outputTokenCap": 4, "timeoutSeconds": 5,
		"billingSource": "meter", "billingCorrelation": "execution_policy", "pricing": map[string]any{"version": "v1", "source": "tariff", "currency": "JPY", "maxCostMicros": 36,
			"inputMicrosPerMillion": 1000000, "outputMicrosPerMillion": 2000000, "gpuMode": "not_applicable"},
		"controls": map[string]any{"source": "gateway-admin", "evidenceSHA256": fmt.Sprintf("%x", sha256.Sum256(evidence)), "maxAttempts": 1,
			"inputTokenCap": 4, "outputTokenCap": 4, "timeoutSeconds": 5},
	}
	writeProbeJSON(t, dir, "model-preflight-grant.json", grant)
	writeProbeJSON(t, dir, "model-preflight-ledger.json", map[string]any{"policySHA256": "", "calls": []any{}})
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return &liveProbeTest{dir: dir, roots: roots, grant: grant}
}

func (f *liveProbeTest) run(id, bill string) (PreflightResult, error) {
	return modelGatewayPreflight(context.Background(), f.dir, id, bill, f.roots)
}

func (f *liveProbeTest) bill(t *testing.T, r *PreflightResult, line string, input, output, amount int) map[string]any {
	t.Helper()
	raw := []byte("synthetic disjoint meter evidence: " + line)
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	if err := os.WriteFile(filepath.Join(f.dir, "model-preflight-bill-"+r.Execution+"-"+digest+".evidence"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]any{"executionId": r.Execution, "policySHA256": r.Policy, "lineId": line, "source": "meter", "attribution": "individual", "tariffVersion": "v1",
		"currency": "JPY", "completionId": "completion-" + r.Execution, "inputTokens": input, "outputTokens": output,
		"amountMicros": amount, "evidenceSHA256": digest}
}

func writeLiveProbeResponse(w http.ResponseWriter, id string, input, output int, content string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "completion-" + id, "model": "backend/pinned",
		"choices": []llm.Choice{{Message: llm.Message{Content: content}}}, "usage": map[string]int{"prompt_tokens": input, "completion_tokens": output, "total_tokens": input + output}})
}

func TestModelGatewayPreflightReservesBeforeSendAndSettlesOnce(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var sends atomic.Int32
	var fixture *liveProbeTest
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		id := req.Header.Get("X-ARUN-Execution-ID")
		if sends.Add(1) == 1 {
			var request struct {
				Model               string `json:"model"`
				MaxCompletionTokens int    `json:"max_completion_tokens"`
			}
			var ledger probeLedger
			err := readPreflight(filepath.Join(fixture.dir, "model-preflight-ledger.json"), &ledger)
			if err != nil || ledger.Policy != req.Header.Get("X-ARUN-Policy-SHA256") || len(ledger.Calls) != 1 ||
				ledger.Calls[0].Execution != id || ledger.Calls[0].Observation != nil || ledger.Calls[0].Billing != nil ||
				json.NewDecoder(req.Body).Decode(&request) != nil || request.Model != "route/alias" || request.MaxCompletionTokens != 4 {
				t.Errorf("send preceded a matching durable reservation: %v", err)
			}
			close(entered)
			<-release
		}
		writeLiveProbeResponse(w, id, 3, 1, "output-not-for-the-ledger")
	}))
	defer srv.Close()
	fixture = installLiveProbeTest(t, srv)
	type outcome struct {
		r   PreflightResult
		err error
	}
	done := make(chan outcome, 1)
	go func() { r, err := fixture.run("one", ""); done <- outcome{r, err} }()
	select {
	case <-entered:
	case outcome := <-done:
		close(release)
		t.Fatalf("first request not sent: %v", outcome.err)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("timed out waiting for gateway")
	}
	for _, id := range []string{"one", "two"} {
		if _, err := fixture.run(id, ""); !errors.Is(err, ErrBusy) {
			t.Errorf("concurrent %s: %v", id, err)
		}
	}
	close(release)
	first := <-done
	r := first.r
	if !errors.Is(first.err, errAwaitingBilling) || r.Status != "awaiting_billing" || r.ReservedCostMicros == nil || *r.ReservedCostMicros != 12 ||
		r.EstimatedCostMicros != "5" || r.Observation == nil || !r.Observation.Usable || r.Billing != nil {
		t.Fatalf("response treated as a bill or missing reservation: %+v %v", r, first.err)
	}
	raw, err := os.ReadFile(filepath.Join(fixture.dir, "model-preflight-ledger.json"))
	if err != nil || strings.Contains(string(raw), "not-for-the-ledger") {
		t.Fatal("sensitive content persisted or missing ledger")
	}
	if r, err := fixture.run("one", ""); !errors.Is(err, errAwaitingBilling) || r.Billing != nil {
		t.Fatalf("replay: %+v %v", r, err)
	}
	if _, err := fixture.run("two", ""); err == nil || sends.Load() != 1 {
		t.Fatal("sent while independent bill outstanding")
	}
	bill := fixture.bill(t, &r, "line-1", 3, 1, 5)
	for field, invalid := range map[string]any{"executionId": "two", "policySHA256": "different", "source": "tariff", "tariffVersion": "v2", "currency": "USD",
		"completionId": "other", "inputTokens": 4, "amountMicros": nil, "evidenceSHA256": strings.Repeat("0", 64)} {
		value := bill[field]
		bill[field] = invalid
		writeProbeJSON(t, fixture.dir, "bill.json", bill)
		if got, err := fixture.run("one", "bill.json"); err == nil || got.Billing != nil {
			t.Fatalf("accepted wrong billing %s", field)
		}
		bill[field] = value
	}
	writeProbeJSON(t, fixture.dir, "bill.json", bill)
	for _, record := range []string{"bill.json", "", "bill.json"} {
		got, err := fixture.run("one", record)
		if err != nil || got.Status != "settled" || got.Billing == nil || got.Billing.LineID != "line-1" || got.ReservedCostMicros != nil || sends.Load() != 1 {
			t.Fatalf("one-time settlement: %+v %v", got, err)
		}
	}
	second, err := fixture.run("two", "")
	if !errors.Is(err, errAwaitingBilling) || sends.Load() != 2 {
		t.Fatalf("funded next reservation: %+v %v", second, err)
	}
	writeProbeJSON(t, fixture.dir, "bill.json", fixture.bill(t, &second, "line-1", 3, 1, 5))
	if got, err := fixture.run("two", "bill.json"); err == nil || got.Billing != nil {
		t.Fatal("same independent billing line applied to two executions")
	}
}

func TestModelGatewayPreflightRetainsOverruns(t *testing.T) {
	for _, stage := range []string{"gateway observation", "independent bill"} {
		t.Run(stage, func(t *testing.T) {
			input := 3
			if stage == "gateway observation" {
				input = 14
			}
			var sends atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				sends.Add(1)
				writeLiveProbeResponse(w, "one", input, 0, "")
			}))
			defer srv.Close()
			f := installLiveProbeTest(t, srv)
			r, err := f.run("one", "")
			if r.Observation == nil || r.Observation.Usage == nil || r.Observation.Usage.Input == nil || *r.Observation.Usage.Input != input || r.Observation.Usable || r.Billing != nil {
				t.Fatalf("lost empty completion's usage: %+v %v", r, err)
			}
			if stage == "gateway observation" {
				if !errors.Is(err, errProbeOverrun) || r.Status != "over_budget" {
					t.Fatalf("did not flag observed overrun: %+v %v", r, err)
				}
				if blocked, err := f.run("two", ""); !errors.Is(err, errProbeOverrun) || blocked.Status != "blocked_by_overrun" {
					t.Fatal("pending overrun allowed a new execution")
				}
			} else if !errors.Is(err, errAwaitingBilling) {
				t.Fatalf("in-budget tokens: %+v %v", r, err)
			}
			bill := f.bill(t, &r, "one-line", input, 0, input)
			amount := big.NewInt(int64(input))
			if stage == "independent bill" {
				amount.Lsh(big.NewInt(1), 100)
				bill["amountMicros"] = amount
			}
			writeProbeJSON(t, f.dir, "bill.json", bill)
			for _, file := range []string{"bill.json", "bill.json", ""} {
				got, err := f.run("one", file)
				if !errors.Is(err, errProbeOverrun) || got.Billing == nil || got.Billing.AmountMicros.Cmp(amount) != 0 || !got.NoCompletion {
					t.Fatalf("lost billed overrun: %+v %v", got, err)
				}
			}
			next, err := f.run("two", "")
			if !errors.Is(err, errProbeOverrun) || next.OverrunExecution != "one" || sends.Load() != 1 {
				t.Fatalf("sent after reconciled overrun: %+v %v", next, err)
			}
		})
	}
}

func TestModelGatewayPreflightRejectsBeforeSending(t *testing.T) {
	for _, missing := range []string{"ledger", "evidence", "funds", "upstream retry bound", "approved execution", "key"} {
		t.Run(missing, func(t *testing.T) {
			var sends atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { sends.Add(1) }))
			defer srv.Close()
			f := installLiveProbeTest(t, srv)
			path := filepath.Join(f.dir, "model-preflight-ledger.json")
			id := "one"
			switch missing {
			case "ledger":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "evidence":
				if err := os.WriteFile(filepath.Join(f.dir, "model-preflight-controls.evidence"), []byte("wrong"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "funds":
				f.grant["pricing"].(map[string]any)["maxCostMicros"] = 11
			case "upstream retry bound":
				f.grant["controls"].(map[string]any)["maxAttempts"] = 2
			case "approved execution":
				id = "not-in-grant"
			case "key":
				if err := os.Remove(f.grant["keyFile"].(string)); err != nil {
					t.Fatal(err)
				}
			}
			writeProbeJSON(t, f.dir, "model-preflight-grant.json", f.grant)
			if _, err := f.run(id, ""); err == nil || sends.Load() != 0 {
				t.Fatalf("sent despite incomplete grant: %v", err)
			}
			var ledger probeLedger
			err := readPreflight(path, &ledger)
			if missing == "ledger" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatal("missing shared ledger recreated")
				}
			} else if err != nil || len(ledger.Calls) != 0 || ledger.Policy != "" {
				t.Fatal("preflight refusal consumed a reservation")
			}
		})
	}
}

func TestModelGatewayPreflightUnknownResponseKeepsReservation(t *testing.T) {
	var sends atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		// A successful HTTP status with a response attributed to another
		// execution is not a usable model observation.
		w.Header().Set("X-ARUN-Execution-ID", "different")
		writeLiveProbeResponse(w, "different", 2, 1, "wrong execution")
	}))
	defer srv.Close()
	f := installLiveProbeTest(t, srv)
	r, err := f.run("one", "")
	if !errors.Is(err, errAwaitingBilling) || r.Observation == nil || r.Observation.Determinate || r.Observation.Usage != nil || r.Billing != nil {
		t.Fatalf("associated a mismatched observation: %+v %v", r, err)
	}
	if _, err := f.run("two", ""); err == nil || sends.Load() != 1 {
		t.Fatal("sent while outcome unresolved")
	}
	b := f.bill(t, &r, "line", 2, 1, 4)
	writeProbeJSON(t, f.dir, "bill.json", b)
	if got, err := f.run("one", "bill.json"); err == nil || got.Status != "awaiting_usage" || got.Billing == nil ||
		got.Billing.AmountMicros.Cmp(big.NewInt(4)) != 0 || got.ReservedCostMicros != nil || got.ReservedMillis != 5000 {
		t.Fatalf("lost known charge or released unknown duration: %+v %v", got, err)
	}
	b["elapsedMillis"] = 0
	writeProbeJSON(t, f.dir, "bill.json", b)
	if got, err := f.run("one", "bill.json"); err == nil || got.Billing == nil || got.Billing.ElapsedMillis != nil || got.ReservedMillis != 5000 {
		t.Fatalf("zero elapsed erased held duration: %+v %v", got, err)
	}
	b["elapsedMillis"] = 125
	writeProbeJSON(t, f.dir, "bill.json", b)
	for _, record := range []string{"bill.json", ""} {
		if got, err := f.run("one", record); err == nil || got.Status != "completion_unknown" || got.Billing == nil || got.EstimatedCostMicros != "4" || sends.Load() != 1 {
			t.Fatalf("wrong post-recovery outcome: %+v %v", got, err)
		}
	}
}

func TestModelGatewayPreflightBlocksChangedResolvedModel(t *testing.T) {
	var sends atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		_, _ = w.Write([]byte(`{"id":"completion-one","model":"route/alias","choices":[{"message":{"content":"OK"}}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
	}))
	defer srv.Close()
	f := installLiveProbeTest(t, srv)
	r, err := f.run("one", "")
	if err == nil || r.Status != "route_mismatch" || r.Observation == nil || r.Observation.Usable {
		t.Fatalf("accepted alias as pinned resolved model: %+v %v", r, err)
	}
	bill := f.bill(t, &r, "meter-1", 2, 1, 4)
	bill["elapsedMillis"] = 100
	writeProbeJSON(t, f.dir, "bill.json", bill)
	if got, err := f.run("one", "bill.json"); err == nil || got.Status != "route_mismatch" || got.Billing == nil {
		t.Fatalf("mismatched route was cleared or charge discarded: %+v %v", got, err)
	}
	if got, err := f.run("two", ""); err == nil || got.Status != "blocked_by_route" || got.RouteViolationExecution != "one" || sends.Load() != 1 {
		t.Fatalf("resent using changed route: %+v %v", got, err)
	}
}

func TestModelGatewayPreflightRequiresIndependentGPUUsage(t *testing.T) {
	var sends atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		writeLiveProbeResponse(w, "one", 2, 1, "OK")
	}))
	defer srv.Close()
	f := installLiveProbeTest(t, srv)
	price := f.grant["pricing"].(map[string]any)
	price["gpuMode"], price["gpuMicrosPerHour"], price["gpuCallMillisCap"], price["gpuGoalMillisCap"], price["maxCostMicros"] = "separate", 3600000, 100, 190, 300
	f.grant["controls"].(map[string]any)["gpuCallMillisCap"] = 100
	writeProbeJSON(t, f.dir, "model-preflight-grant.json", f.grant)
	r, err := f.run("one", "")
	if !errors.Is(err, errAwaitingBilling) || r.EstimatedCostMicros != "" || r.ReservedCostMicros == nil || *r.ReservedCostMicros != 112 || r.ReservedGPUMillis == nil || *r.ReservedGPUMillis != 100 {
		t.Fatalf("GPU reservation before billing: %+v %v", r, err)
	}
	bill := f.bill(t, &r, "gpu-line", 2, 1, 100)
	writeProbeJSON(t, f.dir, "bill.json", bill)
	if got, err := f.run("one", "bill.json"); err == nil || got.Status != "awaiting_usage" || got.Billing == nil ||
		got.Billing.GPUMillis != nil || got.Billing.AmountMicros.Cmp(big.NewInt(100)) != 0 || got.EstimatedCostMicros != "" ||
		got.ReservedCostMicros != nil || got.ReservedGPUMillis == nil || *got.ReservedGPUMillis != 100 {
		t.Fatalf("unknown allocated GPU lost its reservation: %+v %v", got, err)
	}
	bill["gpuMillis"] = 110
	writeProbeJSON(t, f.dir, "bill.json", bill)
	if got, err := f.run("one", "bill.json"); !errors.Is(err, errProbeOverrun) || got.Billing == nil || *got.Billing.GPUMillis != 110 || got.EstimatedCostMicros != "114" {
		t.Fatalf("lost confirmed GPU excess: %+v %v", got, err)
	}
	if got, err := f.run("two", ""); !errors.Is(err, errProbeOverrun) || got.Status != "blocked_by_overrun" || sends.Load() != 1 {
		t.Fatal("sent after GPU overrun")
	}
}

func TestModelGatewayPreflightExclusiveBillingWindows(t *testing.T) {
	// The gateway rounds elapsed time up to a millisecond. Close the
	// synthetic collection window after that instant on fast filesystems.
	endWindow := func(t *testing.T, r *PreflightResult) time.Time {
		t.Helper()
		if r.ReservedAt == nil || r.Observation == nil {
			t.Fatal("no reservation or observation for billing window")
		}
		if delay := time.Until(r.ReservedAt.Add(time.Duration(r.Observation.ElapsedMillis) * time.Millisecond)); delay > 0 {
			time.Sleep(delay)
		}
		return time.Now().UTC()
	}
	for _, attribution := range []string{"period_comparison", "attributed_window"} {
		t.Run(attribution, func(t *testing.T) {
			var sends atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				sends.Add(1)
				writeLiveProbeResponse(w, req.Header.Get("X-ARUN-Execution-ID"), 3, 1, "OK")
			}))
			defer srv.Close()
			f := installLiveProbeTest(t, srv)
			f.grant["billingCorrelation"] = "exclusive_credential"
			writeProbeJSON(t, f.dir, "model-preflight-grant.json", f.grant)
			windowStart := time.Now().UTC().Add(-time.Second)
			one, err := f.run("one", "")
			if !errors.Is(err, errAwaitingBilling) || one.EstimatedCostMicros != "5" {
				t.Fatalf("initial metering: %+v %v", one, err)
			}
			// These are period deltas. The provider's billing stream has no
			// per-request completion ID, token counters or execution duration.
			bill := f.bill(t, &one, "window-1", 3, 1, 5)
			for _, field := range []string{"completionId", "inputTokens", "outputTokens"} {
				delete(bill, field)
			}
			bill["attribution"] = attribution
			if attribution == "period_comparison" {
				bill["windowStart"], bill["windowEnd"] = windowStart, endWindow(t, &one)
				writeProbeJSON(t, f.dir, "bill.json", bill)
				for _, file := range []string{"bill.json", "", "bill.json"} {
					got, err := f.run("one", file)
					if !errors.Is(err, errAwaitingBilling) || got.Status != "awaiting_billing" || got.Comparison == nil || got.Billing != nil || got.ReservedCostMicros == nil || *got.ReservedCostMicros != 12 || got.EstimatedCostMicros != "5" {
						t.Fatalf("matched but unattributed delta released money: %+v %v", got, err)
					}
				}
				if _, err := f.run("two", ""); err == nil || sends.Load() != 1 {
					t.Fatal("new send followed a shared period estimate")
				}
				// A later, independently isolated meter observation can settle
				// the charge while preserving the original period comparison.
				confirmed := f.bill(t, &one, "isolated-source", 3, 1, 5)
				for _, field := range []string{"completionId", "inputTokens", "outputTokens"} {
					delete(confirmed, field)
				}
				confirmed["attribution"], confirmed["upstreamIsolationRef"] = "attributed_window", "provider-isolation"
				confirmed["windowStart"], confirmed["windowEnd"] = bill["windowStart"], bill["windowEnd"]
				writeProbeJSON(t, f.dir, "strong.json", confirmed)
				got, err := f.run("one", "strong.json")
				if err != nil || got.Billing == nil || got.Comparison == nil || got.Billing.EvidenceSHA256 == got.Comparison.EvidenceSHA256 || sends.Load() != 1 {
					t.Fatalf("independent evidence lost original comparison: %+v %v", got, err)
				}
				return
			}
			windowEnd := endWindow(t, &one)
			bill["windowStart"], bill["windowEnd"] = windowStart, windowEnd
			bill["upstreamIsolationRef"] = "provider-dedicated-credential"
			for _, field := range []string{"upstreamIsolationRef", "windowStart", "windowEnd"} {
				saved := bill[field]
				delete(bill, field)
				writeProbeJSON(t, f.dir, "bill.json", bill)
				if got, err := f.run("one", "bill.json"); err == nil || got.Billing != nil {
					t.Fatalf("missing %s released the reservation: %+v %v", field, got, err)
				}
				bill[field] = saved
			}
			for _, end := range []time.Time{windowStart.Add(time.Millisecond), time.Now().UTC().Add(time.Hour)} {
				bill["windowEnd"] = end
				writeProbeJSON(t, f.dir, "bill.json", bill)
				if got, err := f.run("one", "bill.json"); err == nil || got.Billing != nil {
					t.Fatalf("wrong observation period released reservation: %+v %v", got, err)
				}
			}
			bill["windowEnd"] = windowEnd
			writeProbeJSON(t, f.dir, "bill.json", bill)
			if got, err := f.run("one", "bill.json"); err != nil || got.Billing == nil || got.Status != "settled" || got.EstimatedCostMicros != "5" {
				t.Fatalf("dedicated window not settled: %+v %v", got, err)
			}
			secondStart := time.Now().UTC()
			two, err := f.run("two", "")
			if !errors.Is(err, errAwaitingBilling) || sends.Load() != 2 {
				t.Fatalf("second call not funded: %v", err)
			}
			bill = f.bill(t, &two, "window-2", 3, 1, 5)
			for _, field := range []string{"completionId", "inputTokens", "outputTokens"} {
				delete(bill, field)
			}
			bill["attribution"], bill["upstreamIsolationRef"] = "attributed_window", "provider-dedicated-credential"
			bill["windowStart"], bill["windowEnd"] = windowStart, endWindow(t, &two)
			writeProbeJSON(t, f.dir, "bill.json", bill)
			if got, err := f.run("two", "bill.json"); err == nil || got.Billing != nil {
				t.Fatalf("overlapping windows counted twice: %+v %v", got, err)
			}
			bill["windowStart"] = secondStart
			writeProbeJSON(t, f.dir, "bill.json", bill)
			for _, file := range []string{"bill.json", ""} {
				if got, err := f.run("two", file); err != nil || got.Status != "settled" || got.Billing == nil || sends.Load() != 2 {
					t.Fatalf("disjoint windows: %+v %v", got, err)
				}
			}
		})
	}
}
