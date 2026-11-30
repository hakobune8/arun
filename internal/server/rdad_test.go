// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"github.com/hakobune8/arun/internal/rdad/rdadtest"

	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func TestRDADGrantControlsHTTPInput(t *testing.T) {
	root := rdadtest.PrivateTempDir(t)
	src, storage := filepath.Join(root, "source"), filepath.Join(root, "state")
	for _, p := range []string{src, storage} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256([]byte("approved"))
	cfg := rdadConfig{Repository: src, Directory: storage, Plan: rdad.Plan{
		Goal: "goal", Phase: "phase", Version: "v1", Owner: "alice", Expires: time.Now().Add(time.Hour),
		Operations: []string{"build", "verify"}, Budget: 1,
		Packages: []rdad.Package{{ID: "wp", BaseSHA: strings.Repeat("a", 40), Contract: verify.Contract{Version: "c1", TargetOS: "windows", Conditions: []verify.Condition{{ID: "output", Path: "out", SHA256: hex.EncodeToString(sum[:])}}},
			Attempts: []rdad.Revision{{Units: 1, Edits: []native.Edit{{Path: "out", Content: "approved"}}}}}},
	}}
	grant := filepath.Join(root, "grant.json")
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(grant, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARUN_RDAD_CONFIG", grant)
	s := NewServer(4321)
	defer s.rdadCancel()
	if s.server.Addr != "127.0.0.1:4321" {
		t.Fatalf("opt-in bind %s", s.server.Addr)
	}
	s.auth.Required = true
	s.auth.SessionSecret = "unit-test-fixture-only"
	call := func(method, op, body, actor, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://localhost/api/rdad/"+op, strings.NewReader(body))
		if actor != "" {
			value, err := json.Marshal(authUser{Login: actor, ExpiresAt: time.Now().Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			r.AddCookie(signedCookie(sessionCookieName, string(value), 3600, s.auth.SessionSecret))
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		s.server.Handler.ServeHTTP(w, r)
		return w
	}
	for _, row := range []struct {
		method, op, body, actor, origin string
		status                          int
	}{
		{"GET", "state", "", "", "", 401},
		{"GET", "state", "", "bob", "", 403},
		{"GET", "state", "", "alice", "", 404},
		{"POST", "start", `{"key":"s"}`, "alice", "http://other.test", 403},
		{"POST", "start", `{"key":"s","contract":{}}`, "alice", "", 400},
		{"POST", "retry", `{"key":"r"}`, "alice", "", 400},
		{"POST", "unknown-operation", `{"key":"p"}`, "alice", "", 404},
		{http.MethodGet, "start", "", "alice", "", 405},
	} {
		if w := call(row.method, row.op, row.body, row.actor, row.origin); w.Code != row.status {
			t.Errorf("%s %s status %d, want %d (%s)", row.method, row.op, w.Code, row.status, w.Body.String())
		}
	}
	s.auth.Required = false
	if w := call("POST", "start", `{"key":"s"}`, "alice", ""); w.Code != 401 {
		t.Fatalf("anonymous mode code %d", w.Code)
	}
}
