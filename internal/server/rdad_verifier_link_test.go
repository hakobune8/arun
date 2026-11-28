// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

func installIndependentFixture(t *testing.T, cfg *rdadConfig, engine string) {
	t.Helper()
	root := os.Getenv("ARUN_TEST_VERIFY_LINK")
	control := filepath.Join(os.Getenv("ARUN_TEST_VERIFIER_PROOF"), engine)
	if err := os.MkdirAll(control, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "pod.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pod struct{ PublicKey string }
	if err = json.Unmarshal(raw, &pod); err != nil {
		t.Fatal(err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	transport := os.Getenv("ARUN_TEST_VERIFY_QUEUE")
	if !filepath.IsAbs(transport) {
		t.Fatal("missing absolute fixture transport")
	}
	cfg.IndependentVerifier = &verifylink.Config{Executable: python, Args: []string{transport, root, control}, PublicKey: pod.PublicKey, TargetOS: "linux"}
	wp := &cfg.Plan.Packages[0]
	wp.Contract.TargetOS = "linux"
	wp.Capabilities = append(wp.Capabilities, "verifier:"+pod.PublicKey)
	if engine == "native" {
		wp.Capabilities = append(wp.Capabilities, "build-os:"+runtime.GOOS)
	}
	setDelivery(t, control, "candidate")
}

func setDelivery(t *testing.T, control, mode string) {
	t.Helper()
	tmp, err := os.CreateTemp(control, ".mode-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.WriteString(mode); err != nil {
		t.Fatal(err)
	}
	if err = tmp.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(tmp.Name(), filepath.Join(control, "mode")); err != nil {
		t.Fatal(err)
	}
}

func exerciseIndependentDeliveries(t *testing.T, cfg *rdadConfig, c *rdad.Controller, engine string) {
	t.Helper()
	control := cfg.IndependentVerifier.Args[2]
	var previous rdad.Attempt
	for _, mode := range []string{"candidate", "contract"} {
		setDelivery(t, control, mode)
		deadline := time.Now().Add(22 * time.Second)
		var state *rdad.State
		why := "different " + mode
		for time.Now().Before(deadline) {
			var err error
			state, err = c.Snapshot()
			if err == nil && strings.Contains(state.Work[recoveryWP].Reason, why) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if state == nil {
			t.Fatal("phase failed to start")
		}
		w := state.Work[recoveryWP]
		if w.State != "verifying" || !strings.Contains(w.Reason, why) || len(w.Attempts) != 1 || w.Attempts[0].Verification != nil || len(state.Requests) != 0 || w.Attempts[0].CandidateSHA == "" {
			t.Fatalf("delivery %s reached unexpected state: %+v", mode, w)
		}
		if previous.ID != "" && (previous.ID != w.Attempts[0].ID || previous.CandidateSHA != w.Attempts[0].CandidateSHA) {
			t.Fatal("pending delivery changed attempt")
		}
		previous = w.Attempts[0]
		saveRecoveryJSON(t, filepath.Join(control, "held-"+mode+".json"), state)
	}
	setDelivery(t, control, "valid")
	st := waitForDispatchState(t, c, func(s *rdad.State) bool { return len(s.Requests) == 1 })
	a := st.Work[recoveryWP].Attempts[0]
	if len(st.Work[recoveryWP].Attempts) != 1 || a.Verification == nil || a.Verification.Status != verify.Pass || a.Verification.Manifest.ActualOS != "linux" || a.CandidateSHA != previous.CandidateSHA {
		t.Fatal("wrong verified attempt")
	}
	saveRecoveryJSON(t, filepath.Join(control, "state.json"), st)
	contract := cfg.Plan.Packages[0].Contract
	saveRecoveryJSON(t, filepath.Join(control, "contract.json"), contract)
	req := a.Verification.Manifest.Request
	if err := c.CheckEvidence(context.Background(), contract, req, a.Verification.ManifestSHA256); err != nil {
		t.Fatal(err)
	}
	// Receive the same signed result after loss of the controller's local cache.
	setDelivery(t, control, "replay")
	adapter := native.Adapter{SourceRepo: cfg.Repository, StoreDir: filepath.Join(cfg.Directory, "native")}
	separate := verifylink.Client{Config: *cfg.IndependentVerifier, GitDir: adapter.GitDir(), Store: t.TempDir(), Policy: cfg.EvidencePolicy}
	got, err := separate.Run(context.Background(), contract, req)
	if err != nil || !reflect.DeepEqual(got, *a.Verification) {
		t.Fatalf("redelivered evidence differs: %v", err)
	}
	// A second delivery of the original job to the worker returns its first receipt.
	setDelivery(t, control, "repeat")
	separate.Store = t.TempDir()
	repeated, err := separate.Run(context.Background(), contract, req)
	if err != nil || !reflect.DeepEqual(repeated, got) {
		t.Fatalf("worker replaced the receipt on a duplicate job: %v", err)
	}
	setDelivery(t, control, "failure")
	different := contract
	different.Conditions = append([]verify.Condition(nil), contract.Conditions...)
	different.Conditions[0].SHA256 = strings.Repeat("1", 64)
	failed, err := separate.Run(context.Background(), different, req)
	if err != nil || failed.Status != verify.Fail || failed.Manifest.Request != req {
		t.Fatalf("worker failed to report a negative observation: %+v, %v", failed, err)
	}
	again := waitForRDADWriter(t, func() (*rdad.State, error) { return c.Pump(context.Background()) })
	if !reflect.DeepEqual(again.Requests, st.Requests) || !reflect.DeepEqual(again.Work, st.Work) || again.Ledger != st.Ledger {
		t.Fatal("redelivery changed gate, attempt or ledger")
	}
	saveRecoveryJSON(t, filepath.Join(control, "replayed-state.json"), again)
}
func TestRDADIndependentNative(t *testing.T) {
	if os.Getenv("ARUN_TEST_VERIFY_LINK") == "" {
		t.Skip("requires isolated Linux verifier")
	}
	if !native.Supported() {
		t.Fatal("requires supported Native builder")
	}
	cfg, path := recoveryConfig(t)
	installIndependentFixture(t, &cfg, "native")
	saveRecoveryJSON(t, path, cfg)
	c, err := (&Server{rdadPath: path}).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	startRecoveryServer(t, path)
	exerciseIndependentDeliveries(t, &cfg, c, "native")
}

func TestRDADVerifierPinRequired(t *testing.T) {
	cfg, _ := recoveryConfig(t)
	key := strings.Repeat("12", 32)
	cfg.Plan.Packages[0].Capabilities = []string{"verifier:" + key}
	if cfg.checkVerifier() == nil {
		t.Fatal("missing installation accepted")
	}
	cfg.IndependentVerifier = &verifylink.Config{Executable: filepath.Join(t.TempDir(), "verify"), TargetOS: "linux", PublicKey: key}
	cfg.Plan.Packages[0].Contract.TargetOS = "linux"
	if err := cfg.checkVerifier(); err != nil {
		t.Fatal(err)
	}
	cfg.Plan.Packages[0].Capabilities = []string{"verifier:" + strings.Repeat("34", 32)}
	if cfg.checkVerifier() == nil {
		t.Fatal("different verifier accepted")
	}
}
