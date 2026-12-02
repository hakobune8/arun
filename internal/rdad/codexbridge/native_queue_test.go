// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
)

func TestNativeQueueRecoversPublicationAndSeparatesProjects(t *testing.T) {
	ctx := context.Background()
	// Allow Git subprocesses to start on Windows CI without changing the recovery assertions.
	const timeout = 15 * time.Second
	completed := 0
	for _, project := range []string{"first", "second"} {
		t.Run(project, func(t *testing.T) {
			r, job, _ := setupReceiver(t)
			r.Engine = "native"
			r.Fence = func(_ context.Context, _ rdad.Dispatch, effect func() error) error { return effect() }
			job.Engine, job.Goal = "native", project
			job.Capabilities = []string{"engine:native", "worker:" + r.Worker, "binary:" + r.CLISHA256}
			raw, err := json.Marshal(job)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(r.Exchange, "jobs", testID+".json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			deliveries := 0
			deliver := func(_ context.Context, payload []byte) ([]byte, error) {
				deliveries++
				if digest(payload) != digest(raw) {
					return nil, errors.New("received another project's job")
				}
				return json.Marshal(Output{Native: &NativeIdentity{Worker: r.Worker, OS: job.TargetOS, BinarySHA256: r.CLISHA256},
					JobSHA256: digest(raw), ExecutionID: testID, Edits: job.Request.Edits})
			}
			issues := map[string]string{}
			offline := func() error { return os.ErrNotExist }
			if err := r.drainNativeJobs(ctx, timeout, offline, deliver, issues); err != nil || issues[testID] == "" || deliveries != 0 {
				t.Fatalf("offline attempt: deliveries=%d issues=%v err=%v", deliveries, issues, err)
			}
			// The first pass stores the validated reply, but cannot publish the candidate while Git is unavailable.
			if err := r.drainNativeJobs(ctx, timeout, nil, deliver, issues); err != nil || issues[testID] == "" || deliveries != 1 {
				t.Fatalf("first attempt: deliveries=%d issues=%v err=%v", deliveries, issues, err)
			}
			gitTest(t, filepath.Dir(r.GitDir), "init", "--bare", "-q", r.GitDir)
			issues = map[string]string{}
			for range 2 {
				if err := r.drainNativeJobs(ctx, timeout, offline, deliver, issues); err != nil || len(issues) != 0 {
					t.Fatalf("restarted queue: issues=%v err=%v", issues, err)
				}
			}
			var receipt Receipt
			if err := loadJSON(filepath.Join(r.Exchange, "results", testID+".json"), &receipt); err != nil ||
				!receipt.Terminal || receipt.JobSHA256 != digest(raw) || deliveries != 1 {
				t.Fatalf("receipt: terminal=%v deliveries=%d err=%v", receipt.Terminal, deliveries, err)
			}
			completed++
		})
	}
	if completed != 2 {
		t.Fatal("both projects must have their own result for the same execution ID")
	}
}
