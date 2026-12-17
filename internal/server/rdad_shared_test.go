// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
)

// Single-connection SQL fixture for the HTTP -> registry -> send boundary.
// PostgreSQL locking and isolation are tested separately in V-06.
type controlConn struct {
	raw, pending []byte
	epoch        int64
}
type controlRow struct{ values []driver.Value }

func (r *controlRow) Columns() []string { return make([]string, len(r.values)) }
func (r *controlRow) Close() error      { return nil }
func (r *controlRow) Next(dest []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(dest, r.values)
	r.values = nil
	return nil
}
func (c *controlConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *controlConn) Driver() driver.Driver                        { return nil }
func (c *controlConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (c *controlConn) Close() error              { return nil }
func (c *controlConn) Begin() (driver.Tx, error) { c.pending = nil; return c, nil }
func (c *controlConn) Rollback() error           { c.pending = nil; return nil }
func (c *controlConn) Commit() error             { c.raw = c.pending; return nil }
func (c *controlConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "RETURNING epoch") {
		c.epoch++
		return &controlRow{[]driver.Value{c.epoch}}, nil
	}
	if !strings.Contains(q, "FOR UPDATE") || args[1].Value != c.epoch {
		return nil, rdad.ErrFenced
	}
	return &controlRow{[]driver.Value{c.raw, time.Now()}}, nil
}
func (c *controlConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if !strings.Contains(q, "deadline>clock_timestamp()") || args[1].Value != c.epoch {
		return driver.RowsAffected(0), nil
	}
	raw, ok := args[2].Value.([]byte)
	if !ok {
		return nil, rdad.ErrInvalid
	}
	c.pending = append([]byte(nil), raw...)
	return driver.RowsAffected(1), nil
}

func TestRDADSharedIssueHandoff(t *testing.T) {
	ctx := context.Background()
	f := newIssueFixture(t)
	cfg, _ := recoveryConfig(t)
	c, err := f.s.rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c.ProjectID = "github-10"
	record, err := f.s.readRemoteRecord(10)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	conn := &controlConn{}
	db := sql.OpenDB(conn)
	defer db.Close()
	db.SetMaxOpenConns(1)
	w, err := rdad.AcquireWriter(ctx, db, "first")
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	reg := rdad.Registration{ID: c.ProjectID, Plan: c.PlanDigest(), Generation: 1, Repository: 10, Installation: 20, Registry: registry}
	in := rdad.Migration{ID: "move", Source: "2.0.0", Slots: 1, Projects: []rdad.ImportProject{{Registration: reg}}}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := w.Stage(ctx, raw, ed25519.Sign(key, raw), &rdad.ImportPolicy{Key: pub, Controllers: map[string]*rdad.Controller{c.ProjectID: c}})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Activate(ctx, digest); err != nil {
		t.Fatal(err)
	}
	if err := f.s.BindControl(ctx, w); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour)
	user, err := json.Marshal(authUser{Login: "owner", ExpiresAt: until})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.IssueSession(ctx, string(user), until); err != nil {
		t.Fatal(err)
	}
	call := func(want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "http://localhost/api/rdad/projects/remotes/github-10/issues/create", strings.NewReader(`{"generation":1,"operationId":"shared-create","title":"test","body":"fixture"}`))
		r.AddCookie(signedCookie(sessionCookieName, string(user), 3600, f.s.auth.SessionSecret))
		response := httptest.NewRecorder()
		f.s.server.Handler.ServeHTTP(response, r)
		if response.Code != want {
			t.Fatalf("HTTP %d, want %d", response.Code, want)
		}
	}
	f.gh.hideResult = true
	call(202)
	next, err := rdad.AcquireWriter(ctx, db, "second")
	if err != nil {
		t.Fatal(err)
	}
	call(401)
	f.restart()
	if err := f.s.BindControl(ctx, next); err != nil {
		t.Fatal(err)
	}
	f.gh.hideResult = false
	call(200)
	call(200)
	if f.gh.posts != 1 || f.gh.searches != 1 {
		t.Fatalf("posts=%d searches=%d", f.gh.posts, f.gh.searches)
	}
	for _, change := range []struct{ path, payload string }{
		{"/unlink", `{"projectId":"github-10","generation":1,"operationId":"unlink"}`},
		{"/link", `{"repositoryId":10,"generation":1,"operationId":"relink"}`},
	} {
		r := httptest.NewRequest("POST", "http://localhost/api/rdad/projects/remotes"+change.path, strings.NewReader(change.payload))
		r.AddCookie(signedCookie(sessionCookieName, string(user), 3600, f.s.auth.SessionSecret))
		res := httptest.NewRecorder()
		f.s.server.Handler.ServeHTTP(res, r)
		if res.Code != 200 {
			t.Fatalf("registration %s: %d", change.path, res.Code)
		}
	}
	call(409)
	if f.gh.posts != 1 {
		t.Fatal("old registration sent")
	}
	if err := next.CheckSession(ctx, string(user), true); err != nil {
		t.Fatal(err)
	}
	call(401)
}

type controlTransport func(*http.Request) (*http.Response, error)

func (f controlTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRDADSharedStandby(t *testing.T) {
	target := &url.URL{Scheme: "https", Host: "owner.invalid"}
	calls := 0
	proxy := standby("arun.invalid", target, controlTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Host != "arun.invalid" || r.URL.Host != target.Host || r.URL.Path != "/api/rdad/test" || string(body) != "operation-01" || r.Header.Get("X-Forwarded-For") != "" {
			t.Fatal("request changed")
		}
		return nil, errors.New("lost after commit")
	}))
	req := httptest.NewRequest("POST", "https://arun.invalid/api/rdad/test", strings.NewReader("operation-01"))
	req.Header.Set("X-Forwarded-For", "untrusted")
	out := httptest.NewRecorder()
	proxy.ServeHTTP(out, req)
	if out.Code != 503 || calls != 1 {
		t.Fatal("ambiguous forward acknowledged or replayed")
	}
	out = httptest.NewRecorder()
	new(Server).ControlPeer("peer.invalid").ServeHTTP(out, req)
	if out.Code != 403 {
		t.Fatal("peer not checked")
	}
}
