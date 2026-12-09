// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"errors"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestWP02CatalogPersistenceFailsClosed(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("durable catalog currently requires Linux or macOS")
	}
	auth := func(string, Identity, CatalogRole) bool { return true }
	for _, mode := range []string{"concurrent-writer", "missing-ledger", "invalid-ledger", "write-error", "retained-revocations"} {
		t.Run(mode, func(t *testing.T) {
			dir := rdadtest.PrivateTempDir(t)
			c, err := OpenCatalog(dir, auth, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			id := Identity{"p", 1}
			b := []byte("fixture")
			d := Original{"o", "v1", hash(b), "local:test"}
			p := Preset{ID: "m", Version: "v1", Route: "route", Deployment: "deployment", LimitMicros: 1}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "concurrent-writer":
				if other, e := OpenCatalog(dir, auth, time.Now); e == nil {
					_ = other.Close()
					t.Fatal("second writer accepted")
				}
			case "missing-ledger", "invalid-ledger":
				must(c.Close())
				file := filepath.Join(dir, "catalog.json")
				if mode == "missing-ledger" {
					must(os.Remove(file))
				} else {
					must(os.WriteFile(file, []byte(`{"schema":1} trailing`), 0o600))
				}
				if _, e := OpenCatalog(dir, auth, time.Now); !errors.Is(e, ErrInvalid) {
					t.Fatalf("invalid catalog was accepted: %v", e)
				}
			case "write-error":
				// Force a publish error without changing the process permissions.
				file := filepath.Join(dir, "catalog.json")
				must(os.Remove(file))
				must(os.Mkdir(file, 0o700))
				if e := c.IssuePreset("operator", id, &p); e == nil {
					t.Fatal("reported an uncommitted operation")
				}
				if _, e := c.History("operator", id); !errors.Is(e, ErrDenied) {
					t.Fatal("unavailable catalog served stale or uncommitted data")
				}
			case "retained-revocations":
				must(c.RegisterOriginal("operator", id, d, b, time.Now().Add(time.Hour), map[Permission]string{ReadOriginal: "route", SendOriginal: "route"}))
				must(c.ApproveOriginal("operator", id, d))
				must(c.IssuePreset("operator", id, &p))
				must(c.RevokePreset("operator", id, &p))
				must(c.RevokeOriginal("operator", id, d))
				must(c.Close())
				reopened, e := OpenCatalog(dir, auth, time.Now)
				must(e)
				defer reopened.Close()
				if e = reopened.Check(context.Background(), id, d, p, SendOriginal); !errors.Is(e, ErrDenied) {
					t.Fatalf("revoked send accepted: %v", e)
				}
				if _, e = reopened.Read(context.Background(), id, d); !errors.Is(e, ErrDenied) {
					t.Fatalf("revoked read accepted: %v", e)
				}
			}
		})
	}
}
