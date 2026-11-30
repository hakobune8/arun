// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

type browserRecoveryTarget struct {
	Project  string `json:"project"`
	Exchange string `json:"exchange"`
	Control  string `json:"control"`
	Grant    string `json:"grant"`
	Worker   string `json:"worker,omitempty"`
	Outcome  string `json:"outcome"`
}

type browserAgentInput struct {
	Project, Exchange, Control, Outcome string
	Automatic                           bool
}

func browserBuildMailbox(t *testing.T, cfg *rdadConfig, grantPath string, available bool) {
	t.Helper()
	cfg.CodexDirectory = filepath.Join(filepath.Dir(grantPath), "mailbox")
	for _, dir := range []string{cfg.CodexDirectory, filepath.Join(cfg.CodexDirectory, "jobs"), filepath.Join(cfg.CodexDirectory, "results")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Plan.Packages[0].Capabilities = []string{"engine:codex", "worker:local-fixture"}
	reg := codexRegistration{Protocol: 1, Worker: "local-fixture", Engine: "codex", OS: runtime.GOOS, Capabilities: []string{"isolated"}, Expires: cfg.Plan.Expires}
	dest := filepath.Join(cfg.CodexDirectory, "worker.json")
	if !available {
		dest = filepath.Join(filepath.Dir(grantPath), "fixture-worker-to-restore.json")
	}
	saveRecoveryJSON(t, dest, reg)
}

// The child generates its own signing key and returns only the public half.
// The operator fixture, rather than the recovery agent, controls whether the
// original build worker's registration is available.
func startBrowserRecoveryAgent(t *testing.T, cfg *rdadConfig, grantPath, project, outcome string, observe bool) browserRecoveryTarget {
	t.Helper()
	target := browserRecoveryTarget{Project: project, Outcome: outcome, Grant: grantPath, Exchange: filepath.Join(cfg.Directory, "recovery-exchange"), Control: filepath.Join(filepath.Dir(grantPath), "fixture-agent-control")}
	if cfg.CodexDirectory != "" {
		target.Worker = filepath.Join(cfg.CodexDirectory, "worker.json")
	}
	if err := os.Mkdir(target.Control, 0o700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestBrowserRecoveryWorkerProcess$") // #nosec G204 -- this test binary, a fixed worker entry point.
	cmd.Env = []string{"ARUN_BROWSER_RECOVERY_CHILD=1"}
	element := browserAgentInput{Project: project, Exchange: target.Exchange, Control: target.Control, Outcome: outcome, Automatic: observe}
	input, err := json.Marshal(element)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	scan := bufio.NewScanner(out)
	if !scan.Scan() {
		t.Fatal("recovery agent failed to provide its public key")
	}
	key := scan.Text()
	decoded, keyErr := hex.DecodeString(key)
	if keyErr != nil || len(decoded) != ed25519.PublicKeySize {
		t.Fatal("invalid agent public key")
	}
	cfg.RecoveryAgent = &recoveryAgentConfig{ID: "recovery-worker", PublicKey: key}
	if observe && target.Worker != "" {
		go func() {
			tick := time.NewTicker(200 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					receipts, _ := os.ReadDir(filepath.Join(target.Exchange, "receipts"))
					if slices.ContainsFunc(receipts, func(entry os.DirEntry) bool { return filepath.Ext(entry.Name()) == ".json" }) {
						if err := os.Rename(filepath.Join(filepath.Dir(grantPath), "fixture-worker-to-restore.json"), target.Worker); err != nil {
							t.Errorf("restore fixture worker: %v", err)
						}
						return
					}
				}
			}
		}()
	}
	return target
}

func TestBrowserRecoveryWorkerProcess(t *testing.T) {
	if os.Getenv("ARUN_BROWSER_RECOVERY_CHILD") != "1" {
		t.Skip("dedicated local test recovery agent")
	}
	var config browserAgentInput
	if err := json.NewDecoder(os.Stdin).Decode(&config); err != nil {
		t.Fatal(err)
	}
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	public := hex.EncodeToString(pub)
	fmt.Println(public)
	var job rdad.RecoveryJob
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(27 * time.Minute)
	for {
		select {
		case <-timeout:
			t.Fatal("recovery job did not arrive")
		case <-tick.C:
			files, err := os.ReadDir(filepath.Join(config.Exchange, "requests"))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			files = slices.DeleteFunc(files, func(entry os.DirEntry) bool { return filepath.Ext(entry.Name()) != ".json" })
			if len(files) == 0 {
				continue
			}
			if len(files) != 1 {
				t.Fatalf("expected one recovery job, found %d", len(files))
			}
			filename := files[0].Name()
			if err := decodeProtectedRecord(filepath.Join(config.Exchange, "requests", filename), 64<<10, &job); err != nil {
				t.Fatal(err)
			}
			if job.ID+".json" != filename || job.ProjectID != config.Project || job.Phase != config.Project || job.Agent != "recovery-worker" || job.AgentKey != public || job.Actor != "owner" || job.WP != recoveryWP || job.StopID == "" || job.Reason == "" || job.PlanSHA256 == "" {
				t.Fatal("work item differs from fixture assignment")
			}
		}
		if job.ID != "" {
			break
		}
	}
	for _, kind := range []string{"received", "result"} {
		if config.Automatic {
			// Leave the receipt visible before generating a result.
			if kind == "result" {
				time.Sleep(4 * time.Second)
			}
		} else {
			marker := filepath.Join(config.Control, kind)
			for {
				if _, err := os.Stat(marker); err == nil {
					break
				}
				select {
				case <-tick.C:
				case <-timeout:
					t.Fatal("fixture control timed out")
				}
			}
		}
		message := recoveryAgentMessage{Kind: kind, RequestDigest: job.Digest(), Agent: job.Agent, At: time.Now().UTC()}
		subdir := "receipts"
		if kind == "result" {
			subdir = "results"
			message.Outcome = config.Outcome
			message.Detail = "承認済みの実行環境が復旧したため、元の計画で再開条件の確認を依頼しました。"
			if config.Outcome == "proposal" {
				message.Detail = "計画の実行エンジンを登録済みの Native に変更する案を、オーナーに提出します。"
			}
		}
		body, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		envelope := recoveryAgentEnvelope{Message: message, Signature: hex.EncodeToString(ed25519.Sign(private, body))}
		dir := filepath.Join(config.Exchange, subdir)
		f, err := os.CreateTemp(dir, ".browser-agent-")
		if err != nil {
			t.Fatal(err)
		}
		if err = json.NewEncoder(f).Encode(envelope); err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			t.Fatal(errors.Join(err, closeErr))
		}
		if err = protectedfs.Publish(f.Name(), filepath.Join(dir, job.ID+".json")); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(f.Name())
	}
}

func logBrowserObservation(t *testing.T, path string, seen map[string]string) {
	t.Helper()
	data, err := os.ReadFile(path)
	var st rdad.State
	if err != nil || json.Unmarshal(data, &st) != nil {
		return
	}
	for _, r := range st.Requests {
		if d := r.Decision; d != nil && seen[r.ID] == "" {
			t.Logf("観察用案件の保存済み判断 phase=%s wp=%s actor=%s action=%s at=%s candidate=%s manifest=%s", st.Phase, r.WP, d.Actor, d.Action, d.At.Format(time.RFC3339), r.Target.CandidateSHA, r.Target.ManifestSHA256)
			seen[r.ID] = "saved"
		}
	}
	for _, w := range st.Work {
		r := w.RecoveryRequest
		if r == nil {
			continue
		}
		if review := r.Review; review != nil && seen[r.ID+"/review"] == "" {
			t.Logf("観察用案件の保存済み変更案判断 phase=%s wp=%s actor=%s action=%s at=%s request=%s proposal=%s", st.Phase, w.ID, review.Actor, review.Action, review.At.Format(time.RFC3339), r.ID, review.ProposalDigest)
			seen[r.ID+"/review"] = "saved"
		}
		if seen[r.ID] != r.Status {
			t.Logf("観察用案件の復旧依頼 phase=%s wp=%s actor=%s agent=%s status=%s request=%s digest=%s", st.Phase, w.ID, r.Actor, r.Agent, r.Status, r.ID, r.Digest())
			seen[r.ID] = r.Status
		}
	}
}
