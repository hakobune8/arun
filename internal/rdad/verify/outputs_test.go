package verify

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestIndependentBuildOutputsChangeAtTheSameCommit(t *testing.T) {
	repo, dir, c, r := fixture(t)
	c.Conditions[0].SHA256 = hash([]byte("Pass"))
	out := rdadtest.PrivateTempDir(t)
	blobs := filepath.Join(out, "blobs")
	if err := os.Mkdir(blobs, 0o700); err != nil {
		t.Fatal(err)
	}
	contractSHA, _ := ContractDigest(c)
	ctx := context.Background()
	build := func(id string, data []byte) Result {
		t.Helper()
		o := Output{Path: "dist/build.tar", SHA256: hash(data)}
		raw, err := json.Marshal(buildReceipt{Commit: r.Commit, ContractSHA256: contractSHA, Outputs: []Output{o}})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(blobs, o.SHA256), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(out, r.Commit+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		r.AttemptID = id
		res, err := RunWithOutputs(ctx, repo, dir, c, r, out)
		if err != nil || res.Status != Pass || len(res.Manifest.Outputs) != 1 {
			t.Fatalf("observe %s: %+v %v", id, res, err)
		}
		return res
	}
	a := build("build-a", []byte("build A"))
	b := build("build-b", []byte("build B"))
	if a.Manifest.Commit != b.Manifest.Commit || a.Manifest.Outputs[0] == b.Manifest.Outputs[0] || a.ManifestSHA256 == b.ManifestSHA256 {
		t.Fatal("output change failed to distinguish the targets")
	}
	r.AttemptID = "build-a"
	if err := CheckEvidence(ctx, dir, c, r, a.ManifestSHA256); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "blobs", a.Manifest.Outputs[0].SHA256)); err != nil {
		t.Fatal(err)
	}
	if err := CheckEvidence(ctx, dir, c, r, a.ManifestSHA256); err == nil {
		t.Fatal("missing previously reviewed build accepted")
	}
}
