package verify

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestBehaviorContractRequiresProtectedReport(t *testing.T) {
	repo, dir, c, r := fixture(t)
	ctx := context.Background()
	out := rdadtest.PrivateTempDir(t)
	if err := os.Mkdir(filepath.Join(out, "blobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	k := Condition{ID: "legacy-read", Path: "checks/legacy.json", VerifierSHA256: hash([]byte("pinned program"))}
	c.Conditions = []Condition{k}
	id, _ := ContractDigest(c)
	observe := func(attempt string, code int, subject string) Result {
		t.Helper()
		r.AttemptID = attempt
		report := BehaviorReport{ID: k.ID, Commit: subject, ContractSHA256: id, VerifierSHA256: k.VerifierSHA256, TargetOS: c.TargetOS, ExitCode: &code, ObservedAt: time.Now().UTC()}
		raw, _ := json.Marshal(report)
		o := Output{k.Path, hash(raw)}
		b, _ := json.Marshal(buildReceipt{Commit: r.Commit, ContractSHA256: id, Outputs: []Output{o}})
		if err := os.WriteFile(filepath.Join(out, "blobs", o.SHA256), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, r.Commit+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := RunWithOutputs(ctx, repo, dir, c, r, out)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if x := observe("other-candidate", 0, "invalid"); x.Status != Blocked {
		t.Fatal(x.Status)
	}
	if x := observe("first", 1, r.Commit); x.Status != Fail {
		t.Fatal(x.Status)
	}
	if x := observe("repair", 0, r.Commit); x.Status != Pass || CheckEvidence(ctx, dir, c, r, x.ManifestSHA256) != nil {
		t.Fatal(x)
	}
}

func TestRetainedEvidenceAndDryRun(t *testing.T) {
	repo, dir, c, r := fixture(t)
	ctx := context.Background()
	c.Conditions[0].SHA256 = hash([]byte("Pass"))
	x, err := Run(ctx, repo, dir, c, r)
	if err != nil || x.Status != Pass {
		t.Fatal(err)
	}
	second := r
	second.ExecutionID = "other-wp"
	y, err := Run(ctx, repo, dir, c, second)
	if err != nil || y.Status != Pass {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "blobs"))
	if err != nil || len(entries) != 1 {
		t.Fatal("shared artifact was not deduplicated")
	}
	tmp := filepath.Join(dir, "blobs", ".pending-reproducible")
	if err := os.WriteFile(tmp, []byte("scratch"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := Cleanup(dir, "")
	if err != nil || plan.Reclaimable != 7 {
		t.Fatal(plan, err)
	}
	if _, err := Cleanup(dir, "a-stale-plan"); err != ErrCleanupChanged {
		t.Fatal(err)
	}
	if _, err := os.Stat(tmp); err != nil {
		t.Fatal("dry run removed a file")
	}
	done, err := Cleanup(dir, plan.Plan)
	if err != nil || done.Removed != 7 {
		t.Fatal(done, err)
	}
	next := r
	next.AttemptID = "hold"
	if blocked, err := RunWithPolicy(ctx, repo, dir, c, next, "", StoragePolicy{LimitBytes: 1}); err == nil || blocked.Status != Blocked {
		t.Fatal("full store accepted a new verification")
	}
	for _, test := range []struct {
		r  Request
		id string
	}{{r, x.ManifestSHA256}, {second, y.ManifestSHA256}} {
		if err := CheckEvidence(ctx, dir, c, test.r, test.id); err != nil {
			t.Fatal(err)
		}
	}
}
