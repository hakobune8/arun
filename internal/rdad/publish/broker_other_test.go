//go:build !darwin && !linux

package publish

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicationRequiresSupportedFence(t *testing.T) {
	root := t.TempDir()
	b := Broker{RemoteRoot: root, CandidateGitDir: filepath.Join(root, "candidate.git")}
	g := Grant{Remote: "pilot.git", Ref: "refs/heads/pilot/integration", ExpectedOld: Absent}
	ctx := context.Background()
	if _, err := b.Observe(ctx, g); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("observe without a publication fence: %v", err)
	}
	lease, err := os.CreateTemp(root, "lease")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	err = b.Push(ctx, g, "unused", strings.Repeat("1", 40), lease, func() error {
		t.Fatal("dispatch reached without a publication fence")
		return nil
	})
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("push without a publication fence: %v", err)
	}
}
