// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/codexbridge"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func TestNormalCodexUpstreamReservationAndRecovery(t *testing.T) {
	cfg, path, reg := installDispatchFixture(t)
	caps := []string{"meter:tokens", codexbridge.UpstreamMeter}
	reg.Capabilities = append([]string{"isolated"}, caps...)
	cfg.Plan.Packages[0].Capabilities = append([]string{"engine:codex", "worker:" + reg.Worker}, caps...)
	cfg.Plan.Budget = 32
	cfg.Plan.Packages[0].Attempts[0].Units = 16
	saveRecoveryJSON(t, filepath.Join(cfg.CodexDirectory, "worker.json"), reg)
	saveRecoveryJSON(t, path, cfg)
	c, err := (&Server{rdadPath: path}).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, stop := startRecoveryServer(t, path)
	pending := waitForDispatchState(t, c, func(s *rdad.State) bool { return s.Work[recoveryWP].State == "reconciling" })
	a := pending.Work[recoveryWP].Attempts[0]
	stop()
	if pending.Ledger.Reserved != 16 || pending.Ledger.Spent != 0 {
		t.Fatal(pending.Ledger)
	}
	const cliVersion = "fixture"
	pin := strings.Repeat("a", 64)
	r, err := CodexReceiver(path, reg.Worker, cliVersion, pin)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r.Finance = func(_ context.Context, s codexbridge.SendReservation) (codexbridge.FinanceReceipt, error) {
		return codexbridge.FinanceReceipt{Operation: "fixture-reserve", Phase: s.Phase, RequestSHA256: s.RequestSHA256, ExecutionID: s.Execution, Attempt: s.Attempt, Generation: s.Generation, PriceVersion: "fixture", MaxTokens: s.Reserved, MaxJPY: 8}, nil
	}
	sends := 0
	_, err = r.Receive(ctx, a.ID, func(_ context.Context, raw []byte) ([]byte, error) {
		sends++
		var job rdad.Dispatch
		if e := json.Unmarshal(raw, &job); e != nil {
			return nil, e
		}
		sha := fmt.Sprintf("%x", sha256.Sum256(raw))
		env, _ := json.Marshal(map[string]any{"jobSHA256": sha, "executionID": a.ID, "nonce": strings.Repeat("0", 32), "edits": job.Request.Edits})
		body, _ := json.Marshal(map[string]any{"model": "fixture", "store": false, "max_output_tokens": 3, "input": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "test\nARUN_JOB " + string(env)}}}}})
		rsv, e := r.ClaimSend(ctx, a.ID, body, 7)
		if e != nil {
			return nil, e
		}
		if rsv.Generation != a.Generation || rsv.Attempt != a.Number || rsv.Execution != a.ID || rsv.Reserved != 16 {
			t.Fatalf("reservation lost identity: %+v", rsv)
		}
		e = r.RecordProvider(a.ID, rsv.RequestSHA256, "gp-test", []byte(`{"type":"response.completed","response":{"id":"resp_test","status":"completed","usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9,"input_tokens_details":{"cached_tokens":0}}}}`))
		if e != nil {
			return nil, e
		}
		return json.Marshal(codexbridge.Output{ExecutionID: a.ID, JobSHA256: sha, CLISHA256: pin, CLIVersion: cliVersion, CLIOutputSHA256: strings.Repeat("b", 64), Edits: job.Request.Edits, Usage: codexbridge.Usage{Input: 7, Output: 2}})
	})
	if err == nil {
		t.Fatal("settled without gateway")
	}
	zero := int64(0)
	if r.RecordGateway(a.ID, codexbridge.GatewayReceipt{RequestID: "gp-test", Input: &zero, Output: &zero}) == nil {
		t.Fatal("settled on gateway zero")
	}
	_, stop = startRecoveryServer(t, path)
	st := waitForDispatchState(t, c, func(s *rdad.State) bool { return s.Work[recoveryWP].State == "reconciling" })
	stop()
	if st.Ledger.Reserved != 16 || st.Ledger.Spent != 0 {
		t.Fatal("released uncertain usage", st.Ledger)
	}
	input, output := int64(7), int64(2)
	if err = r.RecordGateway(a.ID, codexbridge.GatewayReceipt{RequestID: "gp-test", Input: &input, Output: &output}); err != nil {
		t.Fatal(err)
	}
	result, err := r.Receive(ctx, a.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Receive(ctx, a.ID, nil); err != nil || sends != 1 {
		t.Fatal("non-idempotent replay", sends, err)
	}
	_, stop = startRecoveryServer(t, path)
	defer stop()
	st = waitForDispatchState(t, c, func(s *rdad.State) bool { return len(s.Requests) == 1 })
	a = st.Work[recoveryWP].Attempts[0]
	if len(st.Work[recoveryWP].Attempts) != 1 || a.CandidateSHA != result.Candidate || a.Verification == nil || a.Verification.Status != verify.Pass || st.Ledger.Reserved != 0 || st.Ledger.Spent != 9 {
		t.Fatalf("bad recovery: %+v %+v", a, st.Ledger)
	}
}
