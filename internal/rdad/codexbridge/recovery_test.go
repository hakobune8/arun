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
	"time"

	"github.com/hakobune8/arun/internal/rdad"
)

func TestOperatorRecoversOriginalCLIObservation(t *testing.T) { testOriginalCLIObservation(t, false) }
func TestStoppedCodexSettlesOriginalUsageWithoutCandidate(t *testing.T) {
	testOriginalCLIObservation(t, true)
}
func testOriginalCLIObservation(t *testing.T, stopped bool) {
	r, job, out := setupReceiver(t)
	ctx := context.Background()
	if stopped {
		r.Fence = func(_ context.Context, _ rdad.Dispatch, fn func() error) error { return fn() }
	}
	encode := func(x any) []byte {
		b, err := json.Marshal(x)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	job.Capabilities = append(job.Capabilities, UpstreamMeter)
	rawJob := encode(job)
	if err := os.WriteFile(filepath.Join(r.Exchange, "jobs", testID+".json"), rawJob, 0o600); err != nil {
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
	recoverObservation := func() error { b := packet(); return r.RecoverObservation(ctx, testID, digest(b), b) }
	cli["finalMessageSHA256"] = digest([]byte("unrelated"))
	if err := recoverObservation(); err == nil {
		t.Fatal("accepted different final message")
	}
	cli["finalMessageSHA256"] = digest([]byte(final))
	if err := r.RecoverObservation(ctx, testID, digest(nil), packet()); err == nil {
		t.Fatal("accepted unreviewed packet")
	}
	if stopped {
		dir := filepath.Join(r.Exchange, "broker", testID)
		live := lifecycleResponse{Worker: r.Worker, ExecutionID: testID, Generation: job.Generation, JobSHA256: digest(rawJob), State: "live",
			Binding: processBinding{"pod", 32, "431", r.CLISHA256}, ObservedAt: time.Now().UTC(), EvidenceSHA256: digest([]byte("physical live observation"))}
		if err := recordJSON(filepath.Join(dir, "process-live.json"), live); err != nil {
			t.Fatal(err)
		}
		end := live
		end.State = "lost"
		end.ObservedAt = time.Now().UTC()
		end.EvidenceSHA256 = digest([]byte("physical terminal observation"))
		if err := recordJSON(filepath.Join(dir, "process-end.json"), end); err != nil {
			t.Fatal(err)
		}
		r.Authorize = func(context.Context, rdad.Dispatch) error { return rdad.ErrConflict }
		r.Fence = func(context.Context, rdad.Dispatch, func() error) error { return rdad.ErrConflict }
		if err := recoverObservation(); err != nil {
			t.Fatal(err)
		}
		// No candidate callback or lease resurrection is necessary for accounting.
		read := func() rdad.WorkerObservation {
			obs, err := (LifecycleTool{}).Observe(ctx, r.Exchange, &job, rawJob, false)
			if err != nil {
				t.Fatal(err)
			}
			return obs
		}
		if obs := read(); !obs.Terminal || obs.Units != nil {
			t.Fatal("unsettled gateway released reservation", obs)
		}
		zero, i, o := int64(0), int64(5), int64(2)
		if err := r.RecordGateway(testID, GatewayReceipt{"gateway", &zero, &zero}); err == nil || read().Units != nil {
			t.Fatal("discordant counters released reservation")
		}
		if err := r.RecordGateway(testID, GatewayReceipt{"gateway", &i, &o}); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 2; j++ {
			if err := recoverObservation(); err != nil {
				t.Fatal(err)
			}
			obs := read()
			if !obs.Terminal || obs.WorkerEnd != "lost" || obs.Units == nil || *obs.Units != 7 {
				t.Fatal("lost original paid usage", obs)
			}
		}
		if _, err := r.Receive(ctx, testID, nil); err == nil {
			t.Fatal("released dead candidate")
		}
		if _, err := os.Stat(filepath.Join(r.Exchange, "results", testID+".json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("published candidate", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "observation.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("cost-only evidence entered staging", err)
		}
		return
	}
	for i := 0; i < 2; i++ {
		if err := recoverObservation(); err != nil {
			t.Fatal(err)
		}
	}
	cli["cliOutputSHA256"] = strings.Repeat("c", 64)
	if err := recoverObservation(); err == nil {
		t.Fatal("overwrote the original CLI observation")
	}
	if _, err := r.Receive(ctx, testID, func(context.Context, []byte) ([]byte, error) { t.Fatal("redelivery"); return nil, nil }); err == nil {
		t.Fatal("released result before gateway reconciliation")
	}
}
