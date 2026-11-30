// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
)

type recoveryBuildFixture struct {
	Exchange string
	Phase    string
	Base     string
	Edits    []native.Edit
	Adapter  native.Adapter
}

// The restored test worker consumes one ordinary build dispatch. The same
// production Native subprocess used by this binary creates a real Git commit.
func startBrowserBuildWorker(t *testing.T, cfg *rdadConfig, grantPath string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wp := &cfg.Plan.Packages[0]
	fixture := recoveryBuildFixture{
		Exchange: cfg.CodexDirectory, Phase: cfg.Plan.Phase, Base: wp.BaseSHA, Edits: wp.Attempts[0].Edits,
		Adapter: native.Adapter{SourceRepo: cfg.Repository, StoreDir: filepath.Join(cfg.Directory, "native")},
	}
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestRestoredBuildWorkerProcess$") // #nosec G204 -- fixed test binary and worker entry point.
	cmd.Dir = filepath.Dir(grantPath)
	cmd.Env = []string{"ARUN_RESTORED_BUILD_CHILD=1", "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("restored build worker: %v", err)
			}
			cancel()
		default:
			cancel()
			<-done
		}
	})
}

func TestRestoredBuildWorkerProcess(t *testing.T) {
	if os.Getenv("ARUN_RESTORED_BUILD_CHILD") != "1" {
		t.Skip("separate restored worker for browser fixture")
	}
	var fixture recoveryBuildFixture
	if err := json.NewDecoder(os.Stdin).Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 27*time.Minute)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("no restored build dispatch")
		case <-tick.C:
		}
		dir := filepath.Join(fixture.Exchange, "jobs")
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range entries {
			if !strings.HasSuffix(file.Name(), ".json") {
				continue
			}
			raw, err := readWorkerRecord(filepath.Join(dir, file.Name()), maxDispatchBytes)
			if err != nil {
				t.Fatal(err)
			}
			var job rdad.Dispatch
			if err := json.Unmarshal(raw, &job); err != nil {
				t.Fatal(err)
			}
			req := job.Request
			if job.Engine != "codex" || job.Phase != fixture.Phase || job.WP != recoveryWP || req.BaseSHA != fixture.Base ||
				req.ExecutionID+".json" != file.Name() || !slices.Equal(req.Edits, fixture.Edits) || job.Generation != 1 || job.Reserved != 1 || time.Now().After(job.Expires) {
				t.Fatal("fixture dispatch does not match assigned work")
			}
			candidate, err := fixture.Adapter.Build(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			result := map[string]any{"jobSHA256": fmt.Sprintf("%x", sha256.Sum256(raw)), "candidateSHA": candidate, "terminal": true, "units": job.Reserved}
			saveRecoveryJSON(t, filepath.Join(fixture.Exchange, "results", file.Name()), result)
			return
		}
	}
}
