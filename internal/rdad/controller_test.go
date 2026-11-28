package rdad

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func testPlan() Plan {
	contract := verify.Contract{Version: "spec-1", TargetOS: "darwin", Conditions: []verify.Condition{
		{ID: "output", Path: "value.txt", SHA256: strings.Repeat("a", 64)},
	}}
	first := Package{ID: "first", BaseSHA: strings.Repeat("b", 40), Contract: contract, Capabilities: []string{"isolated"},
		Attempts: []Revision{{Units: 3, Edits: []native.Edit{{Path: "value.txt", Content: "first"}}}, {Units: 3, Edits: []native.Edit{{Path: "value.txt", Content: "fix"}}}}}
	second := first
	second.ID = "second"
	second.DependsOn = []string{"first"}
	second.Attempts = first.Attempts[:1]
	return Plan{Goal: "goal", Phase: "mvp", Version: "ip-1", Owner: "owner", Budget: 10, Expires: time.Now().Add(time.Hour),
		Operations: []string{"build", "verify", "retry"}, Packages: []Package{first, second}}
}

func fixtureBuild(_ context.Context, r native.Request) (string, error) {
	if r.Attempt == 1 {
		return strings.Repeat("c", 40), nil
	}
	return strings.Repeat("d", 40), nil
}

func fixtureReceipt(approved verify.Contract, in verify.Request, pass bool) verify.Result {
	digest, _ := verify.ContractDigest(approved)
	m := verify.Manifest{Request: in, Verifier: "fixed fixture", ObservedAt: time.Now().UTC(),
		ContractVersion: approved.Version, ContractSHA256: digest, TargetOS: approved.TargetOS,
		ActualOS: approved.TargetOS, Status: "Pass"}
	for _, cond := range approved.Conditions {
		row := verify.ConditionResult{ID: cond.ID, Path: cond.Path, ExpectedSHA256: cond.SHA256, ArtifactSHA256: cond.SHA256, Status: "Pass"}
		if !pass {
			row.Status = "Fail"
			row.ArtifactSHA256 = strings.Repeat("e", 64)
			m.Status = "Fail"
			m.Reason = "content mismatch"
			m.ExitCode = 1
		}
		m.Conditions = append(m.Conditions, row)
	}
	sha, _ := fingerprint(m)
	return verify.Result{Status: m.Status, Reason: m.Reason, ManifestSHA256: sha, Manifest: m}
}

func passVerify(_ context.Context, approved verify.Contract, in verify.Request) (verify.Result, error) {
	return fixtureReceipt(approved, in, true), nil
}

func fixtureController(t *testing.T, dir string, p *Plan, build BuildFunc, check VerifyFunc) *Controller {
	t.Helper()
	c, err := Open(dir, p, build, check)
	if err != nil {
		t.Fatal(err)
	}
	c.hostOS = "darwin"
	c.supported = func() bool { return true }
	c.CheckEvidence = func(context.Context, verify.Contract, verify.Request, string) error { return nil }
	return c
}

func TestFailedWindowRetryAndDependentExecuteOnce(t *testing.T) {
	p := testPlan()
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	builds := 0
	build := func(ctx context.Context, r native.Request) (string, error) {
		builds++
		if r.Attempt == 2 && r.BaseSHA != strings.Repeat("c", 40) {
			t.Fatalf("wrong correction base %s", r.BaseSHA)
		}
		return fixtureBuild(ctx, r)
	}
	verifications := 0
	check := func(ctx context.Context, approved verify.Contract, req verify.Request) (verify.Result, error) {
		verifications++
		return fixtureReceipt(approved, req, verifications > 1), nil
	}
	ctx := context.Background()
	c := fixtureController(t, dir, &p, build, check)
	st, err := c.Start(ctx, "start-request")
	if err != nil {
		t.Fatal(err)
	}
	if st.Work["first"].State != "failed" || st.Work["second"].State != "pending" || builds != 1 {
		t.Fatalf("unexpected first result: %+v", st)
	}
	if _, err = c.Retry(ctx, "start-request", "first"); !errors.Is(err, ErrConflict) {
		t.Fatalf("key reused for different spec: %v", err)
	}
	reopened := fixtureController(t, dir, &p, build, check)
	st, err = reopened.Retry(ctx, "retry-request", "first")
	if err != nil {
		t.Fatal(err)
	}
	if st.Work["first"].State != "verified" || st.Work["second"].State != "awaiting_acceptance" || builds != 3 {
		t.Fatalf("dependent execution: %+v", st)
	}
	if st.Work["first"].Attempts[0].Verification.Status != "Fail" || !st.Work["first"].Attempts[1].Verification.Manifest.Retry {
		t.Fatal("lost verification windows")
	}
	if _, err = reopened.Retry(ctx, "retry-request", "first"); err != nil {
		t.Fatal(err)
	}
	if _, err = reopened.Start(ctx, "start-request"); err != nil {
		t.Fatal(err)
	}
	if builds != 3 || verifications != 3 || reopened.available(st) != 1 {
		t.Fatalf("redelivery changed budget/attempts")
	}
}

func TestGrantCapabilitiesBudgetAndInvalidReceiptFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(*Plan)
		isolated bool
	}{
		{"revoked", func(p *Plan) { p.Revoked = true }, true},
		{"expired", func(p *Plan) { p.Expires = time.Now().Add(-time.Hour) }, true},
		{"missing-verify", func(p *Plan) { p.Operations = []string{"build"} }, true},
		{"capability", func(p *Plan) { p.Packages[0].Capabilities = []string{"GUI"} }, true},
		{"target", func(p *Plan) { p.Packages[0].Contract.TargetOS = "windows" }, true},
		{"budget", func(p *Plan) { p.Budget = 2 }, true},
		{"isolation", func(*Plan) {}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPlan()
			tc.change(&p)
			c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, func(context.Context, native.Request) (string, error) { t.Fatal("dispatched"); return "", nil }, passVerify)
			c.supported = func() bool { return tc.isolated }
			st, err := c.Start(context.Background(), "start")
			if err != nil {
				t.Fatal(err)
			}
			if st.Work["first"].State != "blocked" || len(st.Work["first"].Attempts) != 0 || st.Work["second"].State != "pending" {
				t.Fatal("preflight did not stop work")
			}
		})
	}
	for _, mode := range []string{"no-manifest", "wrong-candidate", "empty-checks"} {
		t.Run(mode, func(t *testing.T) {
			p := testPlan()
			check := func(_ context.Context, approved verify.Contract, in verify.Request) (verify.Result, error) {
				out := fixtureReceipt(approved, in, true)
				switch mode {
				case "no-manifest":
					out.ManifestSHA256 = ""
				case "wrong-candidate":
					out.Manifest.Commit = strings.Repeat("f", 40)
					out.ManifestSHA256, _ = fingerprint(out.Manifest)
				case "empty-checks":
					out.Manifest.Conditions = nil
					out.ManifestSHA256, _ = fingerprint(out.Manifest)
				}
				return out, nil
			}
			c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, fixtureBuild, check)
			st, err := c.Start(context.Background(), "start")
			if err != nil || st.Work["first"].State != "blocked" || st.Work["second"].State != "pending" {
				t.Fatalf("false authority: %v %v", st, err)
			}
		})
	}
}

func TestResumeUsesSameIntentAndDurableReservation(t *testing.T) {
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	p := testPlan()
	ctx := context.Background()
	handles := map[string]bool{}
	var stop = errors.New("simulated interruption after durable adapter accept")
	dead := fixtureController(t, dir, &p, func(_ context.Context, r native.Request) (string, error) {
		handles[r.ExecutionID] = true
		panic(stop)
	}, passVerify)
	func() {
		defer func() {
			if recover() != stop {
				t.Fatal("missing interruption")
			}
		}()
		_, _ = dead.Start(ctx, "one")
	}()
	st, err := dead.Snapshot()
	if err != nil || len(st.Work["first"].Attempts) != 1 || st.Work["first"].Attempts[0].Spent != nil || dead.available(st) != 7 {
		t.Fatalf("lost durable reservation: %v %v", st, err)
	}
	var recoveries int
	reopened := fixtureController(t, dir, &p, func(ctx context.Context, req native.Request) (string, error) {
		if handles[req.ExecutionID] {
			recoveries++
		}
		handles[req.ExecutionID] = true
		return fixtureBuild(ctx, req)
	}, passVerify)
	st, err = reopened.Pump(ctx)
	if err != nil || recoveries != 1 || len(handles) != 2 || len(st.Work["first"].Attempts) != 1 || reopened.available(st) != 4 {
		t.Fatalf("replay duplicated a side effect/charge: %v %d %d %v", st, recoveries, len(handles), err)
	}
}

func TestWriterExclusionUnknownSpendAndGrantRecheck(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	p := testPlan()
	entered := make(chan struct{})
	finish := make(chan struct{})
	one := fixtureController(t, dir, &p, func(_ context.Context, r native.Request) (string, error) {
		close(entered)
		<-finish
		return "", errors.New("lost worker response")
	}, passVerify)
	two := fixtureController(t, dir, &p, fixtureBuild, passVerify)
	done := make(chan error, 1)
	go func() { _, err := one.Start(ctx, "one"); done <- err }()
	<-entered
	if _, err := two.Start(ctx, "two"); !errors.Is(err, ErrBusy) {
		t.Errorf("second writer got %v", err)
	}
	close(finish)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	st, err := two.Snapshot()
	if err != nil || st.Work["first"].State != "blocked" || two.available(st) != 7 || st.Work["first"].Attempts[0].Spent != nil {
		t.Fatalf("unknown reservation released: %v %v", st, err)
	}
	revoked := false
	other := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, fixtureBuild, func(ctx context.Context, c verify.Contract, r verify.Request) (verify.Result, error) {
		revoked = true
		return passVerify(ctx, c, r)
	})
	other.CurrentPlan = func() (Plan, error) { g := p; g.Revoked = revoked; return g, nil }
	st, err = other.Start(ctx, "start")
	if err != nil || st.Work["first"].State != "blocked" || st.Work["second"].State != "pending" {
		t.Fatalf("revoked grant progressed: %v %v", st, err)
	}
	if _, err = os.Stat(filepath.Join(dir, "phase.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRestartRechecksProtectedDependencyEvidenceBeforeDispatch(t *testing.T) {
	for _, mode := range []string{"intact", "missing", "no-checker"} {
		t.Run(mode, func(t *testing.T) {
			p := testPlan()
			dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
			evidencePath := filepath.Join(rdadtest.PrivateTempDir(t), "manifest")
			ctx, pause := context.WithCancel(context.Background())
			defer pause()
			calls := 0
			build := func(ctx context.Context, r native.Request) (string, error) { calls++; return fixtureBuild(ctx, r) }
			first := fixtureController(t, dir, &p, build, func(_ context.Context, approved verify.Contract, r verify.Request) (verify.Result, error) {
				result := fixtureReceipt(approved, r, true)
				if err := os.WriteFile(evidencePath, []byte(result.ManifestSHA256), 0o600); err != nil {
					t.Fatal(err)
				}
				pause() // retain the first observation and stop before dispatching its successor
				return result, nil
			})
			st, err := first.Start(ctx, "start")
			if !errors.Is(err, context.Canceled) || calls != 1 || st.Work["first"].State != "verified" ||
				len(st.Work["second"].Attempts) != 0 {
				t.Fatalf("unexpected interruption: %+v %v", st, err)
			}
			if mode == "missing" {
				if err = os.Remove(evidencePath); err != nil {
					t.Fatal(err)
				}
			}
			again := fixtureController(t, dir, &p, build, passVerify)
			if mode == "no-checker" {
				again.CheckEvidence = nil
			} else {
				again.CheckEvidence = func(_ context.Context, approved verify.Contract, r verify.Request, sha string) error {
					prior := st.Work["first"].Attempts[0]
					if approved.Version != p.Packages[0].Contract.Version || r.Commit != prior.CandidateSHA || r.AttemptID != prior.ID {
						t.Fatal("evidence checker received the wrong subject")
					}
					data, readErr := os.ReadFile(evidencePath)
					if readErr != nil {
						return readErr
					}
					if string(data) != sha {
						return errors.New("incorrect protected digest")
					}
					return nil
				}
			}
			st, err = again.Pump(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if mode == "intact" {
				if calls != 2 || st.Work["second"].State != "awaiting_acceptance" {
					t.Fatal("valid dependency did not dispatch")
				}
			} else if calls != 1 || st.Work["second"].State != "blocked" || len(st.Work["second"].Attempts) != 0 {
				t.Fatal("missing evidence was allowed to reserve or dispatch a successor")
			}
		})
	}
}

func TestInvalidNativeRevisionRejectedBeforeOpeningStore(t *testing.T) {
	tests := map[string]func(*Package){
		"sha256-base": func(w *Package) { w.BaseSHA = strings.Repeat("b", 64) },
		"duplicate": func(w *Package) {
			w.Attempts[1].Edits = append(w.Attempts[1].Edits, native.Edit{Path: "Value.txt", Content: "case duplicate"})
		},
		"invalid-path": func(w *Package) { w.Attempts[1].Edits[0].Path = "../value.txt" },
		"oversize":     func(w *Package) { w.Attempts[1].Edits[0].Content = strings.Repeat("x", (1<<20)+1) },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			p := testPlan()
			mutate(&p.Packages[0])
			dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
			_, err := Open(dir, &p, fixtureBuild, passVerify)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("invalid revision: %v", err)
			}
			if _, err = os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("state was created for an invalid revision")
			}
		})
	}
}
