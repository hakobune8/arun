// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

// External transports run the actual isolated Linux Native worker and an
// independently provisioned Linux verifier. They never share private keys.
type browserPlanRevisionTarget struct {
	Environment planRevisionEnvironment `json:"environment"`
	Exchange    string                  `json:"exchange"`
	VerifierKey string                  `json:"verifierKey"`
}

func startBrowserPlanRevisionWorker(t *testing.T, cfg *rdadConfig, grantPath string, target *browserRecoveryTarget, observe bool) *browserPlanRevisionTarget {
	t.Helper()
	nativeTransport := os.Getenv("ARUN_TEST_NATIVE_TRANSPORT")
	binary := os.Getenv("ARUN_TEST_NATIVE_SHA256")
	verifier := os.Getenv("ARUN_PROJECT_VERIFIER_TRANSPORT")
	key := os.Getenv("ARUN_PROJECT_VERIFIER_PUBLIC_KEY")
	if verifier == "" && key == "" {
		t.Log("registered Native / independent verification extension not configured")
		return nil
	}
	if !isWorkerDigest(binary) || !isWorkerDigest(key) || !filepath.IsAbs(nativeTransport) || !filepath.IsAbs(verifier) {
		t.Fatal("revision E2E requires both Native and independent verifier transports and their pins")
	}
	cfg.NativeDirectory = filepath.Join(filepath.Dir(grantPath), "revision-native")
	for _, dir := range []string{cfg.NativeDirectory, filepath.Join(cfg.NativeDirectory, "jobs"), filepath.Join(cfg.NativeDirectory, "results")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	wp := &cfg.Plan.Packages[0]
	wp.Capabilities = append(wp.Capabilities, "verifier:"+key)
	wp.Contract.TargetOS = "linux"
	cfg.IndependentVerifier = &verifylink.Config{Executable: verifier, PublicKey: key, TargetOS: "linux"}
	env := planRevisionEnvironment{ProjectID: target.Project, WP: recoveryWP, FromEngine: "uninstalled", ID: "registered-native", Engine: "native", Worker: "revision-native", BinarySHA256: binary}
	cfg.PlanRevisionEnvironments = []planRevisionEnvironment{env}
	reg := codexRegistration{Protocol: 1, Worker: env.Worker, Engine: env.Engine, OS: "linux", BinarySHA256: binary, Capabilities: []string{"isolated"}, Expires: cfg.Plan.Expires}
	saveRecoveryJSON(t, filepath.Join(cfg.NativeDirectory, "worker.json"), reg)
	rev := &browserPlanRevisionTarget{Environment: env, Exchange: cfg.NativeDirectory, VerifierKey: key}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	control := target.Control
	go func() {
		done <- runBrowserRevisionWorker(ctx, rev, grantPath, control, nativeTransport, observe)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	return rev
}

func runBrowserRevisionWorker(ctx context.Context, rev *browserPlanRevisionTarget, grantPath, control, transport string, observe bool) error {
	ticker := time.NewTicker(70 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		if !observe {
			if _, err := os.Stat(filepath.Join(control, "run-native")); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return err
			}
		}
		jobs, err := os.ReadDir(filepath.Join(rev.Exchange, "jobs"))
		if err != nil {
			return err
		}
		for _, file := range jobs {
			if !strings.HasSuffix(file.Name(), ".json") {
				continue
			}
			id := strings.TrimSuffix(file.Name(), ".json")
			receiver, err := NativeReceiver(grantPath, rev.Environment.Worker, rev.Environment.BinarySHA256)
			if err != nil {
				return err
			}
			deliver := func(child context.Context, job []byte) ([]byte, error) {
				cmd := exec.CommandContext(child, transport) // #nosec G204 -- operator-installed test transport.
				cmd.Stdin = bytes.NewReader(job)
				cmd.Stderr = os.Stderr
				return cmd.Output()
			}
			receipt, err := receiver.Receive(ctx, id, deliver)
			if err != nil {
				return fmt.Errorf("registered Native receiver: %w", err)
			}
			if receipt.Candidate == "" {
				return errors.New("registered Native receiver did not return a candidate")
			}
			return nil
		}
	}
}
