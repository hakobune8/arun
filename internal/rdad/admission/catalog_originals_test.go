// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

type originalStoreFixture struct {
	name       string
	objects    map[string][]byte
	writes     int
	loseReply  bool
	duringRead func(string)
}

func (s *originalStoreFixture) OriginalStoreID() string { return hash([]byte(s.name)) }

func (s *originalStoreFixture) EnsureOriginal(_ context.Context, key string, body []byte, _ time.Time) (string, error) {
	if s.objects[key] == nil {
		s.writes++
		s.objects[key] = bytes.Clone(body)
	}
	if s.loseReply {
		s.loseReply = false
		return "", io.ErrUnexpectedEOF
	}
	return "locked-version", nil
}

func (s *originalStoreFixture) ReadOriginal(_ context.Context, key, version string, _ time.Time, _ int) ([]byte, error) {
	if version != "locked-version" || s.objects[key] == nil {
		return nil, os.ErrNotExist
	}
	if s.duringRead != nil {
		s.duringRead(key)
	}
	return bytes.Clone(s.objects[key]), nil
}

func TestWP02VersionedCatalogReconcilesAndRechecksOriginals(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("durable catalog requires Linux or macOS")
	}
	ctx := context.Background()
	dir := rdadtest.PrivateTempDir(t)
	now := time.Now().UTC()
	expires := now.Add(time.Hour)
	a, b := Identity{Project: "project-a", Generation: 1}, Identity{Project: "project-b", Generation: 1}
	authority := func(actor string, id Identity, role CatalogRole) bool {
		return actor == "operator" && (id == a || id == b) && role == CatalogOperator
	}
	store := &originalStoreFixture{name: "original", objects: make(map[string][]byte), loseReply: true}
	open := func() *Catalog {
		t.Helper()
		c, err := OpenVersionedCatalog(dir, authority, func() time.Time { return now }, store)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	readState := func() savedCatalog {
		t.Helper()
		var state savedCatalog
		raw, err := os.ReadFile(filepath.Join(dir, "catalog.json"))
		must(err)
		must(json.Unmarshal(raw, &state))
		if state.Schema != 2 {
			t.Fatalf("unexpected schema %d", state.Schema)
		}
		for i := range state.Originals {
			if state.Originals[i].Object == nil || len(state.Originals[i].Body) != 0 {
				t.Fatal("catalog must keep a reference and no original body")
			}
		}
		return state
	}
	cat := open()
	body := []byte("sample original")
	doc := Original{ID: "doc", Version: "v1", SHA256: hash(body), Source: "synthetic:original"}
	routes := map[Permission]string{ReadOriginal: "route", SendOriginal: "route"}
	if err := cat.RegisterStoredOriginal(ctx, "operator", a, doc, body, expires, routes); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("lost write response: %v", err)
	}
	state := readState()
	if len(state.Originals) != 1 || state.Originals[0].Object.Version != "" || store.writes != 1 {
		t.Fatal("intent should remain pending until the retained version is verified")
	}
	if err := cat.ApproveOriginal("operator", a, doc); !errors.Is(err, ErrInvalid) {
		t.Fatalf("approved a pending original: %v", err)
	}
	must(cat.Close())
	if inline, err := OpenCatalog(dir, authority, time.Now); !errors.Is(err, ErrInvalid) {
		if inline != nil {
			_ = inline.Close()
		}
		t.Fatalf("versioned state opened with the inline reader: %v", err)
	}
	if other, err := OpenVersionedCatalog(dir, authority, time.Now, &originalStoreFixture{name: "other-bucket"}); !errors.Is(err, ErrInvalid) {
		if other != nil {
			_ = other.Close()
		}
		t.Fatalf("snapshot was opened against a different store: %v", err)
	}
	cat = open()
	different := []byte("different input")
	conflict := doc
	conflict.SHA256 = hash(different)
	if err := cat.RegisterStoredOriginal(ctx, "operator", a, conflict, different, expires, routes); !errors.Is(err, ErrInvalid) {
		t.Fatalf("replaced the saved intent: %v", err)
	}
	must(cat.RegisterStoredOriginal(ctx, "operator", a, doc, body, expires, routes))
	must(cat.RegisterStoredOriginal(ctx, "operator", a, doc, body, expires, routes))
	if store.writes != 1 || readState().Originals[0].Object.Version != "locked-version" {
		t.Fatal("retry did not settle the original write")
	}
	must(cat.ApproveOriginal("operator", a, doc))
	if _, err := cat.Read(ctx, b, doc); !errors.Is(err, ErrDenied) {
		t.Fatalf("second project read the first original: %v", err)
	}
	must(cat.RegisterStoredOriginal(ctx, "operator", b, doc, body, expires, routes))
	must(cat.ApproveOriginal("operator", b, doc))
	if store.writes != 2 {
		t.Fatal("different projects must have different retained objects")
	}
	must(cat.Close())
	cat = open()
	firstKey := originalObjectID(originalKey(a, doc))
	store.objects[firstKey][0] ^= 1
	if raw, err := cat.Read(ctx, a, doc); !errors.Is(err, ErrInvalid) || raw != nil {
		t.Fatalf("corrupt original was returned: %v", err)
	}
	store.objects[firstKey] = bytes.Clone(body)
	store.duringRead = func(key string) {
		if key == firstKey {
			must(cat.RevokeOriginal("operator", a, doc))
		}
	}
	if raw, err := cat.Read(ctx, a, doc); !errors.Is(err, ErrDenied) || raw != nil {
		t.Fatalf("revoked original was returned: %v", err)
	}
	if raw, err := cat.Read(ctx, b, doc); err != nil || !bytes.Equal(raw, body) {
		t.Fatalf("other project could not read its own original: %v", err)
	}
}
