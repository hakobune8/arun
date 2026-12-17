// Copyright 2026 ARUN Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	sessionCookieName = "arun_session"
	stateCookieName   = "arun_oauth_state"
)

type authConfig struct {
	Required      bool
	ClientID      string
	ClientSecret  string
	RedirectURL   string
	SessionSecret string
	OAuthScope    string
	AuthorizeURL  string
	TokenURL      string
	DeviceCodeURL string
	UserURL       string
	AdminUsers    map[string]bool
}

type authUser struct {
	GitHubID    int64     `json:"githubId,omitempty"`
	Login       string    `json:"login"`
	Name        string    `json:"name,omitempty"`
	AvatarURL   string    `json:"avatarUrl,omitempty"`
	HTMLURL     string    `json:"htmlUrl,omitempty"`
	AccessToken string    `json:"accessToken,omitempty"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

type sessionResponse struct {
	Provider            string    `json:"provider,omitempty"`
	RDADProjectsEnabled bool      `json:"rdadProjectsEnabled,omitempty"`
	RDADEnabled         bool      `json:"rdadEnabled,omitempty"`
	AuthRequired        bool      `json:"authRequired"`
	Authenticated       bool      `json:"authenticated"`
	User                *authUser `json:"user,omitempty"`
	LoginURL            string    `json:"loginUrl,omitempty"`
	LogoutURL           string    `json:"logoutUrl,omitempty"`
}

type githubTokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Scope       string `json:"scope"`
	Error       string `json:"error"`
	Description string `json:"error_description"`
}

type githubDeviceCodeResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
	Error                   string `json:"error"`
	Description             string `json:"error_description"`
}

type authDeviceStartResponse struct {
	DeviceCode              string `json:"deviceCode"`
	UserCode                string `json:"userCode"`
	VerificationURI         string `json:"verificationUri"`
	VerificationURIComplete string `json:"verificationUriComplete,omitempty"`
	ExpiresIn               int    `json:"expiresIn"`
	Interval                int    `json:"interval"`
	Scope                   string `json:"scope"`
}

type authDevicePollRequest struct {
	DeviceCode string `json:"deviceCode"`
}

type authDevicePollResponse struct {
	Status   string    `json:"status"`
	Message  string    `json:"message,omitempty"`
	Interval int       `json:"interval,omitempty"`
	Scope    string    `json:"scope,omitempty"`
	User     *authUser `json:"user,omitempty"`
}

type githubUserResponse struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
	HTMLURL   string `json:"html_url"`
}

func loadAuthConfig() authConfig {
	cfg := authConfig{
		ClientID:      strings.TrimSpace(os.Getenv("GITHUB_OAUTH_CLIENT_ID")),
		ClientSecret:  os.Getenv("GITHUB_OAUTH_CLIENT_SECRET"),
		RedirectURL:   strings.TrimSpace(os.Getenv("GITHUB_OAUTH_CALLBACK_URL")),
		SessionSecret: os.Getenv("ARUN_SESSION_SECRET"),
		OAuthScope:    envOrDefault("GITHUB_OAUTH_SCOPE", "read:user"),
		AuthorizeURL:  envOrDefault("GITHUB_OAUTH_AUTHORIZE_URL", "https://github.com/login/oauth/authorize"),
		TokenURL:      envOrDefault("GITHUB_OAUTH_TOKEN_URL", "https://github.com/login/oauth/access_token"),
		DeviceCodeURL: envOrDefault("GITHUB_OAUTH_DEVICE_CODE_URL", "https://github.com/login/device/code"),
		UserURL:       envOrDefault("GITHUB_OAUTH_USER_URL", "https://api.github.com/user"),
		AdminUsers:    parseAdminUsers(os.Getenv("ARUN_ADMIN_USERS")),
	}
	cfg.Required = strings.EqualFold(os.Getenv("ARUN_AUTH_REQUIRED"), "true") || (cfg.ClientID != "" && cfg.ClientSecret != "")
	if cfg.SessionSecret == "" {
		cfg.SessionSecret = os.Getenv("GITHUB_OAUTH_CLIENT_SECRET")
	}
	return cfg
}

func (c *authConfig) enabled() bool {
	return c.Required
}

func (c *authConfig) oauthConfigured() bool {
	return c.ClientID != "" && c.ClientSecret != "" && c.RedirectURL != "" && c.SessionSecret != ""
}

func (c *authConfig) deviceFlowConfigured() bool {
	return c.ClientID != "" && c.DeviceCodeURL != "" && c.TokenURL != "" && c.UserURL != "" && c.SessionSecret != ""
}

func parseAdminUsers(raw string) map[string]bool {
	users := map[string]bool{}
	for _, item := range strings.Split(raw, ",") {
		login := strings.ToLower(strings.TrimSpace(item))
		if login != "" {
			users[login] = true
		}
	}
	return users
}

func (c *authConfig) userCanAutomate(user *authUser) bool {
	if !c.enabled() {
		return true
	}
	if user == nil || user.Login == "" {
		return false
	}
	if len(c.AdminUsers) == 0 {
		return true
	}
	return c.AdminUsers[strings.ToLower(user.Login)]
}

func (s *Server) requireAutomationPermission(w http.ResponseWriter, r *http.Request, user *authUser, action, target, repo, runID string) bool {
	actor := "anonymous"
	if user != nil && user.Login != "" {
		actor = user.Login
	}
	if s.auth.userCanAutomate(user) {
		_ = appendAuditEvent(&auditEvent{ //nolint:errcheck // best-effort audit
			Actor:   actor,
			Action:  action,
			Target:  target,
			Repo:    repo,
			RunID:   runID,
			Outcome: auditOutcomeAllowed,
		})
		return true
	}
	_ = appendAuditEvent(&auditEvent{ //nolint:errcheck // best-effort audit
		Actor:   actor,
		Action:  action,
		Target:  target,
		Repo:    repo,
		RunID:   runID,
		Outcome: auditOutcomeDenied,
		Message: "permission denied",
	})
	w.Header().Set("Content-Type", "application/json")
	http.Error(w, "permission denied", http.StatusForbidden)
	return false
}

func (s *Server) handleAuthSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	user, _ := s.userFromRequest(r)
	provider := "github"
	if s.isGitea() {
		provider = "gitea"
	}
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(sessionResponse{
		Provider:            provider,
		RDADEnabled:         s.rdadPath != "" || s.rdadProjectsPath != "",
		RDADProjectsEnabled: s.rdadProjectsPath != "",
		AuthRequired:        s.auth.enabled(),
		Authenticated:       user != nil,
		User:                publicAuthUser(user),
		LoginURL:            "/auth/login",
		LogoutURL:           "/auth/logout",
	}) //nolint:errcheck // best-effort response
}

func publicAuthUser(user *authUser) *authUser {
	if user == nil {
		return nil
	}
	return &authUser{
		Login:     user.Login,
		Name:      user.Name,
		AvatarURL: user.AvatarURL,
		HTMLURL:   user.HTMLURL,
		ExpiresAt: user.ExpiresAt,
	}
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if !s.auth.enabled() {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !s.auth.oauthConfigured() {
		http.Error(w, "GitHub OAuth is not configured", http.StatusServiceUnavailable)
		return
	}

	const loginLifetime = 10 * time.Minute
	now := time.Now().UTC()
	state := oauthLoginState{Nonce: secureNonce(), ExpiresAt: now.Add(loginLifetime)}
	if redirect := s.projectReturnFragment(r.URL.Query().Get("returnTo")); redirect != "" {
		state.ReturnTo = redirect
		state.ReturnUntil = now.Add(5 * time.Minute)
	}
	stateJSON, err := json.Marshal(state)
	if err != nil {
		http.Error(w, "create OAuth state", http.StatusInternalServerError)
		return
	}
	if s.control != nil && s.control.BeginLogin(r.Context(), state.Nonce, state.ExpiresAt) != nil {
		http.Error(w, "login unavailable", http.StatusServiceUnavailable)
		return
	}
	http.SetCookie(w, signedCookie(stateCookieName, string(stateJSON), loginLifetime, s.auth.SessionSecret))
	u, err := url.Parse(s.auth.AuthorizeURL)
	if err != nil {
		http.Error(w, "invalid authorize URL", http.StatusInternalServerError)
		return
	}
	q := u.Query()
	q.Set("client_id", s.auth.ClientID)
	q.Set("redirect_uri", s.auth.RedirectURL)
	q.Set("scope", s.auth.OAuthScope)
	q.Set("state", state.Nonce)
	if s.isGitea() && !s.gitea.begin(q, state.Nonce, state.ExpiresAt) {
		http.Error(w, "login busy", http.StatusServiceUnavailable)
		return
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (s *Server) handleAuthDeviceStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.auth.enabled() {
		http.Error(w, "authentication is not required", http.StatusBadRequest)
		return
	}
	if !s.auth.deviceFlowConfigured() {
		slog.Info("authentication", "actor", "anonymous", "action", "auth.device.start", "outcome", auditOutcomeDenied)
		http.Error(w, "GitHub OAuth device flow is not configured", http.StatusServiceUnavailable)
		return
	}
	device, err := s.requestGitHubDeviceCode(r.Context())
	if err != nil {
		slog.Info("authentication", "actor", "anonymous", "action", "auth.device.start", "outcome", auditOutcomeFailure)
		http.Error(w, "request GitHub device code: "+err.Error(), http.StatusBadGateway)
		return
	}
	interval := device.Interval
	if interval <= 0 {
		interval = 5
	}
	_ = json.NewEncoder(w).Encode(authDeviceStartResponse{
		DeviceCode:              device.DeviceCode,
		UserCode:                device.UserCode,
		VerificationURI:         device.VerificationURI,
		VerificationURIComplete: device.VerificationURIComplete,
		ExpiresIn:               device.ExpiresIn,
		Interval:                interval,
		Scope:                   s.auth.OAuthScope,
	}) //nolint:errcheck // best-effort response
	slog.Info("authentication", "actor", "anonymous", "action", "auth.device.start", "outcome", auditOutcomeSuccess)
}

func (s *Server) handleAuthDevicePoll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.auth.enabled() {
		http.Error(w, "authentication is not required", http.StatusBadRequest)
		return
	}
	if !s.auth.deviceFlowConfigured() {
		http.Error(w, "GitHub OAuth device flow is not configured", http.StatusServiceUnavailable)
		return
	}
	var req authDevicePollRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	token, pending, interval, err := s.exchangeGitHubDeviceCode(r.Context(), strings.TrimSpace(req.DeviceCode))
	if pending {
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(authDevicePollResponse{Status: "pending", Message: err.Error(), Interval: interval}) //nolint:errcheck // best-effort response
		return
	}
	if err != nil {
		slog.Info("authentication", "actor", "anonymous", "action", "auth.device.poll", "outcome", auditOutcomeFailure)
		http.Error(w, "exchange GitHub device code: "+err.Error(), http.StatusBadGateway)
		return
	}
	user, err := s.fetchGitHubUser(r.Context(), token)
	if err != nil {
		slog.Info("authentication", "actor", "anonymous", "action", "auth.device.poll", "outcome", auditOutcomeFailure)
		http.Error(w, "fetch GitHub user: "+err.Error(), http.StatusBadGateway)
		return
	}
	user.ExpiresAt = time.Now().UTC().Add(24 * time.Hour)
	session, err := json.Marshal(user)
	if err != nil {
		http.Error(w, "create session", http.StatusInternalServerError)
		return
	}
	if s.control != nil && s.control.IssueSession(r.Context(), string(session), user.ExpiresAt) != nil {
		http.Error(w, "session unavailable", http.StatusServiceUnavailable)
		return
	}
	http.SetCookie(w, signedCookie(sessionCookieName, string(session), 24*time.Hour, s.auth.SessionSecret))
	_ = json.NewEncoder(w).Encode(authDevicePollResponse{
		Status: "authenticated",
		Scope:  s.auth.OAuthScope,
		User:   publicAuthUser(user),
	}) //nolint:errcheck // best-effort response
	slog.Info("authentication", "actor", user.Login, "action", "auth.device.poll", "outcome", auditOutcomeSuccess)
}

// The status and return fragment are produced locally. Provider error details
// are excluded from the URL and from the unauthenticated screen.
func redirectSignInStatus(w http.ResponseWriter, r *http.Request, status, returnTo string) {
	http.SetCookie(w, expiredCookie(stateCookieName))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/?signIn="+status+returnTo, http.StatusFound)
}

func (s *Server) handleAuthCallback(w http.ResponseWriter, r *http.Request) {
	if !s.auth.oauthConfigured() {
		http.Error(w, "GitHub OAuth is not configured", http.StatusServiceUnavailable)
		return
	}
	state := r.URL.Query().Get("state")
	code := r.URL.Query().Get("code")
	expected, err := s.readSignedCookie(r, stateCookieName)
	var login oauthLoginState
	now := time.Now().UTC()
	if err != nil || state == "" || json.Unmarshal([]byte(expected), &login) != nil ||
		!hmac.Equal([]byte(state), []byte(login.Nonce)) || !now.Before(login.ExpiresAt) {
		http.Error(w, "invalid OAuth state", http.StatusBadRequest)
		return
	}
	returnTo := ""
	if now.Before(login.ReturnUntil) {
		returnTo = s.projectReturnFragment(login.ReturnTo)
	}
	if s.control != nil && s.control.ConsumeLogin(r.Context(), state) != nil {
		http.Error(w, "invalid OAuth state", http.StatusBadRequest)
		return
	}
	var verifier string
	if s.isGitea() {
		http.SetCookie(w, expiredCookie(stateCookieName))
		verifier = s.gitea.consume(state)
		if "https://"+r.Host+r.URL.Path != s.auth.RedirectURL {
			http.Error(w, "invalid OAuth callback", http.StatusBadRequest)
			return
		}
		if verifier == "" {
			http.Error(w, "expired OAuth state", http.StatusBadRequest)
			return
		}
	}
	if code == "" || (s.isGitea() && r.URL.Query().Get("error") != "") {
		status := "failed"
		if r.URL.Query().Get("error") == "access_denied" {
			status = "canceled"
		}
		redirectSignInStatus(w, r, status, returnTo)
		return
	}

	if s.isGitea() {
		s.finishGiteaLogin(w, r, code, verifier, returnTo)
		return
	}
	token, err := s.exchangeGitHubCode(r.Context(), code)
	if err != nil {
		redirectSignInStatus(w, r, "failed", returnTo)
		return
	}
	user, err := s.fetchGitHubUser(r.Context(), token)
	if err != nil {
		redirectSignInStatus(w, r, "failed", returnTo)
		return
	}
	user.ExpiresAt = time.Now().UTC().Add(24 * time.Hour)
	session, err := json.Marshal(user)
	if err != nil {
		http.Error(w, "create session", http.StatusInternalServerError)
		return
	}
	if s.control != nil && s.control.IssueSession(r.Context(), string(session), user.ExpiresAt) != nil {
		http.Error(w, "session unavailable", http.StatusServiceUnavailable)
		return
	}
	http.SetCookie(w, signedCookie(sessionCookieName, string(session), 24*time.Hour, s.auth.SessionSecret))
	http.SetCookie(w, expiredCookie(stateCookieName))
	http.Redirect(w, r, "/"+returnTo, http.StatusFound)
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	user, _ := s.userFromRequest(r)
	if s.control != nil {
		if key, err := s.readSignedCookie(r, sessionCookieName); err == nil && s.control.CheckSession(r.Context(), key, true) != nil {
			http.Error(w, "session revocation unconfirmed", http.StatusServiceUnavailable)
			return
		}
	}
	if s.isGitea() {
		if key, err := s.readSignedCookie(r, sessionCookieName); err == nil {
			_, _ = s.gitea.session(key, true)
		}
	}
	http.SetCookie(w, expiredCookie(sessionCookieName))
	slog.Info("authentication", "actor", actorLogin(user), "action", "auth.logout", "outcome", auditOutcomeSuccess)
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request) (*authUser, bool) {
	if !s.auth.enabled() {
		return nil, true
	}
	user, err := s.userFromRequest(r)
	if err != nil || user == nil {
		w.Header().Set("Content-Type", "application/json")
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return nil, false
	}
	return user, true
}

func (s *Server) userFromRequest(r *http.Request) (*authUser, error) {
	if !s.auth.enabled() {
		return nil, nil
	}
	raw, err := s.readSignedCookie(r, sessionCookieName)
	if err != nil {
		return nil, err
	}
	if s.control != nil {
		if err := s.control.CheckSession(r.Context(), raw, false); err != nil {
			return nil, err
		}
	}
	if s.isGitea() {
		user, err := s.gitea.session(raw, false)
		if err != nil {
			return nil, err
		}
		s.gitea.mu.Lock()
		session := s.gitea.sessions[user.Login]
		s.gitea.mu.Unlock()
		actor, err := s.giteaIdentity(r.Context(), session.token)
		if err != nil || session.key != raw || user.GitHubID != actor.GitHubID || user.Login != actor.Login {
			return nil, fmt.Errorf("invalid Gitea session")
		}
		return user, nil
	}
	var user authUser
	if err := json.Unmarshal([]byte(raw), &user); err != nil {
		return nil, err
	}
	if user.Login == "" || time.Now().UTC().After(user.ExpiresAt) {
		return nil, fmt.Errorf("expired session")
	}
	return &user, nil
}

func (s *Server) exchangeGitHubCode(ctx context.Context, code string) (string, error) {
	payload := map[string]string{
		"client_id":     s.auth.ClientID,
		"client_secret": s.auth.ClientSecret,
		"code":          code,
		"redirect_uri":  s.auth.RedirectURL,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.auth.TokenURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var token githubTokenResponse
	if err := json.Unmarshal(data, &token); err != nil {
		return "", err
	}
	if token.Error != "" {
		return "", fmt.Errorf("%s: %s", token.Error, token.Description)
	}
	if token.AccessToken == "" {
		return "", fmt.Errorf("missing access token")
	}
	slog.Info("GitHub OAuth token exchanged", "scope", token.Scope, "token_type", token.TokenType)
	return token.AccessToken, nil
}

func (s *Server) requestGitHubDeviceCode(ctx context.Context) (*githubDeviceCodeResponse, error) {
	form := url.Values{}
	form.Set("client_id", s.auth.ClientID)
	form.Set("scope", s.auth.OAuthScope)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.auth.DeviceCodeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var device githubDeviceCodeResponse
	if err := json.Unmarshal(data, &device); err != nil {
		return nil, err
	}
	if device.Error != "" {
		return nil, fmt.Errorf("%s: %s", device.Error, device.Description)
	}
	if device.DeviceCode == "" || device.UserCode == "" || device.VerificationURI == "" {
		return nil, fmt.Errorf("device code response missing required fields")
	}
	return &device, nil
}

func (s *Server) exchangeGitHubDeviceCode(ctx context.Context, deviceCode string) (token string, pending bool, interval int, err error) {
	if deviceCode == "" {
		return "", false, 0, fmt.Errorf("missing device code")
	}
	form := url.Values{}
	form.Set("client_id", s.auth.ClientID)
	form.Set("device_code", deviceCode)
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.auth.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", false, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", false, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", false, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return "", false, 0, fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var parsed githubTokenResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "", false, 0, err
	}
	switch parsed.Error {
	case "":
	case "authorization_pending":
		return "", true, 0, fmt.Errorf("authorization pending")
	case "slow_down":
		return "", true, 5, fmt.Errorf("slow down")
	default:
		return "", false, 0, fmt.Errorf("%s: %s", parsed.Error, parsed.Description)
	}
	if parsed.AccessToken == "" {
		return "", false, 0, fmt.Errorf("missing access token")
	}
	slog.Info("GitHub OAuth device token exchanged", "scope", parsed.Scope, "token_type", parsed.TokenType)
	return parsed.AccessToken, false, 0, nil
}

func (s *Server) fetchGitHubUser(ctx context.Context, token string) (*authUser, error) {
	data, status, err := fetchGitHubUserData(ctx, s.auth.UserURL, token, "Bearer")
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized {
		data, status, err = fetchGitHubUserData(ctx, s.auth.UserURL, token, "token")
		if err != nil {
			return nil, err
		}
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("status %d: %s", status, strings.TrimSpace(string(data)))
	}
	var ghUser githubUserResponse
	if err := json.Unmarshal(data, &ghUser); err != nil {
		return nil, err
	}
	if ghUser.Login == "" {
		return nil, fmt.Errorf("missing login")
	}
	return &authUser{
		Login:     ghUser.Login,
		GitHubID:  ghUser.ID,
		Name:      ghUser.Name,
		AvatarURL: ghUser.AvatarURL,
		HTMLURL:   ghUser.HTMLURL,
	}, nil
}

func fetchGitHubUserData(ctx context.Context, userURL, token, scheme string) (data []byte, status int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userURL, http.NoBody)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", scheme+" "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err = io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, err
	}
	return data, resp.StatusCode, nil
}

func signedCookie(name, value string, maxAge time.Duration, secret string) *http.Cookie {
	encoded := base64.RawURLEncoding.EncodeToString([]byte(value))
	sig := signCookieValue(encoded, secret)
	return &http.Cookie{
		Name:     name,
		Value:    encoded + "." + sig,
		Path:     "/",
		MaxAge:   int(maxAge.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   true,
	}
}

func expiredCookie(name string) *http.Cookie {
	return &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: true}
}

func (s *Server) readSignedCookie(r *http.Request, name string) (string, error) {
	cookie, err := r.Cookie(name)
	if err != nil {
		return "", err
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid cookie")
	}
	expected := signCookieValue(parts[0], s.auth.SessionSecret)
	if !hmac.Equal([]byte(parts[1]), []byte(expected)) {
		return "", fmt.Errorf("invalid cookie signature")
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func signCookieValue(value, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(value))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func randomToken() string {
	return strings.TrimPrefix(generateID(), "run-")
}

func envOrDefault(key, fallback string) string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	return value
}
