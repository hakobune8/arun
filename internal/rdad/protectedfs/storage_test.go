package protectedfs_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/protectedfs"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestImmutableRecordAndOperationClaim(t *testing.T) {
	root := rdadtest.PrivateTempDir(t)
	claim := filepath.Join(root, "claim")
	if err := protectedfs.ClaimDirectory(claim); err != nil {
		t.Fatal(err)
	}
	if err := protectedfs.ClaimDirectory(claim); !errors.Is(err, os.ErrExist) {
		t.Fatalf("repeat claim: %v", err)
	}
	record := filepath.Join(claim, "record")
	for i, body := range []string{"original", "replacement"} {
		temp := filepath.Join(claim, body)
		if err := os.WriteFile(temp, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		err := protectedfs.Publish(temp, record)
		if i == 0 && err != nil || i == 1 && !errors.Is(err, os.ErrExist) {
			t.Fatalf("publish %s: %v", body, err)
		}
	}
	data, err := os.ReadFile(record)
	if err != nil || string(data) != "original" {
		t.Fatalf("published %q: %v", data, err)
	}
}
