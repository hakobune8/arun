// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	arungh "github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

// Only the identity read is available; a repo write or Issue call is a test failure.
type testRegistryGitHub struct {
	projectGitHubClient
	repository func(int64, int64) (arungh.ProjectRepository, error)
}

func (p testRegistryGitHub) Repository(_ context.Context, installation, repo int64, _ bool) (arungh.ProjectRepository, error) {
	return p.repository(installation, repo)
}

func (p testRegistryGitHub) RepositoryForActors(ctx context.Context, installation, repo int64, write bool, _ ...arungh.ProjectActor) (arungh.ProjectRepository, error) {
	return p.Repository(ctx, installation, repo, write)
}

func TestRemoteRegistryBetaHistoryAndStartFence(t *testing.T) {
	root, err := filepath.EvalSymlinks(rdadtest.PrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "registry")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, path := recoveryConfig(t)
	cfg.StartKey = ""
	saveRecoveryJSON(t, path, &cfg)
	catalog := projectCatalog{Directory: dir, Registrars: []string{"owner", "registrar"}, Projects: []projectSpec{{projectName: projectName{"beta", "Beta 案件"}, Config: path}},
		RemoteRepositories: []remoteRepositoryGrant{{RepositoryID: 91, InstallationID: 7, Actors: []string{"owner", "registrar"}, AllowCreate: true}, {RepositoryID: 92, InstallationID: 7, Actors: []string{"owner"}}}}
	catPath := filepath.Join(root, "catalog.json")
	saveRecoveryJSON(t, catPath, &catalog)
	t.Setenv("ARUN_RDAD_PROJECTS", catPath)
	t.Setenv("ARUN_RDAD_CONFIG", "")
	names := map[int64]string{91: "test/alpha", 92: "test/beta"}
	spawn := func() *Server {
		s := NewServer(4321)
		if s.projectSetupErr != nil {
			t.Fatal(s.projectSetupErr)
		}
		s.auth.Required = true
		s.auth.SessionSecret = "registry-fixture"
		t.Cleanup(s.rdadCancel)
		s.projectGitHub = testRegistryGitHub{repository: func(install, id int64) (arungh.ProjectRepository, error) {
			if install != 7 || names[id] == "" {
				return arungh.ProjectRepository{}, arungh.ErrProjectGitHubDenied
			}
			return arungh.ProjectRepository{ID: id, FullName: names[id], CanCreate: true}, nil
		}}
		return s
	}
	s := spawn()
	post := func(path, input, actor string, expect int) string {
		t.Helper()
		res := projectRequest(s, "POST", path, input, actor)
		if res.Code != expect {
			t.Fatalf("%s as %s HTTP %d: %s", path, actor, res.Code, res.Body.String())
		}
		return res.Body.String()
	}
	list := func() []remoteProjectView {
		t.Helper()
		res := projectRequest(s, "GET", "/remotes", "", "owner")
		var result struct{ Projects []remoteProjectView }
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &result) != nil {
			t.Fatalf("list: %d %s", res.Code, res.Body.String())
		}
		return result.Projects
	}
	post("", `{"id":"beta"}`, "owner", 200)
	before, err := os.ReadFile(filepath.Join(dir, "beta.json"))
	if err != nil {
		t.Fatal(err)
	}
	link := `{"repositoryId":91,"generation":0,"operationId":"attach","legacyProjectId":"beta"}`
	unlink := `{"projectId":"github-91","generation":1,"operationId":"detach"}`
	post("/remotes/link", link, "registrar", 403) // can register, cannot claim this Beta history
	post("/remotes/link", link, "owner", 200)
	post("/remotes/link", link, "owner", 200)
	post("/beta/start", `{"key":"stale"}`, "owner", 409)
	post("/remotes/link", `{"repositoryId":92,"generation":0,"operationId":"other","legacyProjectId":"beta"}`, "owner", 409)
	post("/remotes/link", `{"repositoryId":92,"generation":0,"operationId":"attach"}`, "owner", 409)
	names[91] = "test/renamed"
	if rows := list(); len(rows) != 1 || rows[0].ID != "github-91" || rows[0].FullName != names[91] || rows[0].Name != names[91] {
		t.Fatalf("renamed binding: %+v", rows)
	}
	post("/remotes/unlink", unlink, "owner", 200)
	post("/remotes/unlink", unlink, "owner", 200)
	s.rdadCancel()
	s = spawn()
	post("/remotes/link", `{"repositoryId":91,"generation":1,"operationId":"attach-new","name":"改行は\n不可"}`, "owner", 400)
	post("/remotes/link", fmt.Sprintf(`{"repositoryId":91,"generation":1,"operationId":"attach-new","name":%q}`, strings.Repeat("名", 81)), "owner", 400)
	post("/remotes/link", `{"repositoryId":91,"generation":1,"operationId":"attach-new","name":"  在庫レポート  "}`, "owner", 200)
	post("/remotes/link", `{"repositoryId":91,"generation":1,"operationId":"attach-new","name":"在庫レポート"}`, "owner", 200)
	post("/remotes/link", `{"repositoryId":91,"generation":1,"operationId":"attach-new","name":"別の名前"}`, "owner", 409)
	post("/remotes/link", `{"repositoryId":91,"generation":1,"operationId":"attach-new"}`, "owner", 409)
	s.rdadCancel()
	s = spawn()
	names[91] = "test/renamed-again"
	post("/remotes/unlink", `{"projectId":"github-91","generation":1,"operationId":"stale-unlink"}`, "owner", 409)
	post("/beta/pump", `{}`, "owner", 409)
	cfg.StartKey = "stale-automatic-start"
	saveRecoveryJSON(t, path, &cfg)
	project := &s.projects.Projects[0]
	b, err := s.projects.registered(project)
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	if err := s.phaseServer(b).withLegacyDriver(func(bool) error { ran = true; return nil }); err != nil || ran {
		t.Fatalf("old background driver resumed: %v, %t", err, ran)
	}
	if got := projectRequest(s, "GET", "/beta/overview", "", "owner"); got.Code != 200 {
		t.Fatalf("history is not visible: %d", got.Code)
	}
	after, err := os.ReadFile(filepath.Join(dir, "beta.json"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("Beta registration was modified")
	}
	rows := list()
	if len(rows) != 2 || rows[0].State != "unlinked" || rows[1].Generation != 2 || rows[1].LegacyProjectID != "" || rows[0].LegacyProjectID != "beta" ||
		rows[1].Name != "在庫レポート" || rows[1].FullName != names[91] {
		t.Fatalf("generations: %+v", rows)
	}
	if _, err := os.Stat(filepath.Join(cfg.Directory, "controller", "phase.json")); !os.IsNotExist(err) {
		t.Fatalf("old phase started: %v", err)
	}

	// An installation that no longer reads the repo cannot reveal private Issue
	// snapshots. Local, non-content metadata still explains the outstanding claim.
	current, _, err := s.remoteProjectForOperation("owner", "github-91", 2)
	if err != nil {
		t.Fatal(err)
	}
	current.Goals = []remoteGoal{{OperationID: "read-private", Issue: arungh.ProjectIssue{ID: 301, RepositoryID: 91, Title: "private-title", Body: "private-body"}}}
	current.Pending = &remotePending{OperationID: "create-private", Title: "private-pending-title"}
	if err := s.saveRemoteProject(current); err != nil {
		t.Fatal(err)
	}
	delete(names, 91)
	rows = list()
	if len(rows) != 2 || len(rows[1].Goals) != 0 || rows[1].Pending == nil || rows[1].Pending.OperationID != "create-private" || rows[1].Pending.Title != "" || rows[1].HoldReason == "" {
		t.Fatalf("private data exposed or claim lost: %+v", rows)
	}

	// An operator revocation takes effect on this server immediately.
	catalog.RemoteRepositories[0].Actors = []string{"registrar"}
	saveRecoveryJSON(t, catPath, &catalog)
	if len(list()) != 0 {
		t.Fatal("revoked project history exposed")
	}
	post("/remotes/unlink", `{"projectId":"github-91","generation":2,"operationId":"after-revoke"}`, "owner", 403)
}

func TestRemoteRegistryConcurrentAttachAndPendingHold(t *testing.T) {
	dir := rdadtest.PrivateTempDir(t)
	s := &Server{projects: &projectCatalog{Directory: dir, Registrars: []string{"owner"}, RemoteRepositories: []remoteRepositoryGrant{{RepositoryID: 80, InstallationID: 7, Actors: []string{"owner"}}}}}
	s.projectGitHub = testRegistryGitHub{repository: func(_, id int64) (arungh.ProjectRepository, error) {
		return arungh.ProjectRepository{ID: id, FullName: "test/input"}, nil
	}}
	user := &authUser{Login: "owner", ExpiresAt: time.Now().Add(time.Hour)}
	req := httptest.NewRequest("POST", "http://localhost/", http.NoBody)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			zero := int64(0)
			_, err := s.linkRemote(req, user, &remoteRequest{RepositoryID: 80, Generation: &zero, OperationID: "same"})
			if err != nil {
				t.Errorf("concurrent replay: %v", err)
			}
		}()
	}
	wg.Wait()
	p, _, err := s.remoteProjectForOperation("owner", "github-80", 1)
	if err != nil {
		t.Fatal(err)
	}
	p.Pending = &remotePending{OperationID: "pending", Title: "unknown"}
	if err := s.saveRemoteProject(p); err != nil {
		t.Fatal(err)
	}
	one := int64(1)
	_, err = s.unlinkRemote(req, user, &remoteRequest{ProjectID: p.ID, Generation: &one, OperationID: "unlink"})
	if err == nil || !strings.Contains(err.Error(), "照合") {
		t.Fatalf("missing pending hold: %v", err)
	}
}

func TestRemoteRegistryUnlinkRequiresTerminalWorkAndSettlement(t *testing.T) {
	p := rdad.Plan{Packages: []rdad.Package{{ID: "WP-01"}}}
	used := int64(0)
	for _, tc := range []struct {
		name string
		work *rdad.Work
		hold bool
	}{
		{"owner decision", &rdad.Work{State: "awaiting_acceptance"}, true},
		{"recoverable stop", &rdad.Work{State: "blocked"}, true},
		{"open worker", &rdad.Work{State: "canceled", Attempts: []rdad.Attempt{{Spent: &used}}}, true},
		{"unsettled reservation", &rdad.Work{State: "accepted", Attempts: []rdad.Attempt{{Terminated: true}}}, true},
		{"pending recovery", &rdad.Work{State: "canceled", RecoveryRequest: &rdad.RecoveryRequest{Status: "received"}}, true},
		{"unresolved external operation", &rdad.Work{State: "accepted", Publications: map[string]*rdad.Publication{"push": {Status: "unknown"}}}, true},
		{"confirmed cancellation", &rdad.Work{State: "canceled", Attempts: []rdad.Attempt{{Terminated: true, Spent: &used}}}, false},
		{"accepted revised plan", &rdad.Work{State: "accepted", PlanRevision: &rdad.PlanRevision{Status: "approved"}}, false},
		{"rejected requires plan review", &rdad.Work{State: "rejected"}, true},
		{"accepted", &rdad.Work{State: "accepted", Attempts: []rdad.Attempt{{Terminated: true, Spent: &used}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := rdad.State{Work: map[string]*rdad.Work{"WP-01": tc.work}}
			why := remotePhaseHold(&p, &st)
			if (why != "") != tc.hold || tc.hold && !strings.Contains(why, "WP-01") {
				t.Fatalf("hold: %q", why)
			}
		})
	}
}
