// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestRecoveryExchangeBindsSignedRecordsAndLiveGrant(t *testing.T) {
	key, secret, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg := rdadConfig{
		Directory:     rdadtest.PrivateTempDir(t),
		Plan:          rdad.Plan{Phase: "p1", Owner: "owner", Expires: time.Now().Add(time.Hour)},
		RecoveryAgent: &recoveryAgentConfig{ID: "help", PublicKey: hex.EncodeToString(key)},
	}
	marshal := func(v any) []byte {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	planDigest := sha256.Sum256(marshal(cfg.Plan))
	job := rdad.RecoveryJob{
		ID: "recovery-" + strings.Repeat("1", 64), PlanSHA256: hex.EncodeToString(planDigest[:]),
		ProjectID: "river", Phase: "p1", WP: "WP-01", Actor: "owner", Agent: "help", AgentKey: cfg.RecoveryAgent.PublicKey,
		StopID: "stop-1", Reason: "worker unavailable", RequestedAt: time.Now().UTC(),
	}
	exchange := recoveryMailbox{project: "river", grant: func() (rdadConfig, error) { return cfg, nil }}
	poll := func() (rdad.RecoveryObservation, error) { return exchange.Exchange(context.Background(), job) }
	for i := 0; i < 2; i++ {
		if obs, err := poll(); err != nil || obs != (rdad.RecoveryObservation{}) {
			t.Fatalf("publish %d: %+v, %v", i, obs, err)
		}
	}
	root := filepath.Join(cfg.Directory, "recovery-exchange")
	files, err := os.ReadDir(filepath.Join(root, "requests"))
	if err != nil || len(files) != 1 || files[0].Name() != job.ID+".json" {
		t.Fatalf("immutable request: %v, %v", files, err)
	}
	write := func(dir string, msg *recoveryAgentMessage, corrupt bool) {
		t.Helper()
		sig := ed25519.Sign(secret, marshal(msg))
		if corrupt {
			sig[0] ^= 1
		}
		err := os.WriteFile(filepath.Join(root, dir, job.ID+".json"), marshal(recoveryAgentEnvelope{Message: *msg, Signature: hex.EncodeToString(sig)}), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}
	receipt := recoveryAgentMessage{Kind: "received", RequestDigest: job.Digest(), Agent: job.Agent, At: time.Now().UTC()}
	result := recoveryAgentMessage{Kind: "result", RequestDigest: job.Digest(), Agent: job.Agent, At: time.Now().UTC(), Outcome: "proposal", Detail: "Register the planned worker."}
	write("results", &result, false)
	if obs, err := poll(); err != nil || obs != (rdad.RecoveryObservation{}) {
		t.Fatalf("result without receipt: %+v, %v", obs, err)
	}
	write("receipts", &receipt, false)
	if obs, err := poll(); err != nil || obs.Outcome != "proposal" || obs.Detail != result.Detail || !obs.ReceivedAt.Equal(receipt.At) {
		t.Fatalf("signed result: %+v, %v", obs, err)
	}
	write("results", &result, true)
	if obs, err := poll(); err == nil || obs.Outcome != "" || !obs.ReceivedAt.Equal(receipt.At) {
		t.Fatalf("altered result: %+v, %v", obs, err)
	}
	receipt.RequestDigest = strings.Repeat("2", 64)
	write("receipts", &receipt, false)
	if obs, err := poll(); err == nil || !obs.ReceivedAt.IsZero() {
		t.Fatalf("copied signed receipt: %+v, %v", obs, err)
	}
	job.Reason = "another stop"
	if _, err := poll(); err == nil || !strings.Contains(err.Error(), "delivered") {
		t.Fatalf("rebound immutable job: %v", err)
	}
	job.Reason = "worker unavailable"
	cfg.Plan.Revoked = true
	if _, err := poll(); err == nil {
		t.Fatal("revoked grant could poll saved records")
	}
	cfg.Plan.Revoked = false
	cfg.Plan.Version = "changed"
	if _, err := poll(); err == nil {
		t.Fatal("different approved plan could poll saved records")
	}
	cfg.Plan.Version = ""
	cfg.RecoveryAgent.PublicKey = strings.Repeat("0", 64)
	if _, err := poll(); err == nil {
		t.Fatal("changed agent could poll saved records")
	}
}

func TestRecoveryExchangeRejectsRedirectedDirectory(t *testing.T) {
	root := filepath.Join(t.TempDir(), "recovery-exchange")
	if err := os.Symlink(t.TempDir(), root); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := recoveryExchangeDirectories(root); err == nil {
		t.Fatal("accepted redirected exchange")
	}
}

func TestSignedDraftResultIsBoundToPlanningJob(t *testing.T) {
	key, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	job := rdad.RecoveryJob{ID: "prepare-" + strings.Repeat("a", 64), Agent: "planner", AgentKey: hex.EncodeToString(key),
		Purpose: "prepare_plan", RequestedAt: time.Now().UTC(), ParentRequestID: "recovery-" + strings.Repeat("b", 64), ProposalDigest: strings.Repeat("c", 64)}
	draft := &rdad.RecoveryPlanDraft{Before: "uninstalled", After: "registered Native", Rationale: "current engine unavailable", NextAction: "Review the revised plan."}
	for _, tc := range []struct {
		name, purpose, outcome string
		draft                  *rdad.RecoveryPlanDraft
		want                   bool
	}{
		{"draft", "prepare_plan", "draft", draft, true},
		{"blocked", "prepare_plan", "blocked", nil, true},
		{"planning cannot reopen build", "prepare_plan", "recheck", nil, false},
		{"blocked with draft", "prepare_plan", "blocked", draft, false},
		{"incomplete draft", "prepare_plan", "draft", &rdad.RecoveryPlanDraft{After: "Native"}, false},
		{"original job cannot return draft", "", "draft", draft, false},
		{"original proposal cannot include a draft", "", "proposal", draft, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := rdadtest.PrivateTempDir(t)
			job.Purpose = tc.purpose
			msg := recoveryAgentMessage{Kind: "result", RequestDigest: job.Digest(), At: time.Now().UTC(), Agent: job.Agent, Outcome: tc.outcome, Detail: "Stopped engine", Draft: tc.draft}
			publishBrowserAgentMessage(t, dir, job.ID, private, &msg)
			got, err := signedRecoveryMessage(dir, "result", &job)
			if (err == nil) != tc.want {
				t.Fatalf("unexpected result: %+v, %v", got, err)
			}
			if tc.want {
				another := job
				another.ProposalDigest = strings.Repeat("d", 64)
				if _, err := signedRecoveryMessage(dir, "result", &another); err == nil {
					t.Fatal("accepted response for another proposal")
				}
			}
		})
	}
}
