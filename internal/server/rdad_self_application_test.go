// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

const selfWP = "WP-02"
const selfBase = "e3318fee401c0ba26fb5d7eaac03d1b810bc0588"
const selfProject = "arun-beta"
const controlProject = "comparison"

type selfCase struct {
	id, grant string
	cfg       rdadConfig
	reg       codexRegistration
}

func selfGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=ARUN local test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "-C", dir}, args...)...) // #nosec G204 -- fixed local Git operations.
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("local Git %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func selfDirectory(t *testing.T, path string) string {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func selfEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("missing %s", name)
	}
	return v
}

func selfGrant(t *testing.T, dir, id, source string, edits []native.Edit, conditions []verify.Condition, gate bool, expires time.Time) *selfCase {
	t.Helper()
	root := selfDirectory(t, filepath.Join(dir, id))
	repo := filepath.Join(root, "repo")
	if id == selfProject {
		selfGit(t, root, "clone", "--local", "--no-hardlinks", "--no-checkout", source, repo)
		selfGit(t, repo, "remote", "remove", "origin")
		selfGit(t, repo, "checkout", "--detach", selfBase)
	} else {
		selfDirectory(t, repo)
		selfGit(t, repo, "init", "-q")
		selfGit(t, repo, "commit", "--allow-empty", "-qm", "Independent comparison project")
	}
	key := selfEnv(t, "ARUN_PROJECT_VERIFIER_PUBLIC_KEY")
	binary := selfEnv(t, "ARUN_TEST_NATIVE_SHA256")
	reg := codexRegistration{Protocol: 1, Worker: "revision-native", Engine: "native", OS: "linux", BinarySHA256: binary, Capabilities: []string{"isolated"}, Expires: expires}
	cfg := rdadConfig{Directory: selfDirectory(t, filepath.Join(root, "store")), Repository: repo,
		NativeDirectory:     selfDirectory(t, filepath.Join(root, "native-exchange")),
		IndependentVerifier: &verifylink.Config{Executable: selfEnv(t, "ARUN_PROJECT_VERIFIER_TRANSPORT"), PublicKey: key, TargetOS: "linux"},
		Plan: rdad.Plan{Goal: "beta-self-application", Phase: id, Version: "v1", Owner: "owner", Expires: expires, Operations: []string{"build", "verify", "decide"}, Budget: int64(len(edits)),
			Packages: []rdad.Package{{ID: selfWP, BaseSHA: selfGit(t, repo, "rev-parse", "HEAD"), HumanGate: &gate,
				Capabilities: []string{"engine:native", "os:linux", "worker:" + reg.Worker, "binary:" + binary, "isolated", "verifier:" + key},
				Contract:     verify.Contract{Version: "wp02-v1", TargetOS: "linux", Conditions: conditions},
				Attempts:     []rdad.Revision{{Meter: "files", Units: int64(len(edits)), Edits: edits}}}}}}
	for _, sub := range []string{"jobs", "results"} {
		selfDirectory(t, filepath.Join(cfg.NativeDirectory, sub))
	}
	return &selfCase{id: id, cfg: cfg, reg: reg, grant: filepath.Join(root, "grant.json")}
}

// TestBetaSelfApplicationServer runs the product server in a separate OS process.
// Closing its stdin gracefully stops the controller and releases the listening port.
func TestBetaSelfApplicationServer(t *testing.T) {
	port := os.Getenv("ARUN_WP02_SERVER_PORT")
	if port == "" {
		t.Skip("WP-02 controller subprocess")
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	app := NewServer(n)
	if app.projectSetupErr != nil {
		t.Fatal(app.projectSetupErr)
	}
	done := make(chan error, 1)
	go func() { done <- app.Start() }()
	var scratch [1]byte
	_, _ = os.Stdin.Read(scratch[:])
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
}

func selfServer(t *testing.T, port int, origin string) (pid int, shutdown func()) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-test.run=^TestBetaSelfApplicationServer$") // #nosec G204 -- own test executable, fixed subprocess entry.
	cmd.Env = append(os.Environ(), "ARUN_WP02_SERVER_PORT="+strconv.Itoa(port))
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		_ = input.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("controller: %v", err)
		}
	}
	t.Cleanup(stop)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		client := http.Client{Timeout: time.Second}
		resp, err := client.Get(origin + "/api/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return cmd.Process.Pid, stop
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Fatal("controller did not start on loopback")
	return 0, stop
}

func (p *selfCase) state(t *testing.T, pred func(*rdad.State) bool) *rdad.State {
	t.Helper()
	return p.stateWhen(t, func(st *rdad.State) bool { return st.Work[selfWP] != nil && pred(st) })
}

func (p *selfCase) stateWhen(t *testing.T, pred func(*rdad.State) bool) *rdad.State {
	t.Helper()
	end := time.Now().Add(4 * time.Minute)
	path := filepath.Join(p.cfg.Directory, "controller", "phase.json")
	var st rdad.State
	var err error
	for time.Now().Before(end) {
		st = rdad.State{}
		err = decodeProtectedRecord(path, 8<<20, &st)
		if err == nil && pred(&st) {
			return &st
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s: %v work=%+v", p.id, err, st.Work)
	return nil
}

func (p *selfCase) deliver(t *testing.T, id string) string {
	t.Helper()
	receiver, err := NativeReceiver(p.grant, p.reg.Worker, p.reg.BinarySHA256)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	deliver := func(ctx context.Context, body []byte) ([]byte, error) {
		calls++
		cmd := exec.CommandContext(ctx, selfEnv(t, "ARUN_TEST_NATIVE_TRANSPORT")) // #nosec G204 -- operator-installed test transport.
		cmd.Stdin, cmd.Stderr = bytes.NewReader(body), os.Stderr
		return cmd.Output()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rc, err := receiver.Receive(ctx, id, deliver)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := receiver.Receive(ctx, id, deliver)
	if err != nil || rc != replay || calls != 1 || rc.Candidate == "" {
		t.Fatalf("duplicate dispatch: calls=%d %v", calls, err)
	}
	return rc.Candidate
}

func selfWeb(t *testing.T, webEnv []string, origin, url, action string, automatic bool) {
	t.Helper()
	runSelfWeb(t, webEnv, "scripts/rdad-self-application.mjs", map[string]any{"origin": origin, "entry": url, "action": action, "automatic": automatic})
}

func runSelfWeb(t *testing.T, webEnv []string, script string, data map[string]any) {
	t.Helper()
	input, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", script) // #nosec G204 -- called with a checked-in browser fixture.
	cmd.Dir = filepath.Join("..", "..", "web")
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = webEnv, bytes.NewReader(input), os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("browser %s: %v", data["action"], err)
	}
}

// ARUN_WP02=owner leaves the real candidate decision open. Automated runs use
// separate repositories, grants and stores and deliberately interrupt the registration.
func TestBetaSelfApplication(t *testing.T) {
	mode := os.Getenv("ARUN_WP02")
	if mode == "" {
		t.Skip("opt-in WP-02 self-application")
	}
	if mode != "owner" && mode != "automated" {
		t.Fatal("ARUN_WP02 must be owner or automated")
	}
	automatic := mode == "automated"
	webEnv := os.Environ()
	source, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	parent := selfEnv(t, "ARUN_WP02_HARNESS")
	dir, err := os.MkdirTemp(parent, mode+"-")
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("WP02_RUN", dir)
	t.Setenv("HOME", selfDirectory(t, filepath.Join(dir, "home")))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("ARUN_HOME", selfDirectory(t, filepath.Join(dir, "arun")))
	t.Setenv("ARUN_RDAD_CONFIG", "")
	t.Setenv("ARUN_AUTH_REQUIRED", "true")
	t.Setenv("ARUN_SESSION_SECRET", randomToken()+randomToken())
	var edits []native.Edit
	data, err := os.ReadFile(selfEnv(t, "ARUN_WP02_EDITS"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &edits); err != nil {
		t.Fatal(err)
	}
	paths := []string{"internal/rdad/decision.go", "internal/rdad/gate_test.go", "internal/rdad/model.go"}
	var conditions []verify.Condition
	for _, edit := range edits {
		conditions = append(conditions, verify.Condition{ID: strings.TrimSuffix(filepath.Base(edit.Path), ".go"), Path: edit.Path, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(edit.Content)))})
	}
	actual := make([]string, 0, len(edits))
	for _, edit := range edits {
		actual = append(actual, edit.Path)
	}
	slices.Sort(actual)
	if !slices.Equal(actual, paths) {
		t.Fatal("unapproved edit paths", actual)
	}
	conditions = append(conditions, verify.Condition{ID: "gate-decision-evidence", Path: "checks/gate-decision-evidence.json", VerifierSHA256: selfEnv(t, "ARUN_WP02_BEHAVIOR_SHA256")})
	expires := time.Now().Add(3 * time.Hour)
	main := selfGrant(t, dir, selfProject, source, edits, conditions, true, expires)
	controlExpiry := expires
	if automatic {
		controlExpiry = time.Now().Add(90 * time.Second)
	}
	controlEdits := []native.Edit{{Path: "comparison.txt", Content: "Separate repository and budget.\n"}}
	controlConditions := []verify.Condition{{ID: "independent-file", Path: controlEdits[0].Path, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(controlEdits[0].Content)))}}
	peer := selfGrant(t, dir, controlProject, "", controlEdits, controlConditions, automatic, controlExpiry)
	if automatic {
		startBrowserRecoveryAgent(t, &main.cfg, main.grant, main.id, "recheck", "", true)
	}
	registry := projectCatalog{Directory: selfDirectory(t, filepath.Join(dir, "registry")), Registrars: []string{"owner"}}
	for _, p := range []*selfCase{main, peer} {
		name := "ARUN · 成果物の判断履歴に候補と検証記録を残す"
		if p == peer {
			name = "対照案件 · 独立した作業記録"
		}
		registry.Projects = append(registry.Projects, projectSpec{projectName: projectName{ID: p.id, Name: name}, Config: p.grant})
		saveRecoveryJSON(t, p.grant, &p.cfg)
		if !automatic || p == peer {
			saveRecoveryJSON(t, filepath.Join(p.cfg.NativeDirectory, "worker.json"), p.reg)
		}
	}
	catalog := filepath.Join(dir, "catalog.json")
	saveRecoveryJSON(t, catalog, &registry)
	t.Setenv("ARUN_RDAD_PROJECTS", catalog)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	origin := "http://" + l.Addr().String()
	_ = l.Close()
	entries := projectBrowserLogin(t, origin, "owner")
	firstPID, stop := selfServer(t, port, origin)
	selfWeb(t, webEnv, origin, entries["owner"], "register", automatic)
	if automatic {
		main.state(t, func(s *rdad.State) bool { r := s.Work[selfWP].RecoveryRequest; return r != nil && r.ReceivedAt != nil })
		saveRecoveryJSON(t, filepath.Join(main.cfg.NativeDirectory, "worker.json"), main.reg)
	}
	snapshot := func(p *selfCase) *rdad.State {
		return p.state(t, func(s *rdad.State) bool {
			w := s.Work[selfWP]
			if w.State != "reconciling" || len(w.Attempts) != 1 || w.Attempts[0].Spent != nil {
				return false
			}
			a := w.Attempts[0]
			var job rdad.Dispatch
			err := decodeProtectedRecord(filepath.Join(p.cfg.NativeDirectory, "jobs", a.ID+".json"), 8<<20, &job)
			if errors.Is(err, os.ErrNotExist) {
				return false
			}
			if err != nil || job.Phase != p.id || job.WP != selfWP || job.Engine != "native" || job.Reserved != a.Reserved || job.Request.ExecutionID != a.ID ||
				job.Request.BaseSHA != a.BaseSHA || job.Generation != a.Generation || job.PlanSHA256 != s.PlanSHA256 {
				t.Fatalf("queued job does not match the saved attempt for %s: %v", p.id, err)
			}
			jobs, err := filepath.Glob(filepath.Join(p.cfg.NativeDirectory, "jobs", "*.json"))
			if err != nil || len(jobs) != 1 {
				t.Fatalf("expected one registered Native job for %s, got %d: %v", p.id, len(jobs), err)
			}
			return true
		})
	}
	before := make(map[string]*rdad.State)
	for _, p := range []*selfCase{main, peer} {
		before[p.id] = snapshot(p)
		if before[p.id].Ledger.Reserved != p.cfg.Plan.Budget || before[p.id].Ledger.Spent != 0 {
			t.Fatal("reservation before restart", p.id)
		}
	}
	saveRecoveryJSON(t, filepath.Join(dir, "before-restart.json"), before)
	stop()
	secondPID, _ := selfServer(t, port, origin)
	if secondPID == firstPID {
		t.Fatal("original controller process remained active")
	}
	afterRestart := make(map[string]*rdad.State)
	for _, p := range []*selfCase{main, peer} {
		st := snapshot(p)
		afterRestart[p.id] = st
		if !reflect.DeepEqual(st.Work[selfWP].Attempts, before[p.id].Work[selfWP].Attempts) || !reflect.DeepEqual(st.Ledger, before[p.id].Ledger) {
			t.Fatal("restart changed attempts or reservations", p.id)
		}
	}
	saveRecoveryJSON(t, filepath.Join(dir, "after-restart.json"), afterRestart)
	saveRecoveryJSON(t, filepath.Join(dir, "controllers.json"), []int{firstPID, secondPID})
	for _, p := range []*selfCase{peer, main} {
		attempt := before[p.id].Work[selfWP].Attempts[0]
		candidate := p.deliver(t, attempt.ID)
		t.Logf("WP02_NATIVE project=%s execution=%s candidate=%s git=%s", p.id, attempt.ID, candidate, filepath.Join(p.cfg.Directory, "native", "candidates.git"))
		if p.cfg.Plan.Packages[0].BaseSHA != selfGit(t, p.cfg.Repository, "rev-parse", "HEAD") {
			t.Fatal("source checkout changed")
		}
		final := p.state(t, func(s *rdad.State) bool {
			w := s.Work[selfWP]
			if automatic && p == main && (w.RecoveryRequest == nil || w.RecoveryRequest.Status != "resumed") {
				return false
			}
			return (w.State == "awaiting_acceptance" || w.State == "verified") && w.Attempts[0].Verification != nil
		})
		w := final.Work[selfWP]
		if len(w.Attempts) != 1 || w.Attempts[0].ID != attempt.ID || w.Attempts[0].CandidateSHA != candidate || w.Attempts[0].Verification.Status != verify.Pass ||
			final.Ledger.Reserved != 0 || final.Ledger.Spent != p.cfg.Plan.Budget {
			t.Fatal("result, verification or budget changed", p.id)
		}
		expectedParent := selfGit(t, p.cfg.Repository, "rev-parse", "HEAD")
		bare := filepath.Join(p.cfg.Directory, "native", "candidates.git")
		v := w.Attempts[0].Verification
		reader := verifylink.Client{Config: *p.cfg.IndependentVerifier, GitDir: bare, Store: filepath.Join(p.cfg.Directory, "evidence", "independent")}
		if err := reader.Check(context.Background(), p.cfg.Plan.Packages[0].Contract, v.Manifest.Request, v.ManifestSHA256); err != nil {
			t.Fatalf("retained signed evidence for %s: %v", p.id, err)
		}
		if selfGit(t, bare, "rev-parse", candidate+"^") != expectedParent {
			t.Fatal("candidate parent differs from approved repository")
		}
		changed := strings.Fields(selfGit(t, bare, "diff-tree", "--no-commit-id", "--name-only", "-r", expectedParent, candidate))
		if p == main && !slices.Equal(changed, paths) {
			t.Fatal("unexpected product delta", changed)
		}
		saveRecoveryJSON(t, filepath.Join(dir, p.id+"-verified.json"), final)
		t.Logf("WP02_VERIFIED project=%s execution=%s candidate=%s manifest=%s reserved=%d spent=%d", p.id, attempt.ID, candidate, w.Attempts[0].Verification.ManifestSHA256, final.Ledger.Reserved, final.Ledger.Spent)
	}
	selfWeb(t, webEnv, origin, entries["participant"], "inspect", automatic)
	if automatic {
		if delay := time.Until(controlExpiry); delay > 0 {
			time.Sleep(delay + time.Second)
		}
		selfWeb(t, webEnv, origin, entries["participant"], "expiration", true)
		saveRecoveryJSON(t, filepath.Join(dir, "automated-final.json"), map[string]*rdad.State{
			main.id: main.state(t, func(s *rdad.State) bool { return s.Work[selfWP].State == "accepted" }),
			peer.id: peer.state(t, func(s *rdad.State) bool { return len(s.Work[selfWP].Attempts) == 1 }),
		})
		return
	}
	t.Logf("WP02_OWNER_ENTRY %s expires=%s directory=%s", entries["participant"], expires.Format(time.RFC3339), dir)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	wait := time.NewTicker(2 * time.Second)
	defer wait.Stop()
	recorded := false
	for time.Now().Before(expires) {
		select {
		case <-ctx.Done():
			return
		case <-wait.C:
		}
		if recorded {
			continue
		}
		var final rdad.State
		if err := decodeProtectedRecord(filepath.Join(main.cfg.Directory, "controller", "phase.json"), 8<<20, &final); err != nil {
			t.Fatal(err)
		}
		for _, req := range final.Requests {
			if req.Decision != nil {
				saveRecoveryJSON(t, filepath.Join(dir, "owner-decision.json"), &final)
				t.Logf("WP02_OWNER_DECISION actor=%s action=%s timestamp=%s candidate=%s manifest=%s", req.Decision.Actor, req.Decision.Action, req.Decision.At.Format(time.RFC3339Nano), req.Target.CandidateSHA, req.Target.ManifestSHA256)
				recorded = true
			}
		}
	}
}
