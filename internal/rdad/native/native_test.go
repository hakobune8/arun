package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/gittool"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == WorkerArg {
		if err := MainWorker(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestApprovedPaths(t *testing.T) {
	for _, edits := range [][]Edit{
		nil, {{Path: "../a", Content: "x"}}, {{Path: "/abs", Content: "x"}},
		{{Path: ".git/config", Content: "x"}}, {{Path: "a", Content: "a"}, {Path: "A", Content: "b"}},
		{{Path: "file", Content: "a"}, {Path: "file/sub", Content: "b"}}, {{Path: "s", Content: strings.Repeat("x", maxContent+1)}},
	} {
		if validateEdits(edits) == nil {
			t.Fatal("unsafe or incomplete edits accepted")
		}
	}
	for _, raw := range []string{`{"path":"bundle.js","delete":true,"content":"x"}`, `{"path":"bundle.js","delete":true,"content":""}`} {
		var edit Edit
		if err := json.Unmarshal([]byte(raw), &edit); err == nil {
			t.Fatal("deletion included content")
		}
	}
	if err := validateEdits([]Edit{{Path: "a/note.md", Content: "ok"}, {Path: "b.txt", Content: "ok"}}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerFailsClosed(t *testing.T) {
	if !platformAvailable() {
		if _, err := (Adapter{}).Build(context.Background(), Request{}); !errors.Is(err, ErrIsolation) {
			t.Fatalf("want blocked, got %v", err)
		}
	}
	t.Setenv("ARUN_RDAD_BOUNDARY", "")
	if MainWorker() == nil {
		t.Fatal("missing isolation accepted")
	}
}

func TestExistingGitStorePermissions(t *testing.T) {
	for _, subdir := range []string{".", "objects", "refs"} {
		t.Run(subdir, func(t *testing.T) {
			ctx := context.Background()
			a := Adapter{StoreDir: filepath.Join(rdadtest.PrivateTempDir(t), "store")}
			if err := a.Prepare(ctx); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(a.GitDir(), subdir)
			setOtherStoreAccess(t, path, false)
			if err := a.Prepare(ctx); err != nil {
				t.Fatalf("reopen read-only Git directory: %v", err)
			}
			setOtherStoreAccess(t, path, true)
			if err := a.Prepare(ctx); err == nil {
				t.Error("reopened a Git directory writable by other users")
			}
			if _, err := a.ObserveHandle(ctx, "sample"); err == nil {
				t.Error("observed a handle in a Git directory writable by other users")
			}
		})
	}
}

func TestDisposableNative(t *testing.T) {
	if err := checkSupport(context.Background()); err != nil {
		if os.Getenv("ARUN_REQUIRE_NATIVE_TEST") == "1" {
			t.Fatal(err)
		}
		t.Skipf("isolated Native worker unavailable: %v", err)
	}
	source := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		// #nosec G204 -- fixed Git fixture commands in a temporary repository.
		cmd := exec.Command(gittool.Installed(), args...)
		cmd.Dir = source
		cmd.Env = gitEnv()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "--template=", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(source, "old"), []byte("seed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "retired.js"), []byte("old bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "old", "retired.js")
	run("commit", "-m", "base")
	base := run("rev-parse", "HEAD")
	a := Adapter{SourceRepo: source, StoreDir: filepath.Join(t.TempDir(), "private")}
	ctx := context.Background()
	req := Request{BaseSHA: base, ExecutionID: "run-1", Attempt: 1, Edits: []Edit{{Path: "old", Content: "incomplete"}}}
	if _, err := a.ObserveHandle(ctx, req.ExecutionID); err == nil {
		t.Fatal("missing store reported as unstarted")
	}
	if err := a.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if none, err := a.ObserveHandle(ctx, req.ExecutionID); err != nil || none.Accepted || none.Started {
		t.Fatalf("empty healthy store: %+v %v", none, err)
	}
	// Simulate a stopped supervisor immediately after the durable acceptance CAS.
	if _, _, err := a.acceptHandle(ctx, recordFor(req)); err != nil {
		t.Fatal(err)
	}
	if waiting, err := a.ObserveHandle(ctx, req.ExecutionID); err != nil || !waiting.Accepted || waiting.Started || waiting.Terminal {
		t.Fatalf("accepted handle: %+v %v", waiting, err)
	}
	first, err := a.Build(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if seen, err := a.ObserveHandle(ctx, req.ExecutionID); err != nil || !seen.Terminal || !seen.KnownUsage || seen.CandidateSHA != first || seen.ChangedFiles != 1 {
		t.Fatalf("completed handle: %+v %v", seen, err)
	}
	replay, err := a.Build(ctx, req)
	if err != nil || replay != first {
		t.Fatalf("replay %s, %v", replay, err)
	}
	req.Edits[0].Content = "verified"
	if _, err := a.Build(ctx, req); err == nil {
		t.Fatal("changed request accepted under same execution")
	}
	req.ExecutionID = "run-2"
	req.Attempt = 2
	req.BaseSHA = first
	req.Edits = append(req.Edits, Edit{Path: "sub/second.txt", Content: "second"}, Edit{Path: "retired.js", Delete: true})
	second, err := a.Build(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if seen, err := a.ObserveHandle(ctx, req.ExecutionID); err != nil || seen.ChangedFiles != 3 || !seen.KnownUsage {
		t.Fatalf("changed file meter: %+v %v", seen, err)
	}
	if first == second || run("--git-dir", a.GitDir(), "show", first+":old") != "incomplete" ||
		run("--git-dir", a.GitDir(), "show", second+":old") != "verified" ||
		run("--git-dir", a.GitDir(), "show", second+":sub/second.txt") != "second" ||
		run("--git-dir", a.GitDir(), "ls-tree", second, "--", "retired.js") != "" ||
		run("--git-dir", a.GitDir(), "rev-parse", second+"^") != first ||
		run("rev-parse", "HEAD") != base || run("status", "--porcelain") != "" {
		t.Fatal("unexpected candidate or source state")
	}
	unknown := req
	unknown.ExecutionID = "unobserved-child"
	h, oid, err := a.acceptHandle(ctx, recordFor(unknown))
	if err != nil {
		t.Fatal(err)
	}
	h.State = "started"
	if _, err = a.saveHandle(ctx, &h, oid); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Build(ctx, unknown); err == nil {
		t.Fatal("uncertain execution was dispatched twice")
	}
	if seen, err := a.ObserveHandle(ctx, unknown.ExecutionID); err != nil || !seen.Started || seen.Terminal || seen.KnownUsage {
		t.Fatalf("lost execution: %+v %v", seen, err)
	}
	b := Adapter{SourceRepo: source, StoreDir: filepath.Join(t.TempDir(), "private")}
	if err := b.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	firstCopy := req
	firstCopy.ExecutionID, firstCopy.Attempt, firstCopy.BaseSHA, firstCopy.Edits = "run-1", 1, base, []Edit{{Path: "old", Content: "incomplete"}}
	if got, err := b.Build(ctx, firstCopy); err != nil || got != first {
		t.Fatalf("first candidate replay: %s %v", got, err)
	}
	independent, err := b.Build(ctx, req)
	if err != nil || independent != second {
		t.Fatalf("fixed input produced different SHA: %s %v", independent, err)
	}
}
