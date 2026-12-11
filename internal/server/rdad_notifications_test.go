// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/github"
)

type notificationFixture struct {
	t          *testing.T
	target     github.ProjectNotificationTarget
	recipient  github.ProjectNotificationRecipient
	beforePost func()
	posts      int
	lookups    int
	postError  error
	comment    github.ProjectNotificationComment
	found      bool
}

func (f *notificationFixture) CreateProjectNotification(_ context.Context, target github.ProjectNotificationTarget,
	recipient github.ProjectNotificationRecipient, body, marker string, claim func(int64) error) (github.ProjectNotificationComment, error) {
	f.t.Helper()
	if target != f.target || recipient != f.recipient || !isNotificationDigest(marker) ||
		strings.Count(body, "@") != 1 || !strings.Contains(body, "https://arun.test/#repositories/github-10/2?request=rfc-") ||
		strings.Contains(body, "取得時点の内容") {
		f.t.Fatalf("bad notification target, identity, or body: %+v %+v %s", target, recipient, body)
	}
	if f.beforePost != nil {
		f.beforePost()
	}
	if err := claim(42); err != nil {
		return github.ProjectNotificationComment{}, errors.Join(github.ErrProjectCommentNotSent, err)
	}
	f.posts++
	if f.postError != nil {
		return github.ProjectNotificationComment{}, f.postError
	}
	if f.comment.ID != 0 {
		return f.comment, nil
	}
	return github.ProjectNotificationComment{}, github.ErrProjectCommentUnknown
}

func (f *notificationFixture) FindProjectNotification(_ context.Context, target github.ProjectNotificationTarget,
	marker string, bot int64) (github.ProjectNotificationComment, bool, error) {
	f.t.Helper()
	if target != f.target || bot != 42 || !isNotificationDigest(marker) {
		f.t.Fatalf("reconciliation used a different issue or actor: %+v %s %d", target, marker, bot)
	}
	f.lookups++
	return github.ProjectNotificationComment{ID: 731, URL: "https://github.com/example/repo10/issues/1#issuecomment-731"}, f.found, nil
}

func readyNotificationRFC(t *testing.T, configured func(*projectNotificationGrant)) (*issueFixture, *notificationFixture) {
	t.Helper()
	f := newIssueFixture(t)
	f.bindRFC(10, "source")
	f.grantRFC(10, 2)
	recipient := github.ProjectNotificationRecipient{UserID: 55, Login: "owner"}
	grant := &projectNotificationGrant{Generation: 2, SourceIssueID: 1001, EnabledAt: time.Now().Add(-time.Minute),
		Recipients: []github.ProjectNotificationRecipient{recipient}}
	configured(grant)
	catalog, err := f.s.currentRemoteCatalog()
	if err != nil {
		t.Fatal(err)
	}
	catalog.RemoteRepositories[0].Notifications = grant
	saveRecoveryJSON(t, catalog.path, catalog)
	f.s.rfcRunner = func(_ context.Context, req rfcRequest, receive func() error) (rfcResult, error) {
		if err := receive(); err != nil {
			return rfcResult{}, err
		}
		return fixtureRFCResult(&req, 1), nil
	}
	f.callAs("POST", "/github-10/issues/read", "owner", recipient.UserID, map[string]any{"generation": 2, "operationId": "source", "issue": "1"}, 200)
	f.driveRFCs()
	if f.rfc(10).State != "ready" {
		t.Fatal("RFC fixture did not become ready")
	}
	t.Setenv("ARUN_PUBLIC_URL", "https://arun.test")
	remote := &notificationFixture{t: t, recipient: recipient,
		target: github.ProjectNotificationTarget{InstallationID: 20, RepositoryID: 10, IssueID: 1001, Number: 1}}
	if grant.PhaseIssue != nil {
		remote.target.IssueID, remote.target.Number = grant.PhaseIssue.ID, grant.PhaseIssue.Number
	}
	setNotificationFixture(f.s, remote)
	return f, remote
}

func setNotificationFixture(s *Server, remote *notificationFixture) {
	s.decisionGitHub = remote
	s.auth.ClientID, s.auth.ClientSecret, s.auth.RedirectURL = "fixture", "fixture-secret", "https://arun.test/auth/callback"
}

func syncNotification(t *testing.T, s *Server) *notificationLedger {
	t.Helper()
	if err := s.syncProjectNotifications(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	ledger, err := s.readNotificationLedger(10)
	if err != nil {
		t.Fatal(err)
	}
	return ledger
}

func TestProjectNotificationOutboxSurvivesRestartAndChangedTarget(t *testing.T) {
	f, remote := readyNotificationRFC(t, func(cfg *projectNotificationGrant) {
		cfg.PhaseIssue = &notificationIssueBinding{ID: 1010, Number: 10}
	})
	p, grant, err := f.s.projectNotificationGrant(10)
	if err != nil || f.s.notificationIdentityAllowed(p, grant, &authUser{Login: "owner", GitHubID: 999}) ||
		!f.s.notificationIdentityAllowed(p, grant, &authUser{Login: "owner", GitHubID: 55}) {
		t.Fatalf("notification decision identity not bound to the current GitHub account: %v", err)
	}
	ledger := syncNotification(t, f.s)
	if len(ledger.Deliveries) != 1 || ledger.Deliveries[0].Status != "checking" || remote.posts != 1 {
		t.Fatalf("not durably checking after a lost response: %+v, posts %d", ledger, remote.posts)
	}
	oldTarget := remote.target
	catalog, err := f.s.currentRemoteCatalog()
	if err != nil {
		t.Fatal(err)
	}
	catalog.RemoteRepositories[0].Notifications.PhaseIssue = nil
	saveRecoveryJSON(t, catalog.path, catalog)
	f.restart()
	setNotificationFixture(f.s, remote)
	ledger.Deliveries[0].NextCheck = nil
	if err := f.s.writeNotificationLedger(10, ledger); err != nil {
		t.Fatal(err)
	}
	remote.found = true
	ledger = syncNotification(t, f.s)
	if n := ledger.Deliveries[0]; len(ledger.Deliveries) != 1 || n.Status != "sent" || n.Comment.ID != 731 || n.Target != oldTarget || remote.posts != 1 {
		t.Fatalf("restart or policy change lost original delivery: %+v, posts %d", ledger, remote.posts)
	}
}

func TestProjectNotificationDefinitivePostResponses(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		f, remote := readyNotificationRFC(t, func(*projectNotificationGrant) {})
		remote.postError = github.ErrProjectCommentRejected
		ledger := syncNotification(t, f.s)
		if len(ledger.Deliveries) != 1 {
			t.Fatal("expected one delivery")
		}
		if notice := ledger.Deliveries[0]; notice.Status != "blocked" || notice.Reason != "rejected" || notice.NextCheck != nil {
			t.Fatalf("rejected post did not reach its terminal state: %+v", notice)
		}
		syncNotification(t, f.s)
		if remote.posts != 1 || remote.lookups != 0 {
			t.Fatalf("rejected post was retried or reconciled: %d posts, %d lookups", remote.posts, remote.lookups)
		}
	})
	t.Run("forbidden post does not block a different issue", func(t *testing.T) {
		f, remote := readyNotificationRFC(t, func(*projectNotificationGrant) {})
		remote.postError = errors.Join(github.ErrProjectCommentRejected, github.ErrProjectGitHubDenied)
		first := syncNotification(t, f.s)
		if len(first.Deliveries) != 1 || first.Deliveries[0].Status != "blocked" ||
			first.Deliveries[0].Reason != "access" || first.Deliveries[0].NextCheck != nil {
			t.Fatalf("permission rejection remained unresolved: %+v", first.Deliveries)
		}

		project, _, err := f.s.projectNotificationGrant(10)
		if err != nil {
			t.Fatal(err)
		}
		project.RFC.Version = notificationHash("new RFC decision")
		if err := f.s.saveRemoteProject(project); err != nil {
			t.Fatal(err)
		}
		catalog, err := f.s.currentRemoteCatalog()
		if err != nil {
			t.Fatal(err)
		}
		catalog.RemoteRepositories[0].Notifications.PhaseIssue = &notificationIssueBinding{ID: 1010, Number: 10}
		saveRecoveryJSON(t, catalog.path, catalog)
		remote.target.IssueID, remote.target.Number = 1010, 10
		remote.postError = nil
		remote.comment = github.ProjectNotificationComment{ID: 732, URL: "https://github.com/example/repo10/issues/10#issuecomment-732"}
		ledger := syncNotification(t, f.s)
		if len(ledger.Deliveries) != 2 || ledger.Deliveries[0].Status != "blocked" ||
			ledger.Deliveries[1].Status != "sent" || ledger.Deliveries[1].Target != remote.target ||
			remote.posts != 2 || remote.lookups != 0 {
			t.Fatalf("rejected notification interfered with the new target: %+v, %d posts, %d lookups", ledger.Deliveries, remote.posts, remote.lookups)
		}
	})
	t.Run("rate limited", func(t *testing.T) {
		f, remote := readyNotificationRFC(t, func(*projectNotificationGrant) {})
		remote.postError = &github.ProjectCommentRateLimit{RetryAfter: 2 * time.Minute}
		ledger := syncNotification(t, f.s)
		if len(ledger.Deliveries) != 1 {
			t.Fatal("expected one delivery")
		}
		notice := &ledger.Deliveries[0]
		if notice.Status != "pending" || notice.NextCheck == nil || notice.NextCheck.Sub(notice.UpdatedAt) != 2*time.Minute {
			t.Fatalf("rate limit was not saved with its retry time: %+v", notice)
		}
		f.restart()
		setNotificationFixture(f.s, remote)
		syncNotification(t, f.s)
		if remote.posts != 1 || remote.lookups != 0 {
			t.Fatalf("rate limit was ignored after restart: %d posts, %d lookups", remote.posts, remote.lookups)
		}
		past := time.Now().Add(-time.Second)
		notice.NextCheck = &past
		if err := f.s.writeNotificationLedger(10, ledger); err != nil {
			t.Fatal(err)
		}
		remote.postError = github.ErrProjectCommentRejected
		ledger = syncNotification(t, f.s)
		if remote.posts != 2 || remote.lookups != 0 || ledger.Deliveries[0].Status != "blocked" {
			t.Fatalf("due notification was not retried once: %d posts, %d lookups", remote.posts, remote.lookups)
		}
	})
}

func TestProjectNotificationNeverPostsOldOrResolvedRequests(t *testing.T) {
	t.Run("enabled after request", func(t *testing.T) {
		f, remote := readyNotificationRFC(t, func(grant *projectNotificationGrant) { grant.EnabledAt = time.Now().Add(time.Minute) })
		if ledger := syncNotification(t, f.s); len(ledger.Deliveries) != 0 || remote.posts != 0 {
			t.Fatalf("historical request was notified: %+v", ledger)
		}
	})
	t.Run("decision during preflight", func(t *testing.T) {
		f, remote := readyNotificationRFC(t, func(*projectNotificationGrant) {})
		remote.beforePost = func() {
			p, _, err := f.s.projectNotificationGrant(10)
			if err != nil {
				t.Fatal(err)
			}
			p.RFC.State, p.RFC.Decision = "adopted", &rfcDecision{Actor: "owner", Action: "adopt", At: time.Now()}
			if err := f.s.saveRemoteProject(p); err != nil {
				t.Fatal(err)
			}
		}
		if ledger := syncNotification(t, f.s); len(ledger.Deliveries) != 1 || ledger.Deliveries[0].Status != "canceled" || remote.posts != 0 {
			t.Fatalf("resolved request was notified: %+v", ledger)
		}
	})
}

func TestNotificationOAuthReturnUsesSignedSameOriginRoute(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "fixture-oauth", "token_type": "bearer"})
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 55, "login": "owner"})
		default:
			t.Errorf("unexpected provider request %s", r.URL.Path)
		}
	}))
	defer provider.Close()
	s := &Server{auth: authConfig{Required: true, ClientID: "fixture", ClientSecret: "secret",
		SessionSecret: "test-session-key", RedirectURL: "https://arun.test/auth/callback",
		AuthorizeURL: provider.URL + "/authorize", TokenURL: provider.URL + "/token", UserURL: provider.URL + "/user"}}
	for _, test := range []struct {
		name, returnTo, location string
		expired                  bool
	}{
		{"project", "#projects/beta?request=gate-abc", "/#projects/beta?request=gate-abc", false},
		{"remote", "#repositories/github-10/2?request=rfc-abc", "/#repositories/github-10/2?request=rfc-abc", false},
		{"scheme", "https://elsewhere.test/#projects/beta?request=gate-abc", "/", false},
		{"escape", "#projects/beta?request=gate-abc&request=other", "/", false},
		{"expired return", "#projects/beta?request=gate-abc", "/", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			query := url.Values{"returnTo": {test.returnTo}}
			login := httptest.NewRecorder()
			s.handleAuthLogin(login, httptest.NewRequest(http.MethodGet, "/auth/login?"+query.Encode(), http.NoBody))
			authURL, err := url.Parse(login.Header().Get("Location"))
			if err != nil || login.Code != http.StatusFound {
				t.Fatalf("login: %d %v", login.Code, err)
			}
			nonce := authURL.Query().Get("state")
			cookie := login.Result().Cookies()[0]
			if test.expired {
				expired, err := json.Marshal(oauthLoginState{Nonce: nonce, ExpiresAt: time.Now().Add(time.Minute),
					ReturnTo: test.returnTo, ReturnUntil: time.Now().Add(-time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				cookie = signedCookie(stateCookieName, string(expired), time.Minute, s.auth.SessionSecret)
			}
			callback := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/auth/callback?state="+url.QueryEscape(nonce)+"&code=fixture-code", http.NoBody)
			r.AddCookie(cookie)
			s.handleAuthCallback(callback, r)
			if got := callback.Header().Get("Location"); callback.Code != http.StatusFound || got != test.location {
				t.Fatalf("callback: status %d, location %q, want %q", callback.Code, got, test.location)
			}
			for _, failure := range []struct{ query, status string }{
				{"error=access_denied&error_description=provider-private-detail", "canceled"},
				{"error=server_error&error_description=provider-private-detail", "failed"},
			} {
				recorder := httptest.NewRecorder()
				r.URL.RawQuery = "state=" + url.QueryEscape(nonce) + "&" + failure.query
				s.handleAuthCallback(recorder, r)
				want := "/?signIn=" + failure.status + strings.TrimPrefix(test.location, "/")
				if got := recorder.Header().Get("Location"); recorder.Code != http.StatusFound || got != want {
					t.Fatalf("failure redirect: status %d location %q, want %q", recorder.Code, got, want)
				}
			}
			wrong := httptest.NewRecorder()
			r.URL.RawQuery = "state=bad&code=fixture-code"
			s.handleAuthCallback(wrong, r)
			if wrong.Code != http.StatusBadRequest {
				t.Fatalf("unbound state accepted: %d", wrong.Code)
			}
		})
	}
}
