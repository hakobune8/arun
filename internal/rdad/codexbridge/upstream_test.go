// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestNormalUpstreamHoldsUntilGatewayReadback(t *testing.T) {
	r, job, cli := setupReceiver(t)
	gitTest(t, filepath.Dir(r.GitDir), "init", "--bare", "-q", r.GitDir)
	job.Capabilities = append(job.Capabilities, UpstreamMeter)
	j, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Exchange, "jobs", testID+".json"), j, 0o600); err != nil {
		t.Fatal(err)
	}
	cli.JobSHA256 = digest(j)
	env, err := json.Marshal(map[string]any{"executionID": testID, "jobSHA256": cli.JobSHA256, "nonce": strings.Repeat("a", 32), "edits": job.Request.Edits})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"store": false, "model": "test", "input": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "edit\nARUN_JOB " + string(env)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := rdadtest.PrivateTempDir(t)
	count := operatorFixture(t, dir, "count")
	transport := operatorFixture(t, dir, "send")
	finance := operatorFixture(t, dir, "finance")

	var data map[string]json.RawMessage
	if err = json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	data["max_output_tokens"] = json.RawMessage("4")
	approvedBody, _ := json.Marshal(data)
	profile, err := requestProfile(approvedBody)
	if err != nil {
		t.Fatal(err)
	}
	relay := Forwarder{Receiver: r, Execution: testID, MaxOutput: 4, Counter: count, Transport: transport, Finance: finance, Model: "test", ProfileSHA256: profile}
	invoke := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		request := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(raw))
		relay.ServeHTTP(w, request)
		return w
	}
	deliver := func(context.Context, []byte) ([]byte, error) {
		original := raw
		raw = bytes.Replace(original, []byte(`"role":"user"`), []byte(`"extra":"disallowed","role":"user"`), 1)
		if got := invoke(); got.Code != 502 {
			t.Fatal("unapproved user fields reached upstream")
		}
		if _, e := os.Stat(filepath.Join(dir, "counted")); !os.IsNotExist(e) {
			t.Fatal("unapproved request counted")
		}
		raw = original
		if got := invoke(); got.Code != 200 || !strings.Contains(got.Body.String(), "resp_real_fixture") {
			t.Fatalf("forward: %d %s", got.Code, got.Body.String())
		}
		if got := invoke(); got.Code != 502 {
			t.Fatal("second upstream send allowed", got.Code)
		}
		// Forged provider facts from the builder must be ignored.
		cli.ProviderRequests = 19
		cli.ResponseID = "foreign"
		cli.ProviderUsage = Usage{Input: 999}
		return json.Marshal(cli)
	}
	if _, err = r.Receive(context.Background(), testID, deliver); err == nil {
		t.Fatal("settled before gateway observation")
	}
	if _, err = os.Stat(filepath.Join(r.Exchange, "results", testID+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("terminal result exists")
	}
	var claim SendReservation
	if err = loadJSON(filepath.Join(r.Exchange, "broker", testID, "upstream", "reservation.json"), &claim); err != nil {
		t.Fatal(err)
	}
	if claim.Execution != testID || claim.WP != job.WP || claim.Attempt != job.Request.Attempt || claim.Generation != job.Generation || claim.Reserved != job.Reserved {
		t.Fatalf("unbound reservation: %+v", claim)
	}
	var zero int64
	if err = r.RecordGateway(testID, GatewayReceipt{"gateway-id", &zero, &zero}); err == nil {
		t.Fatal("discrepant gateway settled")
	}
	if _, err = r.Receive(context.Background(), testID, nil); err == nil {
		t.Fatal("discrepant measurement accepted")
	}
	i, o := int64(5), int64(2)
	if err = r.RecordGateway(testID, GatewayReceipt{"other", &i, &o}); err == nil {
		t.Fatal("foreign gateway receipt accepted")
	}
	if err = r.RecordGateway(testID, GatewayReceipt{"gateway-id", &i, &o}); err != nil {
		t.Fatal(err)
	}
	r.Authorize = func(context.Context, rdad.Dispatch) error { return fmt.Errorf("expired") }
	receipt, err := r.Receive(context.Background(), testID, nil)
	if err != nil || receipt.Units != 7 {
		t.Fatal(receipt, err)
	}
	again, err := r.Receive(context.Background(), testID, nil)
	if err != nil || receipt != again {
		t.Fatal("replay changed")
	}
	measured, err := ReadTokenMeasurement(r.Exchange, testID, receipt.JobSHA256, receipt.MeasurementSHA256)
	if err != nil || measured != 7 {
		t.Fatal("normal observation readback", measured, err)
	}
}

func TestLegacyLoopbackGrantCannotForward(t *testing.T) {
	r, _, _ := setupReceiver(t)
	held := errors.New("held")
	_, err := r.Receive(context.Background(), testID, func(context.Context, []byte) ([]byte, error) {
		_, err := r.ClaimSend(context.Background(), testID, []byte("{}"), 1)
		if err == nil || !strings.Contains(err.Error(), "upstream route") {
			t.Fatalf("upstream route accepted without capability: %v", err)
		}
		return nil, held
	})
	if !errors.Is(err, held) {
		t.Fatalf("delivery did not reach the route check: %v", err)
	}
}

func TestUncertainCountNeverRepeated(t *testing.T) {
	root := rdadtest.PrivateTempDir(t)
	marker := filepath.Join(root, "invoked")
	tool := operatorFixture(t, root, "counter")
	f := Forwarder{Counter: tool}
	for _, raw := range []string{"original", "original", "altered"} {
		if _, err := f.count(context.Background(), root, []byte(raw), &rdad.Dispatch{}); err == nil {
			t.Fatal("unknown count accepted")
		}
	}
	calls, err := os.ReadFile(marker)
	if err != nil || string(calls) != "1" {
		t.Fatal("repeated external count", string(calls), err)
	}
}

func TestFinanceAdmissionMustBindPositiveCurrencyAndCanonicalOperation(t *testing.T) {
	s := SendReservation{Execution: testID, Attempt: 1, Generation: 1, Phase: "Pilot", RequestSHA256: strings.Repeat("a", 64), Input: 5, MaxOutput: 2, Reserved: 10}
	valid := FinanceReceipt{Operation: "finance-operation", ExecutionID: testID, Attempt: 1, Generation: 1, Phase: s.Phase, RequestSHA256: s.RequestSHA256, PriceVersion: "published-rate", MaxTokens: 7, MaxJPY: 1}
	if !valid.matches(&s) {
		t.Fatal("valid admission rejected")
	}
	for name, mutation := range map[string]func(*FinanceReceipt){
		"generation": func(f *FinanceReceipt) { f.Generation++ }, "attempt": func(f *FinanceReceipt) { f.Attempt++ },
		"phase": func(f *FinanceReceipt) { f.Phase = "other" }, "price": func(f *FinanceReceipt) { f.PriceVersion = "" },
		"JPY": func(f *FinanceReceipt) { f.MaxJPY = 0 }, "capacity": func(f *FinanceReceipt) { f.MaxTokens = 6 },
		"operation": func(f *FinanceReceipt) { f.Operation = "" }, "digest": func(f *FinanceReceipt) { f.RequestSHA256 = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			f := valid
			mutation(&f)
			if f.matches(&s) {
				t.Fatal("invalid finance admission accepted")
			}
		})
	}
}
