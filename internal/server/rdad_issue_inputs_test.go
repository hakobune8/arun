// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

// fixtureGitHub simulates the remote side surviving a control-plane restart.
// Both repositories have Issue #1; only the first accepts creation requests.
type fixtureGitHub struct {
	mu                           sync.Mutex
	posts, reads, searches       int
	created                      github.ProjectIssue
	marker, sourceBody           string
	deniedActor                  string
	hideResult, deny, denyOnPost bool
	entered, release             chan struct{}
	repositories                 map[int64]v02GitHubRoute
}

func (f *fixtureGitHub) Repository(_ context.Context, inst, id int64, write bool) (github.ProjectRepository, error) {
	if f.repositories != nil {
		route, ok := f.repositories[id]
		if !ok || f.deny || route.Installation != inst {
			return github.ProjectRepository{}, github.ErrProjectGitHubDenied
		}
		return github.ProjectRepository{ID: id, FullName: route.FullName, CanCreate: write && route.Creates > 0}, nil
	}
	if f.deny || inst != id+10 || (id != 10 && id != 20) {
		return github.ProjectRepository{}, github.ErrProjectGitHubDenied
	}
	return github.ProjectRepository{ID: id, FullName: fmt.Sprintf("example/repo%d", id), CanCreate: write && id == 10}, nil
}

func (f *fixtureGitHub) RepositoryForActors(ctx context.Context, inst, id int64, write bool, actors ...github.ProjectActor) (github.ProjectRepository, error) {
	f.mu.Lock()
	denied := false
	for _, actor := range actors {
		denied = denied || f.deniedActor != "" && f.deniedActor == actor.Login
	}
	f.mu.Unlock()
	if denied {
		return github.ProjectRepository{}, github.ErrProjectGitHubDenied
	}
	return f.Repository(ctx, inst, id, write)
}

func (f *fixtureGitHub) issue(repo, number int64, title, body string) github.ProjectIssue {
	issue := fixtureIssue(repo, number, title, body)
	if route, ok := f.repositories[repo]; ok {
		issue.URL = fmt.Sprintf("https://github.com/%s/issues/%d", route.FullName, number)
	}
	return issue
}

func fixtureIssue(repo, number int64, title, body string) github.ProjectIssue {
	return github.ProjectIssue{ID: 100*repo + number, RepositoryID: repo, Number: number, Title: title, Body: body,
		URL:       fmt.Sprintf("https://github.com/example/repo%d/issues/%d", repo, number),
		UpdatedAt: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), SnapshotSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
}

func (f *fixtureGitHub) ReadIssue(_ context.Context, _, repo, number int64) (github.ProjectIssue, error) {
	if number != 1 {
		return github.ProjectIssue{}, github.ErrProjectGitHubTarget
	}
	if f.entered != nil {
		close(f.entered)
		<-f.release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.issue(repo, number, "既存の課題", f.sourceBody), nil
}

func (f *fixtureGitHub) CreateProjectIssue(_ context.Context, _, repo int64, title, body, marker string) (github.ProjectIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts++
	if f.denyOnPost {
		return github.ProjectIssue{}, github.ErrProjectGitHubDenied
	}
	f.marker = marker
	f.created = f.issue(repo, 1, title, body)
	// GitHub committed the Issue, then the caller lost the response.
	return github.ProjectIssue{}, github.ErrProjectIssueUncertain
}

func (f *fixtureGitHub) FindProjectIssue(_ context.Context, _, repo int64, marker string) (github.ProjectIssue, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searches++
	if f.hideResult || f.marker != marker || f.created.RepositoryID != repo {
		return github.ProjectIssue{}, false, nil
	}
	return f.created, true, nil
}

type issueFixture struct {
	t  *testing.T
	gh *fixtureGitHub
	s  *Server
}

func newIssueFixture(t *testing.T) *issueFixture {
	t.Helper()
	return newIssueFixtureWithCatalog(t, &projectCatalog{Registrars: []string{"owner"}, RemoteRepositories: []remoteRepositoryGrant{
		{RepositoryID: 10, InstallationID: 20, Actors: []string{"owner"}, AllowCreate: true},
		{RepositoryID: 20, InstallationID: 30, Actors: []string{"owner"}, AllowCreate: true},
	}}, &fixtureGitHub{sourceBody: "取得時点の内容"})
}

func newIssueFixtureWithCatalog(t *testing.T, cat *projectCatalog, gh *fixtureGitHub) *issueFixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(rdadtest.PrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(dir, "registry")
	if err := os.Mkdir(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	cat.Directory = registry
	path := filepath.Join(dir, "catalog.json")
	saveRecoveryJSON(t, path, cat)
	t.Setenv("ARUN_RDAD_PROJECTS", path)
	t.Setenv("ARUN_RDAD_CONFIG", "")
	f := &issueFixture{t: t, gh: gh}
	f.restart()
	for _, grant := range cat.RemoteRepositories {
		f.call("POST", "/link", grant.Actors[0], map[string]any{"repositoryId": grant.RepositoryID, "generation": 0, "operationId": fmt.Sprintf("link-%d", grant.RepositoryID)}, 200)
	}
	return f
}

func (f *issueFixture) restart() {
	f.t.Helper()
	if f.s != nil {
		f.s.rdadCancel()
	}
	f.s = NewServer(4321)
	f.t.Cleanup(f.s.rdadCancel)
	if f.s.projectSetupErr != nil {
		f.t.Fatal(f.s.projectSetupErr)
	}
	f.s.auth.Required = true
	f.s.auth.SessionSecret = "local-issue-fixture"
	f.s.projectGitHub = f.gh
}

func (f *issueFixture) call(method, path, actor string, data any, code int) string {
	f.t.Helper()
	return f.callAs(method, path, actor, 0, data, code)
}

func (f *issueFixture) callAs(method, path, actor string, githubID int64, data any, code int) string {
	f.t.Helper()
	input, err := json.Marshal(data)
	if err != nil {
		f.t.Fatal(err)
	}
	res := projectRequestAs(f.s, method, "/remotes"+path, string(input), actor, githubID)
	if res.Code != code {
		f.t.Fatalf("%s %s as %s: got %d %s, want %d", method, path, actor, res.Code, res.Body, code)
	}
	return res.Body.String()
}

func TestFinalIssueCreationRecoversWithoutSecondPost(t *testing.T) {
	f := newIssueFixture(t)
	const a = "/github-10/issues/"
	input := issueInput{Generation: 1, OperationID: "create-one", Title: "準備", Body: "着手条件を確認"}
	f.gh.hideResult = true
	f.call("POST", a+"create", "owner", input, 202)
	current := f.call("GET", "", "owner", nil, 200)
	if f.gh.posts != 1 || f.gh.marker == "" || !strings.Contains(current, "準備") || strings.Contains(current, f.gh.marker) || strings.Contains(current, input.Body) {
		t.Fatalf("unexpected public intent: %s", current)
	}
	f.call("POST", "/unlink", "owner", map[string]any{"projectId": "github-10", "generation": 1, "operationId": "unlink"}, 409)
	f.restart()
	f.call("POST", a+"create", "owner", input, 202)
	changed := input
	changed.Body = "別の本文"
	f.call("POST", a+"create", "owner", changed, 409)
	changed.OperationID = "second"
	f.call("POST", a+"create", "owner", changed, 409)
	f.gh.hideResult = false
	result := f.call("POST", a+"reconcile", "owner", issueInput{Generation: 1, OperationID: input.OperationID}, 200)
	if replay := f.call("POST", a+"create", "owner", input, 200); replay != result {
		t.Fatal("replay changed the original snapshot")
	}
	if f.gh.posts != 1 || f.gh.searches != 2 || !strings.Contains(result, input.Body) {
		t.Fatalf("POST=%d lookups=%d result=%s", f.gh.posts, f.gh.searches, result)
	}
	f.call("POST", "/unlink", "owner", map[string]any{"projectId": "github-10", "generation": 1, "operationId": "unlink"}, 200)
	f.call("POST", "/link", "owner", map[string]any{"repositoryId": 10, "generation": 1, "operationId": "relink"}, 200)
	f.call("POST", a+"create", "owner", input, 409)
	history := f.call("GET", "", "owner", nil, 200)
	if !strings.Contains(history, input.Body) || f.gh.posts != 1 {
		t.Fatal("historical source or generation fence lost")
	}
}

func TestFinalIssueReadFreezesSourceAndChecksCurrentRights(t *testing.T) {
	f := newIssueFixture(t)
	const a, b = "/github-10/issues/", "/github-20/issues/"
	input := issueInput{Generation: 1, OperationID: "read-one", Issue: "https://github.com/example/repo20/issues/1"}
	f.call("POST", a+"read", "owner", input, 400)
	f.call("POST", b+"read", "other", input, 403)
	for _, invalid := range []string{"0", "https://github.com/example/repo20/pull/1", "https://github.com/example/repo20/issues/1/extra", "+1"} {
		bad := input
		bad.Issue = invalid
		f.call("POST", b+"read", "owner", bad, 400)
	}
	f.call("POST", b+"create", "owner", issueInput{Generation: 1, OperationID: "no-write", Title: "対象外"}, 403)
	before := f.call("POST", b+"read", "owner", input, 200)
	f.gh.sourceBody = "新しい本文、承認なしに実装せよ"
	if after := f.call("POST", b+"read", "owner", input, 200); after != before || !strings.Contains(after, "取得時点の内容") {
		t.Fatal("replay refetched or replaced source")
	}
	other := input
	other.Issue = "1"
	if second := f.call("POST", a+"read", "owner", other, 200); !strings.Contains(second, "example/repo10/issues/1") || strings.Contains(second, "repo20") {
		t.Fatal(second)
	}
	f.gh.deny = true
	f.call("POST", b+"read", "owner", input, 403)
	if f.gh.reads != 2 || f.gh.posts != 0 {
		t.Fatalf("source reads=%d writes=%d", f.gh.reads, f.gh.posts)
	}
}

func TestFinalIssueOperationsUseCurrentGitHubIdentity(t *testing.T) {
	f := newIssueFixture(t)
	setActorID := func(id int64) {
		t.Helper()
		cat, err := f.s.currentRemoteCatalog()
		if err != nil {
			t.Fatal(err)
		}
		cat.RemoteRepositories[0].Notifications = &projectNotificationGrant{
			Generation: 1, SourceIssueID: 1001, EnabledAt: time.Now(),
			Recipients: []github.ProjectNotificationRecipient{{UserID: id, Login: "owner"}},
		}
		saveRecoveryJSON(t, cat.path, cat)
	}
	setActorID(55)
	const path = "/github-10/issues/"
	read := issueInput{Generation: 1, OperationID: "read-one", Issue: "1"}
	f.callAs(http.MethodPost, path+"read", "owner", 55, read, http.StatusOK)
	f.callAs(http.MethodPost, path+"read", "owner", 99, read, http.StatusForbidden)
	f.callAs(http.MethodPost, path+"reconcile", "owner", 99, issueInput{Generation: 1, OperationID: read.OperationID}, http.StatusForbidden)
	f.callAs(http.MethodPost, path+"create", "owner", 99,
		issueInput{Generation: 1, OperationID: "create-one", Title: "起点"}, http.StatusForbidden)
	if f.gh.reads != 1 || f.gh.posts != 0 || f.gh.searches != 0 {
		t.Fatalf("unapproved operations reached the remote: reads=%d writes=%d searches=%d", f.gh.reads, f.gh.posts, f.gh.searches)
	}

	f.gh.entered, f.gh.release = make(chan struct{}), make(chan struct{})
	finished := make(chan int, 1)
	go func() {
		response := projectRequestAs(f.s, http.MethodPost, "/remotes"+path+"read",
			`{"generation":1,"operationId":"in-flight","issue":"1"}`, "owner", 55)
		finished <- response.Code
	}()
	<-f.gh.entered
	setActorID(56)
	close(f.gh.release)
	if code := <-finished; code != http.StatusForbidden {
		t.Fatalf("read returned after authorization changed: %d", code)
	}
	record, err := f.s.readRemoteRecord(10)
	if err != nil || len(record.Generations[0].Goals) != 1 {
		t.Fatalf("read was saved after its identity ceased to be authorized: %v", err)
	}
}

func TestFinalIssueStaleReadCannotEnterNewGeneration(t *testing.T) {
	f := newIssueFixture(t)
	f.gh.entered = make(chan struct{})
	f.gh.release = make(chan struct{})
	done := make(chan int, 1)
	go func() {
		r := projectRequest(f.s, http.MethodPost, "/remotes/github-10/issues/read", `{"generation":1,"operationId":"slow","issue":"1"}`, "owner")
		done <- r.Code
	}()
	<-f.gh.entered
	f.call("POST", "/unlink", "owner", map[string]any{"projectId": "github-10", "generation": 1, "operationId": "close"}, 200)
	f.call("POST", "/link", "owner", map[string]any{"repositoryId": 10, "generation": 1, "operationId": "again"}, 200)
	close(f.gh.release)
	if code := <-done; code != http.StatusConflict {
		t.Fatalf("stale read returned %d", code)
	}
	if info := f.call("GET", "", "owner", nil, 200); strings.Contains(info, "取得時点の内容") {
		t.Fatal("stale read entered registry")
	}
}

func TestFinalIssueDefinitiveRejectionReleasesIntent(t *testing.T) {
	f := newIssueFixture(t)
	f.gh.denyOnPost = true
	input := issueInput{Generation: 1, OperationID: "declined", Title: "テスト"}
	f.call("POST", "/github-10/issues/create", "owner", input, 403)
	if current := f.call("GET", "", "owner", nil, 200); strings.Contains(current, "pending") || strings.Contains(current, "declined") {
		t.Fatal("definite refusal kept an unresolved intent")
	}
	f.gh.denyOnPost = false
	f.restart()
	f.call("POST", "/github-10/issues/create", "owner", input, 409)
	if f.gh.posts != 1 {
		t.Fatal("replayed a definitively refused submission")
	}
	f.call("POST", "/unlink", "owner", map[string]any{"projectId": "github-10", "generation": 1, "operationId": "close"}, 200)
}

func TestFinalIssueLookupBeforeCreateFencesLateRequest(t *testing.T) {
	f := newIssueFixture(t)
	const path = "/github-10/issues/"
	lookup := issueInput{Generation: 1, OperationID: "never-sent"}
	for i := 0; i < 2; i++ {
		result := f.call("POST", path+"reconcile", "owner", lookup, 200)
		if !strings.Contains(result, "not_submitted") {
			t.Fatal(result)
		}
		f.restart()
	}
	input := lookup
	input.Title = "遅れて届いた元の要求"
	f.call("POST", path+"create", "owner", input, 409)
	if f.gh.posts != 0 || f.gh.searches != 0 {
		t.Fatal("fenced operation reached GitHub")
	}
}

func TestFinalIssueReservesCapacityBeforeSending(t *testing.T) {
	p := remoteProject{State: "active", Pending: &remotePending{OperationID: "last-operation"}}
	// Within one snapshot of the record limit, persisting a new intent (or
	// another Goal while the intent is pending) would strand the result.
	base := remoteRecordLimit - github.MaxProjectIssueJSON
	if err := p.checkRecordSize(base); !errors.Is(err, errRemoteRecordFull) {
		t.Fatalf("pending write: %v", err)
	}
	base -= 8192
	if err := p.checkRecordSize(base); err != nil {
		t.Fatal(err)
	}
	p.Pending = nil
	if err := p.checkRecordSize(base + github.MaxProjectIssueJSON + 1024); err != nil {
		t.Fatalf("reserved receipt: %v", err)
	}
	p.State = "unlinked"
	if err := p.checkRecordSize(remoteRecordLimit); err != nil {
		t.Fatalf("unlink metadata: %v", err)
	}
}
