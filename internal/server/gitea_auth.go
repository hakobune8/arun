// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
)

func secureNonce() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

const giteaScopes = "read:user read:repository read:issue"

// Single-writer sessions are intentionally ephemeral. Restart requires
// reauthentication, including before an outstanding intent can be reconciled.
type giteaClient struct {
	base     url.URL
	http     *http.Client
	mu       sync.Mutex
	pending  map[string]giteaLogin
	sessions map[string]giteaSession
}

type giteaLogin struct {
	verifier string
	expires  time.Time
}

type giteaSession struct {
	key, token string
	user       authUser
}

func (s *Server) configureGitea() error {
	cb := os.Getenv("GITEA_OAUTH_CALLBACK_URL")
	u, err := url.Parse(cb)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || cb != "https://"+u.Host+"/auth/callback" {
		return errors.New("invalid Gitea callback")
	}
	base, err := url.Parse(s.projects.Host.BaseURL)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil {
		return errors.New("invalid Gitea base URL")
	}
	s.auth = authConfig{
		Required:      true,
		ClientID:      os.Getenv("GITEA_OAUTH_CLIENT_ID"),
		ClientSecret:  os.Getenv("GITEA_OAUTH_CLIENT_SECRET"),
		SessionSecret: os.Getenv("ARUN_SESSION_SECRET"),
		RedirectURL:   cb,
		OAuthScope:    giteaScopes,
		AuthorizeURL:  base.String() + "/login/oauth/authorize",
	}
	if !s.auth.oauthConfigured() {
		return errors.New("incomplete Gitea OAuth configuration")
	}
	s.gitea = &giteaClient{
		base:     *base,
		http:     &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		pending:  map[string]giteaLogin{},
		sessions: map[string]giteaSession{},
	}
	return nil
}

func (g *giteaClient) begin(q url.Values, nonce string, expires time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, v := range g.pending {
		if !time.Now().Before(v.expires) {
			delete(g.pending, k)
		}
	}
	if len(g.pending) >= 1024 {
		return false
	}
	verifier := secureNonce()
	g.pending[nonce] = giteaLogin{verifier, expires}
	sum := sha256.Sum256([]byte(verifier))
	q.Set("response_type", "code")
	q.Set("code_challenge_method", "S256")
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
	return true
}

func (g *giteaClient) consume(nonce string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	login := g.pending[nonce]
	delete(g.pending, nonce)
	if !time.Now().Before(login.expires) {
		return ""
	}
	return login.verifier
}

// Callers supply a relative API route, never a destination. OAuth and Issue
// credentials must stay on the configured origin, including its subpath.
type giteaRequest struct {
	route         string
	body          io.Reader
	contentType   string
	authorization string
	status        int
}

func (g *giteaClient) request(ctx context.Context, call giteaRequest, out any) error {
	route, query, _ := strings.Cut(call.route, "?")
	if path.Clean(route) != route || strings.ContainsAny(route, "%#\\") ||
		(!strings.HasPrefix(route, "/api/v1/") && route != "/login/oauth/access_token" && route != "/login/oauth/introspect") {
		return rdad.ErrForbidden
	}
	method := http.MethodGet
	if call.body != nil {
		method = http.MethodPost
	}
	target := g.base
	target.Path += route
	target.RawQuery = query
	req, err := http.NewRequestWithContext(ctx, method, target.String(), call.body)
	if err != nil {
		return err
	}
	if req.URL.Scheme != "https" || req.URL.Host != g.base.Host || req.URL.User != nil || req.URL.Path != g.base.Path+route {
		return rdad.ErrForbidden
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", call.authorization)
	if call.contentType != "" {
		req.Header.Set("Content-Type", call.contentType)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return errors.New("configured Git host unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != call.status {
		return rdad.ErrForbidden
	}
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, out) != nil {
		return errors.New("invalid Git host response")
	}
	return nil
}

func (s *Server) giteaForm(ctx context.Context, endpoint string, form url.Values, out any) error {
	auth := url.QueryEscape(s.auth.ClientID) + ":" + url.QueryEscape(s.auth.ClientSecret)
	return s.gitea.request(ctx, giteaRequest{
		route: "/login/oauth/" + endpoint, body: strings.NewReader(form.Encode()), status: http.StatusOK,
		contentType: "application/x-www-form-urlencoded", authorization: "Basic " + base64.StdEncoding.EncodeToString([]byte(auth)),
	}, out)
}

func (g *giteaClient) get(ctx context.Context, token, route string, out any) error {
	return g.request(ctx, giteaRequest{route: "/api/v1" + route, authorization: "Bearer " + token, status: http.StatusOK}, out)
}

func (s *Server) giteaIdentity(ctx context.Context, token string) (authUser, error) {
	var grant struct {
		Active bool
		Scope  string
	}
	if token == "" || s.giteaForm(ctx, "introspect", url.Values{"token": {token}}, &grant) != nil || !grant.Active {
		return authUser{}, rdad.ErrForbidden
	}
	required := map[string]bool{"read:user": true, "read:repository": true, "read:issue": true}
	for _, scope := range strings.Fields(grant.Scope) {
		if !required[scope] {
			return authUser{}, rdad.ErrForbidden
		}
		delete(required, scope)
	}
	var actor struct {
		ID    int64
		Login string
	}
	if len(required) != 0 || s.gitea.get(ctx, token, "/user", &actor) != nil || actor.ID <= 0 || s.projects.GiteaUsers[strings.ToLower(actor.Login)] != actor.ID {
		return authUser{}, rdad.ErrForbidden
	}
	return authUser{Login: strings.ToLower(actor.Login), GitHubID: actor.ID}, nil
}

func (s *Server) finishGiteaLogin(w http.ResponseWriter, r *http.Request, code, verifier, returnTo string) {
	var reply struct {
		Token    string `json:"access_token"`
		Lifetime int64  `json:"expires_in"`
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {s.auth.RedirectURL}, "code_verifier": {verifier}, "client_id": {s.auth.ClientID}}
	if s.giteaForm(r.Context(), "access_token", form, &reply) != nil || reply.Lifetime <= 0 {
		redirectSignInStatus(w, r, "failed", returnTo)
		return
	}
	user, err := s.giteaIdentity(r.Context(), reply.Token)
	if err != nil {
		redirectSignInStatus(w, r, "failed", returnTo)
		return
	}
	lifetime := time.Duration(min(reply.Lifetime, 86400)) * time.Second
	user.ExpiresAt = time.Now().Add(lifetime)
	key := secureNonce()
	if s.control != nil && s.control.IssueSession(r.Context(), key, user.ExpiresAt) != nil {
		redirectSignInStatus(w, r, "failed", returnTo)
		return
	}
	s.gitea.mu.Lock()
	s.gitea.sessions[user.Login] = giteaSession{key, reply.Token, user}
	s.gitea.mu.Unlock()
	http.SetCookie(w, signedCookie(sessionCookieName, key, lifetime, s.auth.SessionSecret))
	http.Redirect(w, r, "/"+returnTo, http.StatusFound)
}

func (g *giteaClient) session(key string, logout bool) (*authUser, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for login := range g.sessions {
		session := g.sessions[login]
		if !time.Now().Before(session.user.ExpiresAt) {
			delete(g.sessions, login)
			continue
		}
		if session.key == key {
			if logout {
				delete(g.sessions, login)
			}
			return &session.user, nil
		}
	}
	return nil, rdad.ErrForbidden
}
