// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testBot = "fixture-app[bot]"

type projectFixture struct {
	t          *testing.T
	key        *rsa.PrivateKey
	permission string
	bad        string
	scopes     []string
	creates    int
	issues     map[int64]map[string]any
}

func newProjectFixture(t *testing.T) *projectFixture {
	t.Helper()
	pem := testRSAPrivateKeyPEM(t)
	key, err := parseRSAPrivateKey([]byte(pem))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_APP_ID", "123")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", pem)
	t.Setenv("GITHUB_APP_PRIVATE_KEY_FILE", "")
	t.Setenv("GITHUB_TOKEN", "forbidden")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "must-use-explicit-id")
	return &projectFixture{t: t, key: key, permission: "write", issues: make(map[int64]map[string]any)}
}

func fixtureIssue(n int64, body string) map[string]any {
	name := "Org/renamed"
	path := "/repos/" + name + "/issues/" + strconv.FormatInt(n, 10)
	return map[string]any{"id": 1000 + n, "number": n, "title": "受付", "body": body, "state": "open", "repository_url": issueProbeAPI + "/repos/" + name,
		"url": issueProbeAPI + path, "html_url": "https://github.com/" + name + "/issues/" + strconv.FormatInt(n, 10), "updated_at": "2026-01-02T03:04:05Z",
		"user": map[string]any{"id": 77, "login": testBot, "type": "Bot"}}
}

func (f *projectFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	t := f.t
	path := r.URL.Path
	if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" {
		t.Fatalf("unexpected destination: %s", r.URL)
	}
	if path == "/app" || strings.HasPrefix(path, "/app/") {
		if !validFixtureAppJWT(r.Header.Get("Authorization"), &f.key.PublicKey) {
			t.Fatal("invalid App JWT")
		}
	} else if r.Header.Get("Authorization") != "Bearer install-token" {
		t.Fatal("incorrect repository credential")
	}
	rec := httptest.NewRecorder()
	status := http.StatusOK
	var obj any
	switch {
	case path == "/app" && r.Method == http.MethodGet:
		obj = map[string]any{"id": 123, "slug": "fixture-app"}
	case path == "/app/installations/42" && r.Method == http.MethodGet:
		x := map[string]any{"id": 42, "app_id": 123, "app_slug": "fixture-app", "permissions": map[string]string{"metadata": "read", "issues": f.permission}}
		if f.bad == "missing-slug" {
			delete(x, "app_slug")
		}
		if f.bad == "suspended" {
			x["suspended_at"] = "2026-01-02T03:04:05Z"
		}
		if f.bad == "app" {
			x["app_id"] = 99
		}
		obj = x
		if f.bad == "installation-unavailable" {
			status = http.StatusServiceUnavailable
		}
	case path == "/app/installations/42/access_tokens" && r.Method == http.MethodPost:
		var payload struct {
			Repos       []int64           `json:"repository_ids"`
			Permissions map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || !reflect.DeepEqual(payload.Repos, []int64{321}) || len(payload.Permissions) != 1 {
			t.Fatal("unscoped grant request")
		}
		access := payload.Permissions["issues"]
		f.scopes = append(f.scopes, access)
		permissions := map[string]string{"metadata": "read", "issues": access}
		x := map[string]any{"token": "install-token", "expires_at": time.Now().Add(time.Hour), "repository_selection": "selected", "repositories": []any{map[string]any{"id": 321}}, "permissions": permissions}
		switch f.bad {
		case "expired":
			x["expires_at"] = time.Now().Add(-time.Minute)
		case "scope":
			permissions["contents"] = "write"
		case "wrong-repo":
			x["repositories"] = []any{map[string]any{"id": 1}}
		}
		obj = x
		status = http.StatusCreated
	case (path == "/repositories/321" || path == "/repos/Org/renamed") && r.Method == http.MethodGet:
		id := 321
		if f.bad == "renamed-again" && path == "/repos/Org/renamed" || f.bad == "repository-id" {
			id = 888
		}
		obj = map[string]any{"id": id, "full_name": "Org/renamed"}
	case path == "/repos/Org/renamed/collaborators/owner/permission" && r.Method == http.MethodGet:
		permission, login, id := "read", "owner", 212
		switch f.bad {
		case "actor-revoked":
			permission = "none"
		case "actor-id":
			id++
		case "actor-login":
			login = "different"
		case "actor-unavailable":
			status = http.StatusServiceUnavailable
		case "actor-not-found":
			status = http.StatusNotFound
		}
		obj = map[string]any{"permission": permission, "user": map[string]any{"id": id, "login": login}}
	case path == "/repos/Org/renamed/collaborators/operator/permission" && r.Method == http.MethodGet:
		obj = map[string]any{"permission": "read", "user": map[string]any{"id": 213, "login": "operator"}}
	case path == "/users/"+testBot && r.Method == http.MethodGet:
		obj = map[string]any{"id": 77, "login": testBot, "type": "Bot"}
	case path == "/repos/Org/renamed/issues" && r.Method == http.MethodPost:
		f.creates++
		if got := f.scopes[len(f.scopes)-1]; got != "write" {
			t.Fatalf("issued POST with %s", got)
		}
		var payload CreateIssueRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload.Labels) != 0 {
			t.Fatal("invalid issue request")
		}
		x := fixtureIssue(5, payload.Body)
		x["title"] = payload.Title
		f.issues[5] = x
		if f.bad == "lost" {
			return nil, fmt.Errorf("discarded response with private-issue-body")
		}
		if strings.HasPrefix(f.bad, "post-") {
			status, _ = strconv.Atoi(strings.TrimPrefix(f.bad, "post-"))
			rec.Header().Set("Location", "https://elsewhere.invalid/do-not-follow")
			obj = map[string]any{"message": "upstream-body-do-not-log"}
			break
		}
		if f.bad == "malformed-created" {
			status = http.StatusCreated
			obj = map[string]any{"id": 55}
			break
		}
		if f.bad == "forbidden" {
			status = http.StatusForbidden
			obj = map[string]string{"message": "private-issue-body"}
			break
		}
		status = http.StatusCreated
		obj = x
	case path == "/repos/Org/renamed/issues" && r.Method == http.MethodGet:
		q := r.URL.Query()
		if q.Get("creator") != testBot || q.Get("state") != "all" || q.Get("sort") != "created" || q.Get("direction") != "asc" {
			t.Fatal("unbounded or open-only reconciliation")
		}
		page, err := strconv.ParseInt(q.Get("page"), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		if page == 2 && f.bad == "partial" {
			status = http.StatusForbidden
			obj = map[string]string{"message": "private-issue-body"}
			break
		}
		items := []map[string]any{}
		for n := (page-1)*10 + 1; n <= page*10; n++ {
			if i := f.issues[n]; i != nil {
				items = append(items, i)
			}
		}
		if page == 1 && f.issues[11] != nil {
			rec.Header().Set("Link", `<https://other.invalid/untrusted>; rel="next"`)
		}
		obj = items
	case strings.HasPrefix(path, "/repos/Org/renamed/issues/") && r.Method == http.MethodGet:
		n, err := strconv.ParseInt(strings.TrimPrefix(path, "/repos/Org/renamed/issues/"), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		obj = f.issues[n]
	default:
		t.Fatalf("unexpected API operation: %s %s", r.Method, path)
	}
	rec.WriteHeader(status)
	if err := json.NewEncoder(rec).Encode(obj); err != nil {
		t.Fatal(err)
	}
	return rec.Result(), nil
}

func TestProjectGitHubRepositoryForActors(t *testing.T) {
	for _, tc := range []struct {
		name, fault string
		wantOK      bool
	}{
		{name: "authorized", wantOK: true},
		{name: "app still authorized after actor revocation", fault: "actor-revoked"},
		{name: "login assigned to another ID", fault: "actor-id"},
		{name: "API returned a different actor", fault: "actor-login"},
		{name: "actor permission unavailable", fault: "actor-unavailable"},
		{name: "actor permission not found", fault: "actor-not-found"},
		{name: "repository renamed during the check", fault: "renamed-again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProjectFixture(t)
			f.bad = tc.fault
			repo, err := (ProjectGitHub{transport: f}).RepositoryForActors(context.Background(), 42, 321, false,
				ProjectActor{Login: "owner", ID: 212}, ProjectActor{Login: "operator"})
			if (err == nil) != tc.wantOK || tc.wantOK && (repo.ID != 321 || repo.CanCreate) {
				t.Fatalf("repository=%+v, err=%v", repo, err)
			}
			if tc.fault == "actor-not-found" && !errors.Is(err, ErrProjectGitHubDenied) {
				t.Fatalf("missing actor permission must be an access denial: %v", err)
			}
			if !reflect.DeepEqual(f.scopes, []string{"read"}) || f.creates != 0 {
				t.Fatalf("actor check escaped the read-only scope: scopes=%v creates=%d", f.scopes, f.creates)
			}
		})
	}
}

func TestProjectGitHubIssueLifecycle(t *testing.T) {
	f := newProjectFixture(t)
	p := ProjectGitHub{transport: f}
	ctx := context.Background()
	repo, err := p.Repository(ctx, 42, 321, true)
	if err != nil || repo.FullName != "Org/renamed" || !repo.CanCreate {
		t.Fatalf("current writable repository: %+v %v", repo, err)
	}
	const marker = "nonce-for-one-durable-operation"
	f.bad = "lost"
	_, err = p.CreateProjectIssue(ctx, 42, 321, "受付", "説明", marker)
	if !errors.Is(err, ErrProjectIssueUncertain) || strings.Contains(err.Error(), "private-issue-body") || f.creates != 1 {
		t.Fatalf("unexpected outcome: %v", err)
	}
	f.bad = ""
	recovered, found, err := p.FindProjectIssue(ctx, 42, 321, marker)
	if err != nil || !found || recovered.Number != 5 || recovered.Body != "説明\n\n<!-- arun:issue-operation=nonce-for-one-durable-operation -->" || recovered.ID != 1005 || recovered.RepositoryID != 321 {
		t.Fatalf("reconciliation failed: %v", err)
	}
	read, err := p.ReadIssue(ctx, 42, 321, 5)
	if err != nil || read != recovered || f.creates != 1 {
		t.Fatal("read changed the recovered source", err)
	}
	if !reflect.DeepEqual(f.scopes, []string{"write", "write", "read", "read"}) {
		t.Fatal("unexpected token scopes", f.scopes)
	}
	f.permission = "read"
	repo, err = p.Repository(ctx, 42, 321, true)
	if err != nil || repo.CanCreate {
		t.Fatal("read-only repository unavailable", err)
	}
	if _, err = p.CreateProjectIssue(ctx, 42, 321, "受付", "説明", marker); !errors.Is(err, ErrProjectGitHubDenied) || !errors.Is(err, ErrProjectIssueNotSent) || f.creates != 1 {
		t.Fatal("unauthorized POST")
	}
}

func TestProjectGitHubBindsGrantAndIssue(t *testing.T) {
	f := newProjectFixture(t)
	p := ProjectGitHub{transport: f}
	ctx := context.Background()
	for _, tc := range []struct {
		bad  string
		want error
	}{{"expired", ErrProjectGitHubDenied}, {"scope", ErrProjectGitHubDenied}, {"wrong-repo", ErrProjectGitHubDenied}, {"app", ErrProjectGitHubDenied}, {"suspended", ErrProjectGitHubDenied}, {"repository-id", ErrProjectGitHubTarget}, {"renamed-again", ErrProjectGitHubTarget}, {"pr", ErrProjectGitHubTarget}, {"other-number", ErrProjectGitHubTarget}, {"elsewhere", ErrProjectGitHubTarget}} {
		t.Run(tc.bad, func(t *testing.T) {
			i := fixtureIssue(7, "private source")
			switch tc.bad {
			case "pr":
				i["pull_request"] = map[string]any{}
			case "other-number":
				i["number"] = 8
			case "elsewhere":
				i["repository_url"] = issueProbeAPI + "/repos/Other/repo"
			}
			f.bad = tc.bad
			f.issues[7] = i
			if _, err := p.ReadIssue(ctx, 42, 321, 7); !errors.Is(err, tc.want) {
				t.Errorf("got %v, want %v", err, tc.want)
			}
		})
	}
	f.bad = "forbidden"
	_, err := p.CreateProjectIssue(ctx, 42, 321, "受付", "text", "unique")
	if !errors.Is(err, ErrProjectGitHubDenied) || strings.Contains(err.Error(), "private-issue-body") {
		t.Fatal("unclassified HTTP refusal", err)
	}
	f.bad = "missing-slug"
	created, err := p.CreateProjectIssue(ctx, 42, 321, "受付", "正常", "another")
	if err != nil || created.Number != 5 {
		t.Fatal("creation failed", err)
	}
}

func TestProjectGitHubOnlyReconcilesUniqueAppIssue(t *testing.T) {
	f := newProjectFixture(t)
	p := ProjectGitHub{transport: f}
	ctx := context.Background()
	marker := "private-nonce"
	body := "依頼\r\n\r\n" + issueFooter(marker)
	f.issues[1] = fixtureIssue(1, body)
	f.issues[1]["user"] = map[string]any{"login": testBot, "type": "Bot", "id": 78}
	f.issues[2] = fixtureIssue(2, body)
	f.issues[2]["pull_request"] = map[string]any{}
	f.issues[3] = fixtureIssue(3, "引用 "+issueFooter(marker))
	f.issues[11] = fixtureIssue(11, body)
	f.issues[11]["state"] = "closed"
	issue, found, err := p.FindProjectIssue(ctx, 42, 321, marker)
	if err != nil || !found || issue.Number != 11 || issue.Body != body {
		t.Fatal("failed to match closed issue on later page", err)
	}
	f.issues[4] = fixtureIssue(4, body)
	_, found, err = p.FindProjectIssue(ctx, 42, 321, marker)
	if found || !errors.Is(err, ErrProjectIssueUncertain) {
		t.Fatal("duplicate marker was matched", err)
	}
	f.bad = "partial"
	_, found, err = p.FindProjectIssue(ctx, 42, 321, marker)
	if found || err == nil {
		t.Fatal("partial listing was treated as unique")
	}
	delete(f.issues, 4)
	delete(f.issues, 11)
	f.bad = ""
	_, found, err = p.FindProjectIssue(ctx, 42, 321, marker)
	if found || err != nil {
		t.Fatal("wrong creator, quoted marker or PR matched", err)
	}
	if f.creates != 0 {
		t.Fatal("reconciliation wrote remotely")
	}
}

func TestProjectGitHubAmbiguousPOSTIsNeverReplayed(t *testing.T) {
	f := newProjectFixture(t)
	p := ProjectGitHub{transport: f}
	for _, result := range []string{"post-301", "post-307", "post-308", "post-400", "post-408", "post-409", "post-429", "post-500", "post-503", "malformed-created"} {
		t.Run(result, func(t *testing.T) {
			f.bad = result
			prior := f.creates
			_, err := p.CreateProjectIssue(context.Background(), 42, 321, "試験", "private-body", "unique")
			if !errors.Is(err, ErrProjectIssueUncertain) || errors.Is(err, ErrProjectIssueNotSent) || errors.Is(err, ErrProjectGitHubDenied) || errors.Is(err, ErrProjectGitHubTarget) || f.creates != prior+1 {
				t.Fatalf("unexpected result or issue POST count: %v, %d", err, f.creates-prior)
			}
		})
	}
}

func TestProjectGitHubBeforeIssueSend(t *testing.T) {
	f := newProjectFixture(t)
	f.bad = "installation-unavailable"
	_, err := (ProjectGitHub{transport: f}).CreateProjectIssue(context.Background(), 42, 321, "title", "body", "marker")
	if !errors.Is(err, ErrProjectIssueNotSent) || errors.Is(err, ErrProjectIssueUncertain) || f.creates != 0 {
		t.Fatal("preparatory request misclassified", err)
	}
}
