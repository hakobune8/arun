package verify

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckEvidenceDoesNotRecreateMissingInput(t *testing.T) {
	repo, dir, contract, req := fixture(t)
	contract.Conditions[0].SHA256 = hash([]byte("Pass"))
	ctx := context.Background()
	observed, err := Run(ctx, repo, dir, contract, req)
	if err != nil || observed.Status != Pass {
		t.Fatalf("initial observation: %s %v", observed.Status, err)
	}
	if err := CheckEvidence(ctx, dir, contract, req, observed.ManifestSHA256); err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(dir, "blobs", observed.Manifest.Conditions[0].ArtifactSHA256)
	if err := os.Remove(blob); err != nil {
		t.Fatal(err)
	}
	if err := CheckEvidence(ctx, dir, contract, req, observed.ManifestSHA256); err == nil {
		t.Fatal("lost prerequisite accepted")
	}
	if _, err := os.Stat(blob); !os.IsNotExist(err) {
		t.Fatalf("missing artifact unexpectedly replaced: %v", err)
	}
}
