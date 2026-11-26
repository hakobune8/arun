package native

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
		cmd := exec.Command(gitBinary(), args...)
		cmd.Dir = source
		cmd.Env = gitEnv()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "--template=", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(source, "old"), []byte("seed"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "old")
	run("commit", "-m", "base")
	base := run("rev-parse", "HEAD")
	a := Adapter{SourceRepo: source, StoreDir: filepath.Join(t.TempDir(), "private")}
	ctx := context.Background()
	req := Request{BaseSHA: base, ExecutionID: "run-1", Attempt: 1, Edits: []Edit{{Path: "old", Content: "incomplete"}}}
	first, err := a.Build(ctx, req)
	if err != nil {
		t.Fatal(err)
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
	req.Edits = append(req.Edits, Edit{Path: "sub/second.txt", Content: "second"})
	second, err := a.Build(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if first == second || run("--git-dir", a.GitDir(), "show", first+":old") != "incomplete" ||
		run("--git-dir", a.GitDir(), "show", second+":old") != "verified" ||
		run("--git-dir", a.GitDir(), "show", second+":sub/second.txt") != "second" ||
		run("--git-dir", a.GitDir(), "rev-parse", second+"^") != first ||
		run("rev-parse", "HEAD") != base || run("status", "--porcelain") != "" {
		t.Fatal("unexpected candidate or source state")
	}
	b := Adapter{SourceRepo: source, StoreDir: filepath.Join(t.TempDir(), "private")}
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
