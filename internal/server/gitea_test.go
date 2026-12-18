// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/evidence"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verifylink"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

type giteaFixture struct {
	archive                func(archiveConfig) (*evidence.Archive, func(), error)
	mu                     sync.Mutex
	t                      *testing.T
	host                   *httptest.Server
	s                      *Server
	cookie                 *http.Cookie
	scope, challenge, mode string
	posts                  int
	created                giteaIssue
}

func (f *giteaFixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	enc := json.NewEncoder(w)
	path := strings.TrimPrefix(r.URL.Path, "/team")
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(path, "/login/oauth/") {
		id, secret, ok := r.BasicAuth()
		if !ok || id != "fixture" || secret != "fixture-secret" {
			w.WriteHeader(403)
			return
		}
		if path == "/login/oauth/access_token" {
			sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			if r.FormValue("code") != "fixture-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge || r.FormValue("redirect_uri") != "https://arun.example.test/auth/callback" {
				w.WriteHeader(400)
				return
			}
			_ = enc.Encode(map[string]any{"access_token": "fixture-read", "expires_in": 3600})
			return
		}
		if path == "/login/oauth/introspect" && r.FormValue("token") == "fixture-read" {
			_ = enc.Encode(map[string]any{"active": f.mode != "expired", "scope": f.scope})
			return
		}
	}
	if r.Method == "GET" && auth == "Bearer fixture-read" {
		if path == "/api/v1/user" {
			if f.mode == "redirect" {
				w.Header().Set("Location", "/unexpected")
				w.WriteHeader(http.StatusFound)
				return
			}
			if f.mode == "reader" {
				_ = enc.Encode(map[string]any{"id": 45, "login": "reader"})
				return
			}
			if f.mode == "reassigned" {
				_ = enc.Encode(map[string]any{"id": 46, "login": "owner"})
				return
			}
			_ = enc.Encode(map[string]any{"id": 44, "login": "owner"})
			return
		}
		for _, id := range []int64{10, 20} {
			name := fmt.Sprintf("org/r%d", id)
			base := "/api/v1/repos/" + name
			if path == base {
				_ = enc.Encode(map[string]any{"id": id, "full_name": name, "has_issues": true, "permissions": map[string]bool{"pull": f.mode != "revoked"}})
				return
			}
			if path == base+"/issues/1" {
				issue := f.issue(id, name, "existing", "frozen")
				if f.mode == "pr" {
					raw := json.RawMessage("{}")
					issue.PR = &raw
				}
				_ = enc.Encode(issue)
				return
			}
			if path == base+"/issues" {
				q := r.URL.Query()
				if q.Get("state") != "all" || q.Get("type") != "issues" {
					w.WriteHeader(400)
					return
				}
				items := []giteaIssue{}
				if id == 10 && f.posts > 0 {
					switch q.Get("page") {
					case "1":
						items = append(items, f.issue(id, name, "other", "unrelated"))
					case "2":
						i := f.created
						switch f.mode {
						case "duplicate":
							items = append(items, i)
						case "edited":
							i.Title = "edited"
						case "wrong-author":
							i.User.ID++
						case "wrong-repo":
							i.Repository.ID++
						}
						if f.mode != "hidden" {
							items = append(items, i)
						}
					}
				}
				_ = enc.Encode(items)
				return
			}
		}
	}
	// The mock service itself limits the writer, independently of the Controller.
	if r.Method == "POST" && auth == "token fixture-write" && path != "/api/v1/repos/org/r10/issues" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if path == "/api/v1/repos/org/r10/issues" && r.Method == "POST" && auth == "token fixture-write" {
		var in struct{ Title, Body string }
		if json.NewDecoder(r.Body).Decode(&in) != nil || !strings.Contains(in.Body, "<!-- arun-issue:") {
			w.WriteHeader(400)
			return
		}
		f.posts++
		f.created = f.issue(10, "org/r10", in.Title, in.Body)
		if f.mode == "lost" {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(201)
		_ = enc.Encode(f.created)
		return
	}
	f.t.Errorf("unexpected mock request %s %s", r.Method, path)
	w.WriteHeader(403)
}

func (f *giteaFixture) issue(id int64, name, title, body string) giteaIssue {
	i := giteaIssue{ID: 100 + id, Number: 1, URL: f.host.URL + "/team/" + name + "/issues/1", Title: title, Body: &body, Updated: time.Now().UTC()}
	i.User.ID = 88
	i.Repository.ID = id
	return i
}

func newGiteaFixture(t *testing.T) *giteaFixture {
	t.Helper()
	f := &giteaFixture{t: t, scope: giteaScopes}
	f.host = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.host.Close)
	dir, err := filepath.EvalSymlinks(rdadtest.PrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	cat := projectCatalog{Directory: filepath.Join(dir, "registry"), Registrars: []string{"owner"}, Host: gitHost{1, "gitea", f.host.URL + "/team/"}, GiteaUsers: map[string]int64{"owner": 44, "reader": 45}}
	if err := os.Mkdir(cat.Directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{10, 20} {
		cat.RemoteRepositories = append(cat.RemoteRepositories, remoteRepositoryGrant{RepositoryID: id, Gitea: &giteaGrant{fmt.Sprintf("org/r%d", id), 88}, Actors: []string{"owner"}, AllowCreate: id == 10, RFCPreparation: &rfcPreparationGrant{Expires: time.Now().Add(time.Hour), Units: 1}})
	}
	path := filepath.Join(dir, "catalog.json")
	saveRecoveryJSON(t, path, &cat)
	t.Setenv("ARUN_RDAD_PROJECTS", path)
	t.Setenv("ARUN_RDAD_CONFIG", "")
	t.Setenv("ARUN_SESSION_SECRET", "fixture-session")
	t.Setenv("GITEA_OAUTH_CALLBACK_URL", "https://arun.example.test/auth/callback")
	t.Setenv("GITEA_OAUTH_CLIENT_ID", "fixture")
	t.Setenv("GITEA_OAUTH_CLIENT_SECRET", "fixture-secret")
	t.Setenv("GITEA_ISSUE_TOKEN_10", "fixture-write")
	f.restart()
	return f
}

func (f *giteaFixture) restart() {
	f.t.Helper()
	if f.s != nil {
		f.s.rdadCancel()
	}
	f.s = NewServer(0)
	f.t.Cleanup(f.s.rdadCancel)
	if f.s.projectSetupErr != nil {
		f.t.Fatal(f.s.projectSetupErr)
	}
	if err := f.s.projects.pinHost(); err != nil {
		f.t.Fatal(err)
	}
	f.s.openEvidenceArchive = f.archive
	f.s.gitea.http.Transport = f.host.Client().Transport
	f.s.rfcRunner = func(_ context.Context, req rfcRequest, receive func() error) (rfcResult, error) {
		return fixtureRFCResult(&req, 1), receive()
	}
}

func (f *giteaFixture) call(method, path string, in any, code int) *httptest.ResponseRecorder {
	f.t.Helper()
	data, err := json.Marshal(in)
	if err != nil {
		f.t.Fatal(err)
	}
	req := httptest.NewRequest(method, "https://arun.example.test"+path, bytes.NewReader(data))
	if f.cookie != nil {
		req.AddCookie(f.cookie)
	}
	w := httptest.NewRecorder()
	f.s.server.Handler.ServeHTTP(w, req)
	if w.Code != code {
		f.t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body, code)
	}
	return w
}

func (f *giteaFixture) login(ok bool) {
	f.t.Helper()
	f.cookie = nil
	start := f.call("GET", "/auth/login?returnTo="+url.QueryEscape("#projects/alpha?request=gate"), nil, 302)
	loc, err := url.Parse(start.Header().Get("Location"))
	if err != nil {
		f.t.Fatal(err)
	}
	q := loc.Query()
	if loc.Path != "/team/login/oauth/authorize" || q.Get("code_challenge_method") != "S256" || q.Get("scope") != giteaScopes || q.Get("state") == "" {
		f.t.Fatal("bad OAuth request")
	}
	f.mu.Lock()
	f.challenge = q.Get("code_challenge")
	f.mu.Unlock()
	f.cookie = start.Result().Cookies()[0]
	callback := "/auth/callback?code=fixture-code&state=" + q.Get("state")
	done := f.call("GET", callback, nil, 302)
	f.call("GET", callback, nil, 400)
	f.cookie = nil
	for _, c := range done.Result().Cookies() {
		if c.Name == sessionCookieName {
			f.cookie = c
		}
	}
	if (f.cookie != nil) != ok {
		f.t.Fatalf("unexpected login result %s", done.Header().Get("Location"))
	}
	if ok && done.Header().Get("Location") != "/#projects/alpha?request=gate" {
		f.t.Fatal("lost return path")
	}
	body := f.call("GET", "/api/auth/session", nil, 200).Body.String()
	if !strings.Contains(body, `"provider":"gitea"`) || strings.Contains(body, "fixture-read") {
		f.t.Fatal("bad public session")
	}
}

func (f *giteaFixture) setMode(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = mode
}

const remoteBase = "/api/rdad/projects/remotes"

func (f *giteaFixture) link(id int64, op string) string {
	f.t.Helper()
	w := f.call("POST", remoteBase+"/link", map[string]any{"repositoryId": id, "generation": 0, "operationId": "link-" + op, "initialIssueOperation": op}, 200)
	var result remoteResult
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.ID != f.s.remoteID(id) || !strings.HasPrefix(result.ID, "gitea-") {
		f.t.Fatal("unscoped project")
	}
	return remoteBase + "/" + result.ID
}

func TestGiteaHostAndLogin(t *testing.T) {
	f := newGiteaFixture(t)
	other := *f.s.projects
	other.Host.BaseURL += "/elsewhere"
	if other.pinHost() == nil {
		t.Fatal("host changed")
	}
	for _, scope := range []string{"", "all", giteaScopes + " write:issue", "read:user"} {
		f.mu.Lock()
		f.scope = scope
		f.mu.Unlock()
		f.login(false)
	}
	f.mu.Lock()
	f.scope = giteaScopes
	f.mu.Unlock()
	f.setMode("redirect")
	f.login(false)
	f.setMode("reassigned")
	f.login(false)
	f.setMode("reader")
	f.login(true)
	f.call("POST", remoteBase+"/link", map[string]any{"repositoryId": 10, "generation": 0, "operationId": "not-owner"}, 403)
	f.setMode("expired")
	f.call("GET", remoteBase, nil, 401)
	f.login(false)
	f.setMode("")
	f.login(true)
	f.call("GET", "/auth/logout", nil, 302)
	f.call("GET", remoteBase, nil, 401)
}

func TestGiteaOriginsAndRecovery(t *testing.T) {
	f := newGiteaFixture(t)
	f.login(true)
	a, b := f.link(10, "new"), f.link(20, "old")
	read := issueInput{Generation: 1, OperationID: "old", Issue: "1"}
	for _, value := range []string{"https://other.example.test/team/org/r20/issues/1", f.host.URL + "/team/org/r10/issues/1", f.host.URL + "/org/r20/issues/1"} {
		read.Issue = value
		f.call("POST", b+"/issues/read", read, 400)
	}
	read.Issue = f.host.URL + "/team/org/r20/issues/1"
	f.setMode("pr")
	f.call("POST", b+"/issues/read", read, 400)
	f.setMode("")
	f.call("POST", b+"/issues/read", read, 200)
	create := issueInput{Generation: 1, OperationID: "new", Title: "new issue", Body: "frozen body"}
	f.call("POST", b+"/issues/create", create, 403)
	f.setMode("revoked")
	f.call("POST", a+"/issues/create", create, 403)
	f.call("POST", b+"/issues/read", read, 403)
	f.setMode("lost")
	f.call("POST", a+"/issues/create", create, 202)
	f.restart()
	f.call("GET", remoteBase, nil, 401)
	f.login(true)
	for _, mode := range []string{"hidden", "duplicate", "wrong-author", "wrong-repo", "edited"} {
		f.setMode(mode)
		f.call("POST", a+"/issues/reconcile", issueInput{Generation: 1, OperationID: "new"}, 202)
	}
	f.setMode("")
	f.call("POST", a+"/issues/create", create, 200)
	f.call("POST", a+"/issues/create", create, 200)
	create.Body = "different"
	f.call("POST", a+"/issues/create", create, 409)
	f.mu.Lock()
	posts := f.posts
	f.mu.Unlock()
	if posts != 1 {
		t.Fatalf("created %d issues", posts)
	}
	fixture := issueFixture{t: t, s: f.s}
	fixture.driveRFCs()
	for _, id := range []int64{10, 20} {
		k := fixture.rfc(id)
		if k.State != "ready" {
			t.Fatalf("repo %d: %s", id, k.State)
		}
		in := map[string]any{"generation": 1, "version": k.Version, "action": "adopt"}
		endpoint := remoteBase + "/" + f.s.remoteID(id) + "/rfc/decide"
		f.setMode("revoked")
		f.call("POST", endpoint, in, 403)
		if strings.Contains(f.call("GET", remoteBase, nil, 200).Body.String(), "org/r") {
			t.Fatal("revoked repository shown")
		}
		f.setMode("")
		f.call("POST", endpoint, in, 200)
		if fixture.rfc(id).State != "adopted" {
			t.Fatal("decision not committed")
		}
	}
	cfg, config := recoveryConfig(t)
	cfg.StartKey = ""
	saveRecoveryJSON(t, config, &cfg)
	checkGiteaGates(t, f, a, config, false)
}

func checkGiteaGates(t *testing.T, f *giteaFixture, remote, config string, start bool) {
	t.Helper()
	rec, err := f.s.readRemoteRecord(10)
	if err != nil {
		t.Fatal(err)
	}
	gen := rec.Generations[len(rec.Generations)-1].Generation
	cfg, digest, err := readRDADConfigSnapshot(config)
	if err != nil {
		t.Fatal(err)
	}
	drafts := filepath.Join(filepath.Dir(config), "drafts")
	if err := os.Mkdir(drafts, 0o700); err != nil {
		t.Fatal(err)
	}
	cat, err := f.s.currentRemoteCatalog()
	if err != nil {
		t.Fatal(err)
	}
	cat.Projects = []projectSpec{{projectName: projectName{ID: "phase", Name: "phase"}, Config: config, PlanningOnly: true}}
	grant := &cat.RemoteRepositories[0]
	grant.Planning = &initialPlanningGrant{Generation: gen, Owner: github.ProjectNotificationRecipient{UserID: 44, Login: "owner"}, Phase: "phase", Drafts: drafts, Expires: time.Now().Add(time.Hour)}
	saveRecoveryJSON(t, cat.path, cat)
	writer := f.s.control
	f.restart()
	if writer != nil {
		if err := f.s.BindControl(context.Background(), writer); err != nil {
			t.Fatal(err)
		}
	}
	f.login(true)
	load := func() *remoteProject {
		p, err := f.s.activeRemoteProject(10, gen)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	subject, ok := load().planningSubject(grant)
	if !ok {
		t.Fatal("missing approved subject")
	}
	parent := ""
	for _, kind := range []initialGateKind{initialContract, initialPlan} {
		d := initialDraft{Schema: 1, Kind: kind, Subject: subject, Title: "proposal", Summary: "summary", Outcome: "outcome", Impact: "impact", SelfReview: "checked", Contract: parent, Evidence: map[string]string{}}
		for _, key := range initialEvidence[kind] {
			d.Evidence[key] = "evidence"
		}
		if kind == initialPlan {
			d.PhaseGrant = digest
			d.Work = []initialPlanWork{{ID: recoveryWP}}
		}
		saveRecoveryJSON(t, filepath.Join(drafts, string(kind)+".json"), &d)
		if err := f.s.driveInitialPlanning(context.Background(), 10); err != nil {
			t.Fatal(err)
		}
		state := load().Planning
		if state == nil {
			t.Fatal("missing planning state")
		}
		gate := state.Contract
		if kind == initialPlan {
			gate = state.Plan
		}
		if gate == nil {
			t.Fatalf("missing %s", kind)
		}
		parent = gate.Version
		input := initialPlanningAction{Generation: gen, RequestID: gate.Request, Version: gate.Version, Action: "approve"}
		f.setMode("revoked")
		f.call("POST", remote+"/planning/"+string(kind), input, 403)
		f.setMode("")
		f.call("POST", remote+"/planning/"+string(kind), input, 200)
	}
	if !load().Planning.Plan.approved() {
		t.Fatal("plan not approved")
	}
	if start {
		gate := load().Planning.Plan
		grant.Planning.Start = &initialStartPolicy{PlanVersion: gate.Version, Environment: cfg.ExecutionEnvironment, MaxBudget: cfg.Plan.Budget, Operations: cfg.Plan.Operations, Expires: time.Now().Add(time.Hour)}
		saveRecoveryJSON(t, cat.path, cat)
		f.call("POST", remote+"/planning/start", initialPlanningAction{Generation: gen, RequestID: gate.Request, Version: gate.Version}, 200)
		if err := f.s.driveInitialPlanning(context.Background(), 10); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGiteaHostBoundary(t *testing.T) {
	f := newGiteaFixture(t)
	f.login(true)
	g := f.s.gitea
	for _, target := range []string{"https://other.example.test/team/api/v1/user", "/other/api/v1/user", "/api/v1/../private"} {
		if !errors.Is(g.request(context.Background(), giteaRequest{route: target}, nil), rdad.ErrForbidden) {
			t.Fatal("untrusted request accepted")
		}
	}
	var reply giteaIssue
	err := g.request(context.Background(), giteaRequest{route: "/api/v1/repos/org/r20/issues", body: strings.NewReader("{}"), authorization: "token " + giteaWriteToken(10), status: http.StatusCreated}, &reply)
	if !errors.Is(err, rdad.ErrForbidden) {
		t.Fatal("fixture accepted the writer outside its repository")
	}
	for _, base := range []string{"http://example.test", "https://user@example.test", "https://example.test/team/../other", "https://example.test/team?q=1", "https://example.test/%2f"} {
		cat := *f.s.projects
		cat.Host.BaseURL = base
		if cat.validateHost() == nil {
			t.Fatal("invalid host accepted")
		}
	}
	valid := "#repositories/" + f.s.remoteID(10) + "/1?request=gate"
	if f.s.projectReturnFragment(valid) != valid || f.s.projectReturnFragment("#repositories/github-10/1?request=gate") != "" {
		t.Fatal("return route lost host binding")
	}
	other := *f.s.projects
	other.Host.BaseURL += "/another"
	diff := &Server{projects: &other}
	if _, err := diff.remoteRepoID(f.s.remoteID(10)); err == nil {
		t.Fatal("cross-host repository ID accepted")
	}
	a := f.link(10, "new")
	create := issueInput{Generation: 1, OperationID: "new", Title: "fixture", Body: "initial"}
	f.call("POST", a+"/issues/create", create, 200)
	f.call("POST", a+"/issues/create", create, 200)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.posts != 1 {
		t.Fatal("duplicate create")
	}
}

func TestGiteaArtifactDecision(t *testing.T)      { giteaArtifactDecision(t, newGiteaFixture, 1) }
func TestWP07SharedArtifactDecision(t *testing.T) { giteaArtifactDecision(t, newSharedGitea, 1) }
func TestWP07SharedRelinkDecision(t *testing.T)   { giteaArtifactDecision(t, newSharedGitea, 2) }
func giteaArtifactDecision(t *testing.T, setup func(*testing.T) *giteaFixture, gen int64) {
	if !native.Supported() {
		t.Skip("Native unavailable on this host")
	}
	f := setup(t)
	f.login(true)
	remote := f.link(10, "new")
	if gen == 2 {
		f.call("POST", remoteBase+"/unlink", map[string]any{"projectId": f.s.remoteID(10), "generation": 1, "operationId": "unlink"}, 200)
		f.call("POST", remoteBase+"/link", map[string]any{"repositoryId": 10, "generation": 1, "operationId": "relink", "initialIssueOperation": "new"}, 200)
	}
	f.call("POST", remote+"/issues/read", issueInput{Generation: gen, OperationID: "new", Issue: "1"}, 200)
	fixture := issueFixture{s: f.s, t: t}
	fixture.driveRFCs()
	f.call("POST", remote+"/rfc/decide", map[string]any{"generation": gen, "version": fixture.rfc(10).Version, "action": "adopt"}, 200)
	cfg, file := recoveryConfig(t)
	cfg.StartKey = ""
	cfg.ExecutionEnvironment = "fixture"
	cfg.Archive = &archiveConfig{Endpoint: "fixture.invalid", Region: "local", Bucket: "original", RestoreBucket: "restored", RepositoryID: 10, Generation: gen, RetentionDays: 1, Operator: "owner"}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer := t.TempDir()
	if err := os.WriteFile(filepath.Join(signer, "key"), priv, 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg.IndependentVerifier = &verifylink.Config{Executable: exe, Args: []string{"-test.run=^TestArchiveFixtureSigner$", "--", "archive-test-signer", signer}, PublicKey: hex.EncodeToString(pub), TargetOS: "linux"}
	pkg := &cfg.Plan.Packages[0]
	pkg.Contract.TargetOS = "linux"
	pkg.Capabilities = []string{"build-os:" + runtime.GOOS, "verifier:" + cfg.IndependentVerifier.PublicKey}
	saveRecoveryJSON(t, file, &cfg)
	cfg, err = readRDADConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	objects := &fixtureObjects{versions: map[objectName]objectVersion{}}
	ledger := &fixtureLedger{rows: map[string]evidence.Record{}}
	f.archive = func(a archiveConfig) (*evidence.Archive, func(), error) {
		return &evidence.Archive{Ledger: ledger, Objects: objects, Bucket: a.Bucket, RestoreBucket: a.RestoreBucket, Retention: 24 * time.Hour}, func() {}, nil
	}
	checkGiteaGates(t, f, remote, file, true)
	spec := f.s.projects.phaseSpec("phase")
	binding, err := f.s.projects.registered(spec)
	if err != nil {
		t.Fatal(err)
	}
	phase := f.s.phaseServer(binding)
	controller, err := phase.rdadController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for step := 0; step < 24; step++ {
		st, err := controller.Pump(ctx)
		if err != nil {
			t.Fatal(err)
		}
		work := st.Work[recoveryWP]
		if work.State != "awaiting_acceptance" {
			continue
		}
		gate := st.Requests[work.RequestID]
		prefix := "/api/rdad/projects/" + spec.ID + "/"
		preview := prefix + "artifact?request=" + gate.ID + "&manifest=" + gate.Target.ManifestSHA256 + "&digest=" + gate.Target.Artifacts[0].SHA256
		answer := rdad.Answer{RequestID: gate.ID, Action: "approve", Target: gate.Target, Reason: "signed fixture"}
		f.setMode("revoked")
		f.call("GET", preview, nil, 404)
		f.call("POST", prefix+"decide", answer, 404)
		f.setMode("")
		var decoded struct{ Text, Digest string }
		if json.Unmarshal(f.call("GET", preview, nil, 200).Body.Bytes(), &decoded) != nil || decoded.Text != recoveryContent || decoded.Digest != gate.Target.Artifacts[0].SHA256 {
			t.Fatal("artifact not shown")
		}
		f.call("POST", prefix+"decide", answer, 200)
		end, err := controller.Snapshot()
		if err != nil || end.Work[recoveryWP].State != "accepted" {
			t.Fatal("decision not saved", err)
		}
		return
	}
	t.Fatal("artifact gate not reached")
}

func TestGiteaOAuthFailure(t *testing.T) {
	f := newGiteaFixture(t)
	for _, tc := range []struct{ reason, status string }{{"access_denied", "canceled"}, {"server_error", "failed"}} {
		start := f.call("GET", "/auth/login", nil, 302)
		loc, err := url.Parse(start.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		f.cookie = start.Result().Cookies()[0]
		callback := "/auth/callback?state=" + loc.Query().Get("state") + "&error=" + tc.reason
		out := f.call("GET", callback, nil, 302)
		if out.Header().Get("Location") != "/?signIn="+tc.status {
			t.Fatal("unexpected return after OAuth error")
		}
		f.call("GET", callback, nil, 400)
	}
}

func TestGitHostLegacyRegistry(t *testing.T) {
	f := newIssueFixture(t)
	cat := f.s.projects
	if cat.Host.Provider != "github" || f.s.remoteID(10) != "github-10" {
		t.Fatal("legacy ID changed")
	}
	other := *cat
	other.Host = gitHost{Version: 1, Provider: "gitea", BaseURL: "https://git.example.test"}
	if other.pinHost() == nil {
		t.Fatal("existing registry was accepted as new")
	}
	if err := cat.pinHost(); err != nil {
		t.Fatal(err)
	}
	f.restart()
	if err := f.s.projects.pinHost(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.activeRemoteProject(10, 1); err != nil {
		t.Fatal(err)
	}
	if other.pinHost() == nil {
		t.Fatal("host switch accepted")
	}
}
