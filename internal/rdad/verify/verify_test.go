package verify

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func localGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	// #nosec G204 -- callers use fixture-owned Git operations and paths in a temporary repository.
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@localhost", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@localhost")
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", args[0], err, b)
	}
	return strings.TrimSpace(string(b))
}

func fixture(t *testing.T) (repo, dir string, c Contract, r Request) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("protected evidence store unavailable on this platform")
	}
	repo, dir = t.TempDir(), rdadtest.PrivateTempDir(t)
	localGit(t, repo, "init", "-q")
	if err := os.Mkdir(filepath.Join(repo, "dist"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo, "dist", "output")
	if err := os.WriteFile(path, []byte("Pass"), 0o600); err != nil {
		t.Fatal(err)
	}
	localGit(t, repo, "add", "--", "dist/output")
	localGit(t, repo, "-c", "commit.gpgSign=false", "commit", "-qm", "initial")
	c = Contract{Version: "v1", TargetOS: runtime.GOOS, Conditions: []Condition{{ID: "output", Path: "dist/output", SHA256: hash([]byte("approved"))}}}
	r = Request{Commit: localGit(t, repo, "rev-parse", "HEAD"), ExecutionID: "execution-1", AttemptID: "initial"}
	return
}

func TestSealedCommitRetryAndCAS(t *testing.T) {
	repo, dir, c, r := fixture(t)
	ctx := context.Background()
	// "Pass" in a tracked artifact and a passing uncommitted worktree
	// are neither a trusted result nor observations of the specified commit.
	if err := os.WriteFile(filepath.Join(repo, "dist", "output"), []byte("approved"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := Run(ctx, repo, dir, c, r)
	if err != nil || first.Status != Fail || first.Manifest.Conditions[0].ArtifactSHA256 != hash([]byte("Pass")) {
		t.Fatalf("first: %+v %v", first, err)
	}
	localGit(t, repo, "add", "--", "dist/output")
	localGit(t, repo, "-c", "commit.gpgSign=false", "commit", "-qm", "repair")
	retry := Request{Commit: localGit(t, repo, "rev-parse", "HEAD"), ExecutionID: r.ExecutionID, AttemptID: "retry-1", Retry: true}
	second, err := Run(ctx, repo, dir, c, retry)
	if err != nil || second.Status != Pass || !second.Manifest.Retry || second.Manifest.ActualOS != c.TargetOS || second.Manifest.ObservedAt.IsZero() {
		t.Fatalf("retry: %+v %v", second, err)
	}
	for _, want := range []Result{first, second} {
		got, e := Run(ctx, repo, dir, c, want.Manifest.Request)
		if e != nil || !reflect.DeepEqual(want, got) {
			t.Fatalf("non-idempotent receipt: %+v %v", got, e)
		}
	}
	changed := retry
	changed.Commit = r.Commit
	if got, e := Run(ctx, repo, dir, c, changed); e == nil || got.Status != Blocked {
		t.Fatal("attempt accepted changed input")
	}
	// A second WP shares the verified blob through the same store.
	retry.ExecutionID = "wp-two"
	third, e := Run(ctx, repo, dir, c, retry)
	if e != nil || third.Status != Pass || third.ManifestSHA256 == second.ManifestSHA256 {
		t.Fatal("missing independent second WP observation", e)
	}
	entries, e := os.ReadDir(filepath.Join(dir, "blobs"))
	if e != nil || len(entries) != 2 {
		t.Fatal("expected one distinct failed blob and one shared verified blob", len(entries), e)
	}
	retry.AttemptID = "out-of-budget"
	if got, e := RunWithLimit(ctx, repo, dir, c, retry, 1); e == nil || got.Status != Blocked || got.ManifestSHA256 != "" {
		t.Fatal("capacity exhaustion issued a result", got, e)
	}
	if got, e := Run(ctx, repo, dir, c, first.Manifest.Request); e != nil || got.ManifestSHA256 != first.ManifestSHA256 {
		t.Fatal("first failure lost after capacity stop", e)
	}
	// An altered CAS file cannot authenticate a prior receipt or a new pass.
	if err := os.WriteFile(filepath.Join(dir, "blobs", c.Conditions[0].SHA256), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, e := Run(ctx, repo, dir, c, second.Manifest.Request); e == nil || got.Status != Blocked {
		t.Fatal("accepted damaged artifact", got, e)
	}
}

func TestEmptyUnsafeAndUnsupportedNeverPass(t *testing.T) {
	repo, dir, c, r := fixture(t)
	ctx := context.Background()
	zero := Contract{Version: c.Version, TargetOS: c.TargetOS}
	if a, e := Run(ctx, repo, dir, zero, r); e == nil || a.Status != Blocked {
		t.Fatal("empty approved conditions passed")
	}
	for _, path := range []string{"", "/abs", "../else", ".git/config", "a\\b", "./a", "a/\n", "x:y"} {
		k := c.Conditions[0]
		k.Path = path
		invalid := Contract{Version: c.Version, TargetOS: c.TargetOS, Conditions: []Condition{k}}
		if _, e := ContractDigest(invalid); e == nil {
			t.Fatalf("accepted unsafe path %q", path)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "dist", "empty"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "dist", "large"), make([]byte, maxBlob+1), 0o600); err != nil {
		t.Fatal(err)
	}
	localGit(t, repo, "add", "--", "dist")
	// The verifier reads Git object modes. Stage a symlink without requiring
	// permission to create links on the host filesystem.
	linkBlob := localGit(t, repo, "rev-parse", "HEAD:dist/output")
	localGit(t, repo, "update-index", "--add", "--cacheinfo", "120000,"+linkBlob+",dist/link")
	localGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+r.Commit+",module")
	localGit(t, repo, "-c", "commit.gpgSign=false", "commit", "-qm", "invalid artifacts")
	r.Commit = localGit(t, repo, "rev-parse", "HEAD")
	type sample struct{ path, status string }
	for _, w := range []sample{{"dist/link", Fail}, {"dist/missing", Fail}, {"dist", Fail}, {"dist/empty", Fail}, {"module", Fail}, {"dist/large", Blocked}} {
		r.AttemptID = "check-" + w.path
		c.Conditions[0].Path = w.path
		got, e := Run(ctx, repo, dir, c, r)
		if e != nil || got.Status != w.status || got.Manifest.Conditions[0].ArtifactSHA256 != "" {
			t.Fatalf("%s: %+v %v", w.path, got, e)
		}
	}
	r.AttemptID = "wrong-environment"
	c.TargetOS = "unavailable"
	if got, e := Run(ctx, repo, dir, c, r); e != nil || got.Status != Blocked || got.Manifest.ActualOS != runtime.GOOS {
		t.Fatal("unsupported environment accepted", got, e)
	}
	c.TargetOS = runtime.GOOS
	r.AttemptID = "no-object"
	r.Commit = strings.Repeat("a", 40)
	if got, e := Run(ctx, repo, dir, c, r); e != nil || got.Status != Blocked {
		t.Fatal("absent commit accepted", got, e)
	}
	r.Commit = "HEAD"
	if got, e := Run(ctx, repo, dir, c, r); e == nil || got.Status != Blocked {
		t.Fatal("symbolic candidate accepted", got, e)
	}
}

func TestContractIdentityAndDedicatedDirectory(t *testing.T) {
	repo, dir, c, r := fixture(t)
	c.Conditions = append(c.Conditions, Condition{ID: "other", Path: "other", SHA256: hash([]byte("hi"))})
	a, e := ContractDigest(c)
	if e != nil {
		t.Fatal(e)
	}
	c.Conditions[0], c.Conditions[1] = c.Conditions[1], c.Conditions[0]
	b, e := ContractDigest(c)
	if e != nil || a != b {
		t.Fatal("condition order changed identity")
	}
	c.Conditions[0].ID = c.Conditions[1].ID
	if _, e = ContractDigest(c); e == nil {
		t.Fatal("duplicate accepted")
	}
	c.Conditions = c.Conditions[:1]
	if e = os.WriteFile(filepath.Join(dir, "unrelated"), []byte("protected"), 0o600); e != nil {
		t.Fatal(e)
	}
	got, e := Run(context.Background(), repo, dir, c, r)
	if e == nil || got.Status != Blocked {
		t.Fatal("unrelated directory used for evidence", got, e)
	}
	if entries, e := os.ReadDir(dir); e != nil || len(entries) != 1 {
		t.Fatal("unrelated directory changed")
	}
	if got, e = Run(context.Background(), repo, repo, c, r); e == nil || got.Status != Blocked {
		t.Fatal("overlapping root used for evidence")
	}
}

func TestVerifierExclusiveWriterAndFreeSpace(t *testing.T) {
	repo, dir, contract, req := fixture(t)
	contract.Conditions[0].SHA256 = hash([]byte("Pass"))
	ctx := context.Background()
	unlock, err := lockStore(filepath.Join(dir, ".writer"))
	if err != nil {
		t.Fatal(err)
	}
	held, err := Run(ctx, repo, dir, contract, req)
	unlock()
	if err == nil || held.Status != Blocked || held.ManifestSHA256 != "" {
		t.Fatalf("concurrent writer produced a receipt: %+v, %v", held, err)
	}
	held, err = RunWithPolicy(ctx, repo, dir, contract, req, "", StoragePolicy{MinFreeBytes: math.MaxInt64})
	if err == nil || !strings.Contains(held.Reason, "insufficient free space") || held.ManifestSHA256 != "" {
		t.Fatalf("minimum free space failed to stop publication: %+v, %v", held, err)
	}
	got, err := Run(ctx, repo, dir, contract, req)
	if err != nil || got.Status != Pass || got.ManifestSHA256 == "" {
		t.Fatalf("after release: %+v, %v", got, err)
	}
}
