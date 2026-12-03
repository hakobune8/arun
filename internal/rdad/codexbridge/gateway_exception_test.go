// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestReviewedWebSocketMeasurement(t *testing.T) {
	root := rdadtest.PrivateTempDir(t)
	dir := filepath.Join(root, "upstream")
	countDir := filepath.Join(root, "upstream-count")
	for _, d := range []string{dir, countDir} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s := SendReservation{Phase: "pilot", Execution: testID, RequestSHA256: strings.Repeat("a", 64), Attempt: 1, Generation: 1, Reserved: 12, Model: "sample", Input: 7, MaxOutput: 5}
	p := ProviderReceipt{s.RequestSHA256, "response", "call", Usage{7, 2, 1}}
	e := gatewayException{Protocol: "staips-responses-websocket-v1", Reservation: s, PriceVersion: "price", CLIOutputSHA256: strings.Repeat("c", 64)}
	e.Binding.ExecutionID = testID
	e.Binding.GatewayCallID = "call"
	e.Binding.GatewayTraceID = "trace"
	e.Binding.KeyAlias = "runner"
	e.Binding.Team = "team"
	e.Binding.Credential = "credential"
	e.Binding.BillingKey = "key"
	e.Gateway.RequestID = "call"
	e.Gateway.Session = "trace"
	e.Gateway.KeyAlias = "runner"
	e.Gateway.Team = "team"
	e.Gateway.Credential = "credential"
	e.Gateway.Model = "openai/sample"
	e.Gateway.Status = "Success"
	e.Gateway.TokensDisplay = "0 ( 0 + 0 )"
	e.Terminal = json.RawMessage(`{"type":"response.completed","response":{"id":"response","status":"completed","model":"sample","completed_at":86400,"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9,"input_tokens_details":{"cached_tokens":1,"cache_write_tokens":2,"cache_write_tokens_details":{"ttl_30m_tokens":2,"ttl_12h_tokens":0}}}}}`)
	e.Billing.Day = "1970-01-02"
	e.Billing.BeforeKey = "key"
	e.Billing.AfterKey = "key"
	csv := "start_time_iso,end_time_iso,amount_value,amount_currency\n1970-01-02T00:00:00,1970-01-03T00:00:00,"
	e.Billing.BeforeCSV = csv + "0.1,usd"
	e.Billing.AfterCSV = csv + "0.100000039,usd"
	e.Billing.InputNanoUSD = 2
	e.Billing.CachedNanoUSD = 1
	e.Billing.Write30mNanoUSD = 5
	e.Billing.OutputNanoUSD = 10
	fin := FinanceReceipt{Operation: "one", ExecutionID: testID, RequestSHA256: s.RequestSHA256, Attempt: 1, Generation: 1, Phase: "pilot", PriceVersion: "price", MaxJPY: 5, MaxTokens: 12}
	if err := recordJSON(filepath.Join(dir, "finance.json"), fin); err != nil {
		t.Fatal(err)
	}
	if err := recordJSON(filepath.Join(countDir, "count.json"), inputCount{s.RequestSHA256, 7}); err != nil {
		t.Fatal(err)
	}
	zero := int64(0)
	raw, _ := json.Marshal(GatewayReceipt{"call", &zero, &zero})
	if err := publish(filepath.Join(dir, "gateway-"+digest(raw)+".json"), raw); err != nil {
		t.Fatal(err)
	}
	cli := Output{CLIOutputSHA256: e.CLIOutputSHA256}
	if err := checkGatewayMeasurement(dir, &s, &p, &cli); err == nil {
		t.Fatal("strict gateway accepted unexplained zeros")
	}
	if err := e.check(dir, &s, &p); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*gatewayException){
		"foreign trace":       func(x *gatewayException) { x.Gateway.Session = "other" },
		"foreign route":       func(x *gatewayException) { x.Gateway.Credential = "other" },
		"foreign job":         func(x *gatewayException) { x.Reservation.Generation++ },
		"wrong cost":          func(x *gatewayException) { x.Billing.OutputNanoUSD++ },
		"different day":       func(x *gatewayException) { x.Billing.Day = "1970-01-01" },
		"foreign billing key": func(x *gatewayException) { x.Billing.AfterKey = "other" },
		"ambiguous export":    func(x *gatewayException) { x.Billing.AfterCSV += "\n" + strings.Split(x.Billing.AfterCSV, "\n")[1] },
		"wrong pricing":       func(x *gatewayException) { x.PriceVersion = "other" },
		"missing cache detail": func(x *gatewayException) {
			x.Terminal = json.RawMessage(strings.Replace(string(x.Terminal), "ttl_12h_tokens", "other", 1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := e
			mutate(&changed)
			if changed.check(dir, &s, &p) == nil {
				t.Fatal("invalid operation accepted")
			}
		})
	}
	if err := recordJSON(filepath.Join(dir, "technical-exception.json"), e); err != nil {
		t.Fatal(err)
	}
	if err := checkGatewayMeasurement(dir, &s, &p, &cli); err != nil {
		t.Fatal(err)
	}
	if err := checkGatewayMeasurement(dir, &s, &p, &Output{}); err == nil {
		t.Fatal("different CLI accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "gateway.json")); !os.IsNotExist(err) {
		t.Fatal("unexpected gateway settlement")
	}
	if err := publish(filepath.Join(dir, "gateway-other.json"), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := checkGatewayMeasurement(dir, &s, &p, &cli); err == nil {
		t.Fatal("other discrepant observation ignored")
	}
}
