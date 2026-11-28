package server

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad"
)

func registeredNativeFixture(t *testing.T, binary string) (rdadConfig, string, codexRegistration) {
	t.Helper()
	cfg, path, r := installDispatchFixture(t)
	cfg.NativeDirectory, cfg.CodexDirectory = cfg.CodexDirectory, ""
	r.Engine, r.OS, r.BinarySHA256 = "native", "linux", binary
	r.Capabilities = []string{"isolated", "build-os:linux", "runtime:node", "browser:firefox"}
	wp := &cfg.Plan.Packages[0]
	wp.Contract.TargetOS = "linux"
	wp.Capabilities = append([]string{"engine:native", "os:linux", "worker:" + r.Worker, "binary:" + binary}, r.Capabilities...)
	return cfg, path, r
}

func TestRDADRegisteredNativeSelection(t *testing.T) {
	const fakeSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for _, tc := range []string{"routed", "unregistered", "codex registration", "binary mismatch", "capability missing"} {
		t.Run(tc, func(t *testing.T) {
			cfg, path, r := registeredNativeFixture(t, fakeSHA)
			exchange := cfg.NativeDirectory
			switch tc {
			case "unregistered":
				cfg.NativeDirectory = ""
			case "codex registration":
				r.Engine = "codex"
			case "binary mismatch":
				r.BinarySHA256 = strings.Repeat("a", 64)
			case "capability missing":
				r.Capabilities = r.Capabilities[:len(r.Capabilities)-1]
			}
			saveRecoveryJSON(t, filepath.Join(exchange, "worker.json"), r)
			saveRecoveryJSON(t, path, cfg)
			c, err := (&Server{rdadPath: path}).rdadController(cfg)
			if err != nil {
				t.Fatal(err)
			}
			startRecoveryServer(t, path)
			state := waitForDispatchState(t, c, func(s *rdad.State) bool {
				w := s.Work[recoveryWP]
				return w != nil && (w.State == "blocked" || w.State == "reconciling")
			})
			jobs, err := os.ReadDir(filepath.Join(exchange, "jobs"))
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc == "routed" {
				want = 1
			}
			if len(jobs) != want || len(state.Work[recoveryWP].Attempts) != want || state.Ledger.Reserved != int64(want) {
				t.Fatalf("selection %s jobs=%d state=%+v", tc, len(jobs), state.Work[recoveryWP])
			}
		})
	}
}

func TestRDADRegisteredNativeWorker(t *testing.T) {
	transport := os.Getenv("ARUN_TEST_NATIVE_TRANSPORT")
	if transport == "" {
		t.Skip("requires a registered isolated Linux worker transport")
	}
	binary := os.Getenv("ARUN_TEST_NATIVE_SHA256")
	cfg, path, r := registeredNativeFixture(t, binary)
	if os.Getenv("ARUN_TEST_VERIFY_LINK") != "" {
		installIndependentFixture(t, &cfg, "registered-native")
	}
	saveRecoveryJSON(t, filepath.Join(cfg.NativeDirectory, "worker.json"), r)
	saveRecoveryJSON(t, path, cfg)
	c, err := (&Server{rdadPath: path}).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, stop := startRecoveryServer(t, path)
	s := waitForDispatchState(t, c, func(s *rdad.State) bool { return s.Work[recoveryWP].State == "reconciling" })
	a := s.Work[recoveryWP].Attempts[0]
	receiver, err := NativeReceiver(path, r.Worker, binary)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	run := func(ctx context.Context, job []byte) ([]byte, error) {
		calls++
		cmd := exec.CommandContext(ctx, transport)
		cmd.Stdin = bytes.NewReader(job)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Logf("worker: %s", stderr.String())
		}
		return out, err
	}
	rc, err := receiver.Receive(context.Background(), a.ID, run)
	if err != nil {
		t.Fatal(err)
	}
	again, err := receiver.Receive(context.Background(), a.ID, run)
	if err != nil || rc != again || calls != 1 {
		t.Fatal("duplicate delivery reran worker or changed receipt", err)
	}
	stop()
	startRecoveryServer(t, path)
	final := waitForDispatchState(t, c, func(s *rdad.State) bool { return s.Work[recoveryWP].Attempts[0].Terminated && s.Ledger.Reserved == 0 })
	got := final.Work[recoveryWP].Attempts[0]
	if got.CandidateSHA != rc.Candidate || final.Ledger.Spent != 1 || len(final.Work[recoveryWP].Attempts) != 1 {
		t.Fatal("worker, ledger or attempt differs")
	}
	if cfg.IndependentVerifier != nil {
		exerciseIndependentDeliveries(t, &cfg, c, "registered-native")
	}
	raw, _ := json.Marshal(map[string]any{"execution": got.ID, "attempt": got.Number, "generation": got.Generation, "receipt": rc, "ledger": final.Ledger, "worker": r.Worker, "binary": binary, "workerInvocations": calls})
	t.Logf("REGISTERED_NATIVE %s", raw)
}
