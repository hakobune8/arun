// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOperatorRecoversOriginalCLIObservation(t *testing.T) {
	r, job, out := setupReceiver(t)
	ctx := context.Background()
	encode := func(x any) []byte {
		b, err := json.Marshal(x)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	job.Capabilities = append(job.Capabilities, UpstreamMeter)
	rawJob := encode(job)
	if err := os.WriteFile(filepath.Join(r.Exchange, "jobs", testID+".json"), rawJob, 0600); err != nil {
		t.Fatal(err)
	}
	out.JobSHA256 = digest(rawJob)
	if _, err := r.Receive(ctx, testID, func(context.Context, []byte) ([]byte, error) { return nil, errors.New("lost callback") }); err == nil {
		t.Fatal("missing callback unexpectedly completed")
	}
	const user = "edit\nARUN_JOB "
	prompt := user + string(encode(map[string]any{"executionID": testID, "jobSHA256": out.JobSHA256, "nonce": strings.Repeat("c", 32), "edits": job.Request.Edits}))
	request := encode(map[string]any{"model": "test", "store": false, "max_output_tokens": 4, "input": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": prompt}}}}})
	r.Finance = func(_ context.Context, s SendReservation) (FinanceReceipt, error) {
		return FinanceReceipt{"op", s.RequestSHA256, s.Execution, s.Attempt, s.Generation, s.Phase, "rate", s.Reserved, 1}, nil
	}
	if _, err := r.ClaimSend(ctx, testID, request, 5); err != nil {
		t.Fatal(err)
	}
	final := string(encode(map[string]any{"edits": out.Edits}))
	term := []byte(fmt.Sprintf(`{"type":"response.completed","response":{"status":"completed","id":"original","usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7,"input_tokens_details":{"cached_tokens":3}},"output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":%s}]}]}}`, encode(final)))
	if err := r.RecordProvider(testID, digest(request), "gateway", term); err != nil {
		t.Fatal(err)
	}
	// Simulate the legacy summary-only format. A conflicting replay must not
	// pin its terminal bytes, including when it carries the same usage totals.
	pin := filepath.Join(r.Exchange, "broker", testID, "upstream", "terminal.sha256")
	if err := os.Remove(pin); err != nil {
		t.Fatal(err)
	}
	if err := r.RecordProvider(testID, digest(request), "another-gateway", term); err == nil {
		t.Fatal("accepted conflicting legacy provider replay")
	}
	if err := r.RecordProvider(testID, digest(request), "gateway", term); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pin); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("legacy replay created a terminal digest", err)
	}

	trace := append([]byte("{\"gatewayRequestID\":\"gateway\"}\n"), term...)
	var cli map[string]any
	if err := json.Unmarshal(encode(out), &cli); err != nil {
		t.Fatal(err)
	}
	cli["turnCompleted"] = map[string]int{"input_tokens": 5, "output_tokens": 2, "cached_input_tokens": 3}
	cli["exit"] = 0
	packet := func() []byte { return encode(map[string]any{"request": request, "trace": trace, "cli": cli}) }
	recover := func() error { b := packet(); return r.RecoverObservation(ctx, testID, digest(b), b) }
	cli["finalMessageSHA256"] = digest([]byte("unrelated"))
	if err := recover(); err == nil {
		t.Fatal("accepted different final message")
	}
	cli["finalMessageSHA256"] = digest([]byte(final))
	if err := r.RecoverObservation(ctx, testID, digest(nil), packet()); err == nil {
		t.Fatal("accepted unreviewed packet")
	}
	for i := 0; i < 2; i++ {
		if err := recover(); err != nil {
			t.Fatal(err)
		}
	}
	cli["cliOutputSHA256"] = strings.Repeat("c", 64)
	if err := recover(); err == nil {
		t.Fatal("overwrote the original CLI observation")
	}
	if _, err := r.Receive(ctx, testID, func(context.Context, []byte) ([]byte, error) { t.Fatal("redelivery"); return nil, nil }); err == nil {
		t.Fatal("released result before gateway reconciliation")
	}
}
