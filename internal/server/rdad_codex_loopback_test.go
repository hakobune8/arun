// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/codexbridge"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

// The paired Linux fixture transports only the synthetic dispatch and the CLI
// response across the two isolated pods. The worker cannot access this store.
func TestRDADDispatchPinnedCodexLoopback(t *testing.T) {
	binary := os.Getenv("ARUN_TEST_CODEX_RECEIVER")
	if binary == "" {
		t.Skip("requires the paired Linux Codex loopback fixture")
	}
	if runtime.GOOS != "linux" && os.Getenv("ARUN_TEST_VERIFY_LINK") == "" {
		t.Fatal("fixture requires the registered Linux target")
	}
	const cliHash = "28c24ad7fb3bf29c95cd66a12e72d2219f06170efefae8b02002ceb50e2866b9"
	cfg, path, reg := installDispatchFixture(t)
	worker := "pilot-builder-codex"
	reg.Worker = worker
	reg.Capabilities = []string{"isolated", "meter:tokens"}
	cfg.Plan.Packages[0].Capabilities = []string{"engine:codex", "worker:" + worker, "meter:tokens"}
	cfg.Plan.Budget = 512
	revision := &cfg.Plan.Packages[0].Attempts[0]
	revision.Units = 256
	revision.Edits[0].Content = "uppercase: bridge pilot"
	expected := []byte("BRIDGE PILOT\n")
	cfg.Plan.Packages[0].Contract.Conditions[0].SHA256 = fmt.Sprintf("%x", sha256.Sum256(expected))
	if os.Getenv("ARUN_TEST_VERIFY_LINK") != "" {
		reg.OS = "linux"
		installIndependentFixture(t, &cfg, "codex")
	}
	saveRecoveryJSON(t, filepath.Join(cfg.CodexDirectory, "worker.json"), reg)
	saveRecoveryJSON(t, path, cfg)
	c, err := (&Server{rdadPath: path}).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, shutdown := startRecoveryServer(t, path)
	pending := waitForDispatchState(t, c, func(s *rdad.State) bool { return s.Work[recoveryWP].State == "reconciling" })
	if len(pending.Work[recoveryWP].Attempts) != 1 || pending.Ledger.Reserved != 256 || pending.Ledger.Spent != 0 {
		t.Fatal("unexpected pending state")
	}
	attempt := pending.Work[recoveryWP].Attempts[0]
	shutdown()
	git := native.Adapter{SourceRepo: cfg.Repository, StoreDir: filepath.Join(cfg.Directory, "native")}
	receive := func(replay bool) codexbridge.Receipt {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "-execution", attempt.ID, "-grant", path, "-worker", worker, "-cli-version", "codex-cli 0.172.0", "-cli-sha256", cliHash)
		if !replay {
			cmd.Stdin = os.Stdin
		}
		cmd.Stderr = os.Stderr
		stdout, e := cmd.StdoutPipe()
		if e != nil {
			t.Fatal(e)
		}
		if e = cmd.Start(); e != nil {
			t.Fatal(e)
		}
		defer func() {
			if cmd.ProcessState == nil {
				if killErr := cmd.Process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
					t.Errorf("terminate fixture receiver: %v", killErr)
				}
				var exitErr *exec.ExitError
				if waitErr := cmd.Wait(); waitErr != nil && !errors.As(waitErr, &exitErr) {
					t.Errorf("reap fixture receiver: %v", waitErr)
				}
			}
		}()
		var receipt codexbridge.Receipt
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), 16<<20)
		sends, receipts := 0, 0
		for scanner.Scan() {
			var msg struct {
				Type    string              `json:"type"`
				Job     []byte              `json:"job"`
				Receipt codexbridge.Receipt `json:"receipt"`
			}
			if e = json.Unmarshal(scanner.Bytes(), &msg); e != nil {
				t.Fatal(e)
			}
			switch msg.Type {
			case "dispatch":
				if replay || sends != 0 {
					t.Fatal("CLI invoked more than once")
				}
				original, err := os.ReadFile(filepath.Join(cfg.CodexDirectory, "jobs", attempt.ID+".json"))
				if err != nil || !bytes.Equal(original, msg.Job) {
					t.Fatal("stdio job differs from dispatch")
				}
				sends++
				fmt.Println("ARUN_LOOPBACK_JOB " + scanner.Text())
			case "receipt":
				receipts++
				receipt = msg.Receipt
			default:
				t.Fatal("unexpected bridge response")
			}
		}
		if e = scanner.Err(); e != nil {
			t.Fatal(e)
		}
		if e = cmd.Wait(); e != nil {
			t.Fatal(e)
		}
		if receipts != 1 || !replay && sends != 1 {
			t.Fatal("unexpected bridge exchange")
		}
		return receipt
	}
	// The file was authorized at enqueue time. A later revocation prevents its
	// first consumption without leaving a claim or reaching the worker.
	cfg.Plan.Revoked = true
	saveRecoveryJSON(t, path, cfg)
	denied := exec.Command(binary, "-grant", path, "-execution", attempt.ID, "-worker", worker, "-cli-version", "codex-cli 0.172.0", "-cli-sha256", cliHash)
	if stdout, err := denied.Output(); err == nil || len(stdout) != 0 {
		t.Fatal("revoked job was released to the transport")
	}
	if _, err := os.Stat(filepath.Join(cfg.CodexDirectory, "broker", attempt.ID)); !os.IsNotExist(err) {
		t.Fatal("revoked job consumed its claim")
	}
	cfg.Plan.Revoked = false
	saveRecoveryJSON(t, path, cfg)
	receipt := receive(false)
	again := receive(true)
	if !reflect.DeepEqual(receipt, again) || !receipt.Terminal || receipt.Units != 135 {
		t.Fatalf("invalid receipt: %+v", receipt)
	}
	// A modified meter cannot settle the reservation.
	resultPath := filepath.Join(cfg.CodexDirectory, "results", attempt.ID+".json")
	saved, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	wrong := receipt
	wrong.Units++
	saveRecoveryJSON(t, resultPath, wrong)
	mailbox := codexMailbox{directory: cfg.CodexDirectory, gitDir: git.GitDir()}
	if _, err = mailbox.Observe(context.Background(), recoveryWP, attempt); err == nil {
		t.Fatal("tampered usage accepted")
	}
	if err = os.WriteFile(resultPath, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	startRecoveryServer(t, path)
	if cfg.IndependentVerifier != nil {
		exerciseIndependentDeliveries(t, &cfg, c, "codex")
	}
	st := waitForDispatchState(t, c, func(s *rdad.State) bool { return len(s.Requests) == 1 })
	a := st.Work[recoveryWP].Attempts
	if len(a) != 1 || a[0].CandidateSHA != receipt.Candidate || a[0].Verification == nil || a[0].Verification.Status != verify.Pass || st.Ledger.Reserved != 0 || st.Ledger.Spent != 135 {
		t.Fatal("verified candidate, gate or ledger differs from the transport")
	}
	// #nosec G204 -- the receiver candidate is the independently verified SHA above.
	blob, err := exec.Command("git", "--git-dir", git.GitDir(), "show", receipt.Candidate+":result.txt").Output()
	if err != nil || !bytes.Equal(blob, expected) {
		t.Fatal("verified Git blob differs from CLI edit")
	}
	if out := os.Getenv("ARUN_TEST_CODEX_EVIDENCE_DIR"); out != "" {
		if !filepath.IsAbs(out) {
			t.Fatal("evidence directory must be absolute")
		}
		if err := os.Mkdir(out, 0o700); err != nil {
			t.Fatal(err)
		}
		// #nosec G204 -- export a single fixture execution ref into the designated evidence directory.
		bundle := exec.Command("git", "--git-dir", git.GitDir(), "bundle", "create", filepath.Join(out, "candidate.bundle"), "refs/arun/codex/"+attempt.ID)
		if diag, err := bundle.CombinedOutput(); err != nil {
			t.Fatalf("bundle: %v: %s", err, diag)
		}
		for name, src := range map[string]string{"job.json": filepath.Join(cfg.CodexDirectory, "jobs", attempt.ID+".json"), "receipt.json": resultPath, "observation.json": filepath.Join(cfg.CodexDirectory, "broker", attempt.ID, "observation.json")} {
			raw, err := os.ReadFile(src)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(out, name), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for name, value := range map[string]any{"contract.json": cfg.Plan.Packages[0].Contract, "manifest.json": a[0].Verification.Manifest, "state.json": st} {
			saveRecoveryJSON(t, filepath.Join(out, name), value)
		}
	}
	evidence := map[string]any{"executionID": attempt.ID, "candidate": receipt.Candidate, "jobSHA256": receipt.JobSHA256, "measurementSHA256": receipt.MeasurementSHA256, "manifestSHA256": a[0].Verification.ManifestSHA256, "blobSHA256": fmt.Sprintf("%x", sha256.Sum256(blob)), "attempts": len(a), "gates": len(st.Requests), "spent": st.Ledger.Spent, "reserved": st.Ledger.Reserved, "revokedDispatches": 0, "replayDispatches": 0, "tamperedMeterRejected": true}
	data, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("ARUN_LOOPBACK_EVIDENCE " + string(data))
}
