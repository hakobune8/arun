// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

const testID = "exec-0123456789abcdef0123456789abcdef"

func gitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	// #nosec G204 -- The Git commands and temporary repository paths are supplied by the test.
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@arun.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", args[0], err, data)
	}
	return strings.TrimSpace(string(data))
}

// Build a native executable so the bridge exercises its ordinary process and
// file-protection checks on the host running the test.
func operatorFixture(t *testing.T, dir, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(dir, name)
	cmd := exec.Command("go", "build", "-o", path, "./testdata/operator")
	cmd.Env = append(os.Environ(), "GOTMPDIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building %s: %v: %s", name, err, out)
	}
	return path
}

func setupReceiver(t *testing.T) (Receiver, rdad.Dispatch, Output) {
	t.Helper()
	tmp := rdadtest.PrivateTempDir(t)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	worker := "fixture"
	r := Receiver{Exchange: filepath.Join(tmp, "exchange"), GitDir: filepath.Join(tmp, "private.git"), SourceRepo: filepath.Join(tmp, "source"), Worker: worker, CLISHA256: strings.Repeat("a", 64), CLIVersion: "test-version", Authorize: func(context.Context, rdad.Dispatch) error { return nil }}
	for _, d := range []string{r.Exchange, filepath.Join(r.Exchange, "jobs"), filepath.Join(r.Exchange, "results"), r.SourceRepo} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	gitTest(t, r.SourceRepo, "init", "-q")
	gitTest(t, r.SourceRepo, "commit", "-qm", "base", "--allow-empty")
	base := gitTest(t, r.SourceRepo, "rev-parse", "HEAD")
	job := rdad.Dispatch{Protocol: 1, Engine: "codex", TargetOS: "linux", Goal: "test", WP: "WP-1", Phase: "test", Generation: 1, PlanSHA256: strings.Repeat("a", 64), ContractSHA256: strings.Repeat("b", 64), Reserved: 10, Expires: time.Now().Add(time.Hour), Capabilities: []string{"engine:codex", "worker:" + worker, "meter:tokens"}, Request: native.Request{BaseSHA: base, ExecutionID: testID, Attempt: 1, Edits: []native.Edit{{Path: "result.txt", Content: "task"}}}}
	data, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Exchange, "jobs", testID+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	usage := Usage{Input: 5, Output: 2, Cached: 3}
	o := Output{JobSHA256: digest(data), ExecutionID: testID, Edits: []native.Edit{{Path: "result.txt", Content: "actual CLI text\n"}}, Usage: usage, ProviderUsage: usage, ProviderRequests: 1, ResponseID: "resp_1", CLISHA256: r.CLISHA256, CLIVersion: r.CLIVersion, CLIOutputSHA256: strings.Repeat("2", 64), ProviderRequestSHA256: strings.Repeat("3", 64)}
	return r, job, o
}

func TestUncertainInvocationIsNeverReissued(t *testing.T) {
	r, _, _ := setupReceiver(t)
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := r.Receive(context.Background(), testID, func(context.Context, []byte) ([]byte, error) {
			close(entered)
			<-release
			return nil, errors.New("lost reply")
		})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("first invocation never started")
	}
	retry := func(context.Context, []byte) ([]byte, error) { t.Fatal("duplicate worker invocation"); return nil, nil }
	_, err := r.Receive(context.Background(), testID, retry)
	close(release)
	if err == nil || <-done == nil {
		t.Fatal("uncertain invocation treated as complete")
	}
	if _, err = r.Receive(context.Background(), testID, retry); err == nil {
		t.Fatal("lost reply treated as complete")
	}
	if _, err = os.Stat(filepath.Join(r.Exchange, "results", testID+".json")); !os.IsNotExist(err) {
		t.Fatal("unverified terminal receipt was published")
	}
}

func TestRecordedResponseRecoversPublicationWithoutCallingWorker(t *testing.T) {
	r, _, o := setupReceiver(t)
	// The protected Git store is initially offline. The CLI observation must
	// survive the failed publication without spending a second invocation.
	count := 0
	deliver := func(context.Context, []byte) ([]byte, error) { count++; return json.Marshal(o) }
	if _, err := r.Receive(context.Background(), testID, deliver); err == nil {
		t.Fatal("missing Git store accepted")
	}
	if count != 1 {
		t.Fatal("expected one CLI invocation")
	}
	gitTest(t, filepath.Dir(r.GitDir), "init", "--bare", "-q", r.GitDir)
	r.Authorize = func(context.Context, rdad.Dispatch) error { return errors.New("new dispatch revoked") }
	got, err := r.Receive(context.Background(), testID, deliver)
	if err != nil {
		t.Fatal(err)
	}
	if got.Units != 7 || gitTest(t, r.GitDir, "show", got.Candidate+":result.txt") != "actual CLI text" {
		t.Fatal("saved response was not applied")
	}
	again, err := r.Receive(context.Background(), testID, nil)
	if err != nil || again != got || count != 1 {
		t.Fatal("publication replay diverged")
	}
	b, err := ReadTokenMeasurement(r.Exchange, testID, got.JobSHA256, got.MeasurementSHA256)
	if err != nil || b != 7 {
		t.Fatal("wrong measurement")
	}
	jobPath := filepath.Join(r.Exchange, "jobs", testID+".json")
	raw, err := os.ReadFile(jobPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(jobPath, append(raw, ' '), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Receive(context.Background(), testID, deliver); err == nil || count != 1 {
		t.Fatal("same execution accepted changed input bytes")
	}
}

func TestRejectsForeignOrUnmeasuredOutput(t *testing.T) {
	r, j, good := setupReceiver(t)
	for name, change := range map[string]func(*Output){
		"job":                 func(o *Output) { o.JobSHA256 = strings.Repeat("0", 64) },
		"lease":               func(o *Output) { o.ExecutionID = "exec-other" },
		"binary":              func(o *Output) { o.CLISHA256 = strings.Repeat("1", 64) },
		"provider":            func(o *Output) { o.ProviderUsage.Input++ },
		"cache":               func(o *Output) { o.Usage.Cached = 10; o.ProviderUsage = o.Usage },
		"overflow":            func(o *Output) { o.Usage.Input = math.MaxInt64; o.ProviderUsage = o.Usage },
		"evidence":            func(o *Output) { o.ProviderRequestSHA256 = "" },
		"duplicate-call":      func(o *Output) { o.ProviderRequests = 2 },
		"outside-path":        func(o *Output) { o.Edits = []native.Edit{{Path: "other.txt", Content: "other"}} },
		"unassigned-deletion": func(o *Output) { o.Edits = []native.Edit{{Path: "result.txt", Delete: true}} },
	} {
		t.Run(name, func(t *testing.T) {
			o := good
			change(&o)
			if r.validate(&j, good.JobSHA256, &o) == nil {
				t.Fatal("invalid result was accepted")
			}
		})
	}
	var u Usage
	if json.Unmarshal([]byte(`{"inputTokens":2,"cachedInputTokens":0}`), &u) == nil {
		t.Fatal("missing output count accepted as zero")
	}
}
