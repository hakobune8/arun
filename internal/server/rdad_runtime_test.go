// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

type electionConn struct {
	controlConn
	busy, offline bool
}

func (c *electionConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *electionConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if c.offline {
		return nil, errors.New("synthetic database outage")
	}
	if strings.HasPrefix(q, "SELECT body FROM") {
		return &controlRow{[]driver.Value{c.raw}}, nil
	}
	if c.busy && strings.Contains(q, "RETURNING epoch") {
		c.busy = false
		return nil, sql.ErrNoRows
	}
	return c.controlConn.QueryContext(ctx, q, args)
}

func TestWP07Promotion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	f := newIssueFixture(t)
	conn := &electionConn{}
	db := sql.OpenDB(conn)
	defer db.Close()
	db.SetMaxOpenConns(1)
	old, err := rdad.AcquireWriter(ctx, db, "first")
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	policy := &rdad.ImportPolicy{Key: pub, Controllers: map[string]*rdad.Controller{}}
	move := rdad.Migration{ID: "move", Source: "2.0.0", Slots: 1}
	for _, repo := range []int64{10, 20} {
		cfg, _ := recoveryConfig(t)
		c, e := f.s.rdadController(cfg)
		if e != nil {
			t.Fatal(e)
		}
		c.ProjectID = fmt.Sprintf("github-%d", repo)
		policy.Controllers[c.ProjectID] = c
		record, e := f.s.readRemoteRecord(repo)
		if e != nil {
			t.Fatal(e)
		}
		registry, e := json.Marshal(record)
		if e != nil {
			t.Fatal(e)
		}
		reg := rdad.Registration{ID: c.ProjectID, Plan: c.PlanDigest(), Generation: 1, Repository: repo, Installation: repo + 10, Registry: registry, SendLimit: 5}
		move.Projects = append(move.Projects, rdad.ImportProject{Registration: reg})
	}
	raw, err := json.Marshal(move)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := old.Stage(ctx, raw, ed25519.Sign(key, raw), policy)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(old.RequireActive(ctx, digest, "github.com"), rdad.ErrConflict) {
		t.Fatal("staged ledger admitted")
	}
	if err = old.Activate(ctx, digest); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(old.RequireActive(ctx, strings.Repeat("0", 64), "github.com"), rdad.ErrConflict) {
		t.Fatal("wrong migration admitted")
	}
	journal, err := old.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	journal["github-10"] = strings.Repeat("a", 64)
	if !errors.Is(old.RestoreCheck(ctx, journal), rdad.ErrPending) {
		t.Fatal("gap missed")
	}
	issuer := httptest.NewTLSServer(nil)
	defer issuer.Close()
	rt := &controlRuntime{db: db, holder: "second", digest: digest, standby: &http.Server{Addr: "127.0.0.1:0", TLSConfig: issuer.TLS.Clone(), ReadHeaderTimeout: time.Second}}
	rt.digest = strings.Repeat("0", 64)
	if err = f.s.elect(ctx, rt, time.Millisecond); err == nil || conn.epoch != 1 {
		t.Fatal("wrong target attempted takeover")
	}
	rt.digest = digest
	conn.offline = true
	if err = f.s.elect(ctx, rt, time.Millisecond); err == nil || f.s.control != nil {
		t.Fatal("offline fallback")
	}
	conn.offline = false
	conn.busy = true
	if err = f.s.elect(ctx, rt, 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err = old.Renew(ctx); !errors.Is(err, rdad.ErrFenced) {
		t.Fatal("old writer still active")
	}
	if _, err = f.s.sharedRegistration(10); !errors.Is(err, rdad.ErrForbidden) {
		t.Fatal("unreconciled scope reopened")
	}
	if _, err = f.s.sharedRegistration(20); err != nil {
		t.Fatal(err)
	}
}

func TestWP07ControlConfig(t *testing.T) {
	root := filepath.ToSlash(filepath.Join(t.TempDir(), "db.pem"))
	dsn := "postgresql://operator@db.invalid/ledger?sslmode=verify-full&connect_timeout=5&sslrootcert=" + root
	if _, err := controlConnector([]byte(dsn)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", strings.Replace(dsn, "verify-full", "require", 1), dsn + "&host=other", dsn + "&sslmode=disable"} {
		if _, err := controlConnector([]byte(bad)); err == nil {
			t.Fatal("accepted invalid DB configuration")
		}
	}
	t.Setenv("ARUN_RDAD_PROJECTS", "")
	t.Setenv("ARUN_RDAD_CONFIG", "")
	t.Setenv("ARUN_RDAD_LISTEN_HOST", "")
	t.Setenv("ARUN_TLS_CERT_FILE", "")
	t.Setenv("ARUN_TLS_KEY_FILE", "")
	t.Setenv("ARUN_CONTROL_ID", "test")
	if NewServer(0).Start() == nil {
		t.Fatal("implicit local fallback")
	}
	if !errors.Is(NewServer(0).StartShared(), rdad.ErrInvalid) {
		t.Fatal("missing configuration accepted")
	}
}

func TestWP07Peer(t *testing.T) {
	f := newIssueFixture(t)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := rdadtest.PrivateTempDir(t)
	file := func(name string, data []byte) {
		path := filepath.Join(dir, name)
		if e := os.WriteFile(path, data, 0o600); e != nil {
			t.Fatal(e)
		}
		t.Setenv("ARUN_CONTROL_"+name+"_FILE", path)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	file("CA", cert)
	file("CERT", cert)
	file("KEY", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}))
	file("DSN", []byte("postgresql://operator@db.invalid/ledger?sslmode=verify-full&connect_timeout=5&sslrootcert="+filepath.ToSlash(filepath.Join(dir, "CA"))))
	t.Setenv("ARUN_CONTROL_ID", "second")
	t.Setenv("ARUN_CONTROL_DIGEST", strings.Repeat("a", 64))
	t.Setenv("ARUN_PUBLIC_URL", "https://app.invalid")
	t.Setenv("ARUN_CONTROL_PEER", "https://127.0.0.1:9443")
	f.s.server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS13}
	rt, err := f.s.sharedRuntime()
	if err != nil {
		t.Fatal(err)
	}
	defer rt.db.Close()
	db := sql.OpenDB(&electionConn{})
	defer db.Close()
	f.s.control, err = rdad.AcquireWriter(context.Background(), db, "active")
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewUnstartedServer(rt.peer.Handler)
	upstream.TLS = rt.peer.TLSConfig.Clone()
	upstream.StartTLS()
	defer upstream.Close()
	roots := rt.peer.TLSConfig.ClientCAs
	proxy, err := StandbyHandler("app.invalid", upstream.URL, roots, &rt.peer.TLSConfig.Certificates[0])
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	proxy.ServeHTTP(res, httptest.NewRequest("GET", "https://app.invalid/api/health", http.NoBody))
	if res.Code != 200 {
		t.Fatal(res.Code)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}, Timeout: time.Second}
	if resp, e := client.Get(upstream.URL); e == nil {
		_ = resp.Body.Close()
		t.Fatal("missing client certificate admitted")
	}
}

func newSharedGitea(t *testing.T) *giteaFixture {
	t.Helper()
	f := newGiteaFixture(t)
	ctx := context.Background()
	db := sql.OpenDB(&electionConn{})
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	writer, err := rdad.AcquireWriter(ctx, db, "first")
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(fmt.Sprintf(`{"Kind":"arun-gitea-new-v1","ID":"fresh","Origin":%q,"Slots":1}`, f.s.remoteHost()))
	signature := ed25519.Sign(key, raw)
	if _, e := writer.StageGitea(ctx, raw, nil, pub); !errors.Is(e, rdad.ErrForbidden) {
		t.Fatal("unsigned installation")
	}
	digest, err := writer.StageGitea(ctx, raw, signature, pub)
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.Activate(ctx, digest); err != nil {
		t.Fatal(err)
	}
	if err = writer.RequireActive(ctx, digest, "github.com"); !errors.Is(err, rdad.ErrConflict) {
		t.Fatal("host change accepted")
	}
	rt := &controlRuntime{db: db, holder: "second", digest: digest}
	if err = f.s.elect(ctx, rt, time.Second); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestWP07GiteaNew(t *testing.T) {
	f := newSharedGitea(t)
	ctx := context.Background()
	digest := strings.Repeat("1", 64)
	f.login(true)
	a, b := f.link(10, "new"), f.link(20, "old")
	f.call("POST", b+"/issues/read", issueInput{Generation: 1, OperationID: "old", Issue: "1"}, 200)
	create := issueInput{Generation: 1, OperationID: "new", Title: "new issue", Body: "frozen body"}
	f.call("POST", b+"/issues/create", create, 403)
	f.call("POST", a+"/issues/create", create, 200)
	f.call("POST", a+"/issues/create", create, 200)
	f.mu.Lock()
	posts := f.posts
	f.mu.Unlock()
	if posts != 1 {
		t.Fatalf("issue posts = %d", posts)
	}
	journal, err := f.s.control.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(f.s.control.RestoreCheck(ctx, nil), rdad.ErrPending) {
		t.Fatal("missing journal accepted")
	}
	if _, err = f.s.control.Checkpoint(ctx); !errors.Is(err, rdad.ErrPending) {
		t.Fatal("gap exported")
	}
	if err = f.s.control.RestoreCheck(ctx, journal); err != nil {
		t.Fatal(err)
	}
	journal["missing"] = digest
	if err = f.s.control.RestoreCheck(ctx, journal); !errors.Is(err, rdad.ErrPending) {
		t.Fatal("missing registration ignored")
	}
	if _, _, err = f.s.control.Registry(ctx, 30); !errors.Is(err, rdad.ErrPending) {
		t.Fatal("registration allowed across restore gap")
	}
}

func TestWP07SharedLaunch(t *testing.T) {
	f := newSharedGitea(t)
	f.login(true)
	remote := f.link(10, "first")
	f.call("POST", remote+"/issues/read", issueInput{Generation: 1, OperationID: "first", Issue: "1"}, 200)
	fixture := issueFixture{s: f.s, t: t}
	fixture.driveRFCs()
	f.call("POST", remote+"/rfc/decide", map[string]any{"generation": 1, "version": fixture.rfc(10).Version, "action": "adopt"}, 200)
	cfg, file := recoveryConfig(t)
	cfg.StartKey = ""
	cfg.ExecutionEnvironment = "fixture"
	cfg.Plan.Packages[0].Contract.TargetOS = "linux"
	saveRecoveryJSON(t, file, &cfg)
	checkGiteaGates(t, f, remote, file, true)
	reg, err := f.s.projects.registered(f.s.projects.phaseSpec("phase"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := f.s.phaseServer(reg).rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	state, err := c.Snapshot()
	if err != nil || len(state.Operations) != 1 {
		t.Fatalf("shared start: %v", err)
	}
	if _, err = os.Stat(filepath.Join(cfg.Directory, "controller", "phase.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("local fallback")
	}
}
