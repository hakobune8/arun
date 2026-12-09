// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func (f *issueFixture) driveRFCs() {
	f.t.Helper()
	ctx := context.Background()
	for _, id := range f.s.remoteRFCWork(ctx) {
		if err := f.s.driveRemoteRFC(ctx, id); err != nil {
			f.t.Errorf("drive RFC for repo %d: %v", id, err)
		}
	}
}

func (f *issueFixture) bindRFC(repo int64, op string) {
	f.t.Helper()
	f.bindRFCAs(repo, op, "owner")
}

func (f *issueFixture) bindRFCAs(repo int64, op, actor string) {
	f.t.Helper()
	f.call("POST", "/unlink", actor, map[string]any{"projectId": remoteID(repo), "generation": 1, "operationId": fmt.Sprintf("old-unbind-%d", repo)}, 200)
	f.call("POST", "/link", actor, map[string]any{"repositoryId": repo, "generation": 1, "operationId": fmt.Sprintf("rfc-bind-%d", repo), "initialIssueOperation": op}, 200)
}

func (f *issueFixture) grantRFC(repo, units int64) {
	f.t.Helper()
	cat, err := f.s.currentRemoteCatalog()
	if err != nil {
		f.t.Fatal(err)
	}
	for i := range cat.RemoteRepositories {
		if cat.RemoteRepositories[i].RepositoryID == repo {
			cat.RemoteRepositories[i].RFCPreparation = &rfcPreparationGrant{Expires: time.Now().Add(time.Hour), Units: units}
		}
	}
	saveRecoveryJSON(f.t, cat.path, cat)
}

func (f *issueFixture) rfc(repo int64) *remoteRFC {
	f.t.Helper()
	rec, err := f.s.readRemoteRecord(repo)
	if err != nil {
		f.t.Fatal(err)
	}
	return rec.Generations[len(rec.Generations)-1].RFC
}

func fixtureRFCResult(request *rfcRequest, units int64) rfcResult {
	return rfcResult{ProjectID: request.ProjectID, Generation: request.Generation, ExecutionID: request.ExecutionID,
		SourceSHA: request.SourceSHA, UsedUnits: &units, Draft: rfcDraft{
			Goal:  "起点 Issue の要求を整理する",
			Scope: []string{"対象リポジトリ"}, Acceptance: []string{"所管者が結果を確認できる"}, OpenIssues: []string{"対象環境"},
		}}
}

func TestRemoteRFCRegistrationAndDecision(t *testing.T) {
	f := newIssueFixture(t)
	f.bindRFC(10, "first")
	f.bindRFC(20, "read-first")
	f.grantRFC(10, 1)
	f.grantRFC(20, 1)

	f.call("POST", "/github-10/issues/read", "owner", map[string]any{"generation": 2, "operationId": "extra", "issue": "1"}, 200)
	if k := f.rfc(10); k.State != "" {
		t.Fatalf("additional issue queued the RFC: %+v", k)
	}
	f.call("POST", "/github-10/issues/create", "owner", map[string]any{"generation": 2, "operationId": "first", "title": "配送を整理する", "body": "初回起票の内容"}, http.StatusAccepted)
	if k := f.rfc(10); k.State != "" {
		t.Fatalf("uncertain Issue queued the RFC: %+v", k)
	}
	f.restart()
	for i := 0; i < 2; i++ {
		f.call("POST", "/github-10/issues/reconcile", "owner", map[string]any{"generation": 2, "operationId": "first"}, 200)
	}
	f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "read-first", "issue": "1"}, 200)
	first, other := f.rfc(10), f.rfc(20)
	if first.State != "queued" || other.State != "queued" || first.ReceiptID == other.ReceiptID || f.gh.posts != 1 {
		t.Fatalf("bad registration: %+v, %+v; post count %d", first, other, f.gh.posts)
	}
	// An upstream edit after admission must not silently replace the issue
	// snapshot used for drafting, including after the controller restarts.
	f.gh.sourceBody = "受付後に更新された内容"
	f.restart()
	f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "read-first", "issue": "1"}, 200)
	calls := 0
	f.s.rfcRunner = func(_ context.Context, req rfcRequest, receive func() error) (rfcResult, error) {
		calls++
		if req.Issue.RepositoryID == 10 && req.Issue.Body != "初回起票の内容" ||
			req.Issue.RepositoryID == 20 && req.Issue.Body != "取得時点の内容" {
			t.Errorf("wrong input: %+v", req)
		}
		if k := f.rfc(req.Issue.RepositoryID); k.State != "queued" || k.ReservedUnits != 1 {
			t.Errorf("before receipt: %+v", k)
		}
		if err := receive(); err != nil {
			return rfcResult{}, err
		}
		if k := f.rfc(req.Issue.RepositoryID); k.State != "running" {
			t.Errorf("after receipt: %+v", k)
		}
		return fixtureRFCResult(&req, 1), nil
	}
	f.driveRFCs()
	f.driveRFCs()
	first, other = f.rfc(10), f.rfc(20)
	if calls != 2 || first.State != "ready" || other.State != "ready" || first.Version == other.Version || first.ReservedUnits != 0 {
		t.Fatalf("bad draft: %d %+v %+v", calls, first, other)
	}
	f.call("POST", "/github-10/rfc/decide", "owner", map[string]any{"generation": 2, "version": other.Version, "action": "adopt"}, 409)
	f.call("POST", "/github-10/rfc/decide", "reader", map[string]any{"generation": 2, "version": first.Version, "action": "adopt"}, 403)
	f.call("POST", "/unlink", "owner", map[string]any{"projectId": "github-10", "generation": 2, "operationId": "blocked"}, 409)
	for i := 0; i < 2; i++ {
		f.call("POST", "/github-10/rfc/decide", "owner", map[string]any{"generation": 2, "version": first.Version, "action": "adopt"}, 200)
		if i == 0 {
			f.restart()
		}
	}
	if f.rfc(10).State != "adopted" || f.rfc(20).State != "ready" {
		t.Fatal("decision changed the wrong project")
	}
}

func TestRemoteRFCRejectedSourceReplacementAndBudget(t *testing.T) {
	f := newIssueFixture(t)
	f.bindRFC(20, "old")
	f.grantRFC(20, 0)
	f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "new", "previousSourceOperation": "old", "issue": "1"}, 409)
	f.call("POST", "/github-20/issues/reconcile", "owner", map[string]any{"generation": 2, "operationId": "old"}, 200)
	f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "new", "previousSourceOperation": "old", "issue": "1"}, 200)
	f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "old", "issue": "1"}, 409)
	f.s.rfcRunner = func(context.Context, rfcRequest, func() error) (rfcResult, error) {
		t.Fatal("started without budget")
		return rfcResult{}, nil
	}
	f.driveRFCs()
	if k := f.rfc(20); k.State != "stopped" || k.Reason != "budget_unavailable" || k.ReservedUnits != 0 {
		t.Fatalf("unexpected budget state: %+v", k)
	}
}

func TestRemoteRFCUnknownOutcomeIsFenced(t *testing.T) {
	f := newIssueFixture(t)
	f.bindRFC(20, "start")
	f.grantRFC(20, 1)
	f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "start", "issue": "1"}, 200)
	f.s.rfcRunner = func(_ context.Context, _ rfcRequest, receive func() error) (rfcResult, error) {
		if err := receive(); err != nil {
			return rfcResult{}, err
		}
		return rfcResult{}, context.DeadlineExceeded
	}
	f.driveRFCs()
	f.restart()
	f.driveRFCs()
	if k := f.rfc(20); k.State != "stopped" || k.Reason != "outcome_unknown" || k.ReservedUnits != 1 {
		t.Fatalf("unknown execution did not survive restart: %+v", k)
	}
	f.call("POST", "/unlink", "owner", map[string]any{"projectId": "github-20", "generation": 2, "operationId": "unlink"}, 409)
}

func TestRemoteRFCForceStopAndRestart(t *testing.T) {
	f := newIssueFixture(t)
	f.bindRFC(20, "start")
	f.grantRFC(20, 1)
	f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "start", "issue": "1"}, 200)
	started, stopping, allowEnd := make(chan string, 1), make(chan struct{}), make(chan struct{})
	f.s.rfcRunner = func(ctx context.Context, req rfcRequest, receive func() error) (rfcResult, error) {
		if err := receive(); err != nil {
			return rfcResult{}, err
		}
		started <- req.ExecutionID
		<-ctx.Done()
		close(stopping)
		<-allowEnd
		out := fixtureRFCResult(&req, 0)
		out.Terminated = true
		return out, ctx.Err()
	}
	done := make(chan struct{})
	go func() {
		f.driveRFCs()
		close(done)
	}()
	execution := <-started
	stop := map[string]any{"generation": 2, "executionId": execution, "reason": "作業条件の変更"}
	restart := map[string]any{"generation": 2, "executionId": execution}
	f.call("POST", "/github-20/rfc/stop", "owner", stop, 200)
	<-stopping
	if k := f.rfc(20); k.State != "stopping" || k.ReservedUnits != 1 {
		t.Fatalf("premature settlement: %+v", k)
	}
	f.call("POST", "/github-20/rfc/restart", "owner", restart, 409)
	close(allowEnd)
	<-done
	if k := f.rfc(20); k.State != "canceled" || k.ReservedUnits != 0 || k.Draft != nil || k.Cancellation == nil {
		t.Fatalf("stop not committed: %+v", k)
	}
	f.restart()
	for i := 0; i < 2; i++ {
		f.call("POST", "/github-20/rfc/restart", "owner", restart, 200)
	}
	f.call("POST", "/github-20/rfc/stop", "owner", stop, 409)
	f.s.rfcRunner = func(_ context.Context, req rfcRequest, receive func() error) (rfcResult, error) {
		if req.ExecutionID == execution {
			t.Error("restart reused the canceled execution")
		}
		if err := receive(); err != nil {
			return rfcResult{}, err
		}
		return fixtureRFCResult(&req, 1), nil
	}
	f.driveRFCs()
	if k := f.rfc(20); k.State != "ready" || k.Attempt != 2 || len(k.History) != 1 || k.History[0].Cancellation == nil ||
		k.TotalUsedUnits != 1 {
		t.Fatalf("restart lost evidence: %+v", k)
	}
}

func TestRemoteRFCBrowser(t *testing.T) {
	if os.Getenv("ARUN_RFC_BROWSER") != "automated" {
		t.Skip("opt-in RFC preparation browser fixture")
	}
	for _, width := range []int{1440, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			f := newIssueFixture(t)
			for _, repo := range []int64{10, 20} {
				f.call("POST", "/unlink", "owner", map[string]any{
					"projectId": remoteID(repo), "generation": 1, "operationId": fmt.Sprintf("browser-unlink-%d", repo),
				}, 200)
				f.grantRFC(repo, 1)
			}
			s := f.s
			var firstRead bool
			s.rfcRunner = func(ctx context.Context, req rfcRequest, receive func() error) (rfcResult, error) {
				if err := receive(); err != nil {
					return rfcResult{}, err
				}
				if req.Issue.RepositoryID == 20 && !firstRead {
					firstRead = true
					<-ctx.Done()
					out := fixtureRFCResult(&req, 0)
					out.Terminated = true
					return out, ctx.Err()
				}
				out := fixtureRFCResult(&req, 1)
				out.Draft.Goal = req.Issue.Title + "の要件を確認する"
				return out, nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			done := make(chan struct{})
			go func() { s.runRemoteRFCs(ctx); close(done) }()
			t.Cleanup(func() { cancel(); <-done })
			server := httptest.NewServer(s.server.Handler)
			defer server.Close()
			auth, err := json.Marshal(authUser{Login: "owner", ExpiresAt: time.Now().Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			cookie := signedCookie(sessionCookieName, string(auth), time.Hour, s.auth.SessionSecret)
			cmd := exec.CommandContext(ctx, "node", "scripts/remote-rfc-e2e.mjs")
			cmd.Dir = filepath.Join("..", "..", "web")
			cmd.Env = append(os.Environ(), "ARUN_RFC_ORIGIN="+server.URL, "ARUN_RFC_WIDTH="+fmt.Sprint(width),
				"ARUN_RFC_COOKIE_NAME="+cookie.Name, "ARUN_RFC_COOKIE="+cookie.Value)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("RFC browser: %v\n%s", err, out)
			}
			t.Logf("%s", out)
			f.gh.mu.Lock()
			posts := f.gh.posts
			f.gh.mu.Unlock()
			if posts != 1 || f.rfc(10).State != "adopted" || f.rfc(20).State != "ready" || f.rfc(20).Attempt != 2 {
				t.Fatal("browser actions did not match persisted RFC evidence")
			}
		})
	}
}

func TestRemoteRFCProjectsRunConcurrently(t *testing.T) {
	f := newIssueFixture(t)
	for _, repo := range []int64{10, 20} {
		op := fmt.Sprintf("first-%d", repo)
		f.bindRFC(repo, op)
		f.grantRFC(repo, 1)
		f.call("POST", "/"+remoteID(repo)+"/issues/read", "owner",
			map[string]any{"generation": 2, "operationId": op, "issue": "1"}, 200)
	}
	started := make(chan int64, 4)
	release := make(chan struct{})
	f.s.rfcRunner = func(ctx context.Context, req rfcRequest, receive func() error) (rfcResult, error) {
		if err := receive(); err != nil {
			return rfcResult{}, err
		}
		started <- req.Issue.RepositoryID
		select {
		case <-release:
			return fixtureRFCResult(&req, 1), nil
		case <-ctx.Done():
			return rfcResult{}, ctx.Err()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { f.s.runRemoteRFCs(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	active := map[int64]bool{}
	for len(active) < 2 {
		select {
		case repo := <-started:
			if active[repo] {
				t.Fatalf("repository %d was dispatched twice", repo)
			}
			active[repo] = true
		case <-ctx.Done():
			t.Fatalf("both projects did not reach their workers: %+v", active)
		}
	}
	// Allow the scheduler to revisit the live records before either worker returns.
	select {
	case repo := <-started:
		t.Fatalf("repository %d was dispatched a second time", repo)
	case <-time.After(1200 * time.Millisecond):
	}
	for _, repo := range []int64{10, 20} {
		if k := f.rfc(repo); k.State != "running" || k.ReservedUnits != 1 {
			t.Fatalf("worker state for repo %d: %+v", repo, k)
		}
	}
	close(release)
	for _, repo := range []int64{10, 20} {
		for f.rfc(repo).State != "ready" {
			select {
			case <-ctx.Done():
				t.Fatalf("RFC for repository %d did not become ready", repo)
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
}

func TestRemoteRFCUnconfirmedStopKeepsReservation(t *testing.T) {
	f := newIssueFixture(t)
	f.bindRFC(20, "start")
	f.grantRFC(20, 1)
	f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "start", "issue": "1"}, 200)
	started := make(chan string, 1)
	f.s.rfcRunner = func(ctx context.Context, req rfcRequest, receive func() error) (rfcResult, error) {
		if err := receive(); err != nil {
			return rfcResult{}, err
		}
		started <- req.ExecutionID
		<-ctx.Done()
		return rfcResult{}, ctx.Err() // The adapter disappeared without a terminal receipt.
	}
	done := make(chan struct{})
	go func() { f.driveRFCs(); close(done) }()
	execution := <-started
	f.call("POST", "/github-20/rfc/stop", "owner", map[string]any{
		"generation": 2, "executionId": execution, "reason": "停止結果を確認する",
	}, 200)
	<-done
	f.restart()
	f.driveRFCs()
	if k := f.rfc(20); k.State != "stopped" || k.Reason != "outcome_unknown" ||
		k.ReservedUnits != 1 || k.Cancellation == nil || k.UsedUnits != nil {
		t.Fatalf("lost stop receipt released the reservation: %+v", k)
	}
	f.call("POST", "/github-20/rfc/restart", "owner", map[string]any{"generation": 2, "executionId": execution}, 409)
	f.call("POST", "/unlink", "owner", map[string]any{"projectId": "github-20", "generation": 2, "operationId": "unbind"}, 409)
}
