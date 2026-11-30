// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

// After rebuilding the embedded web assets, run ARUN_PROJECT_BROWSER=automated
// go test -v -count=1 -run '^TestProjectBrowser$' ./internal/server.
// observe and observe-mobile serve separate first-use tasks on loopback for up to 25 minutes.
func TestProjectBrowser(t *testing.T) {
	mode := os.Getenv("ARUN_PROJECT_BROWSER")
	switch mode {
	case "":
		t.Skip("opt-in real-browser fixture")
	case "observe":
		runProjectBrowser(t, true, 1440)
	case "observe-mobile":
		runProjectBrowser(t, true, 390)
	case "automated":
		for _, width := range []int{1440, 390} {
			t.Run(fmt.Sprint(width), func(t *testing.T) { runProjectBrowser(t, false, width) })
		}
	default:
		t.Fatal("ARUN_PROJECT_BROWSER must be automated, observe or observe-mobile")
	}
}

func runProjectBrowser(t *testing.T, observe bool, width int) {
	t.Helper()
	// Preserve the browser installation's environment before recoveryConfig
	// isolates the Go process and its fixture repositories.
	browserEnv := os.Environ()
	root, err := filepath.EvalSymlinks(rdadtest.PrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	catalog := projectCatalog{Directory: filepath.Join(root, "registry"), Registrars: []string{"owner"}}
	if err := os.Mkdir(catalog.Directory, 0o700); err != nil {
		t.Fatal(err)
	}
	names := []string{"Project A", "Project B"}
	if observe {
		names = []string{"小径", "白波", "夕凪"}
		if width == 390 {
			names = []string{"薄明", "小川", "風音"}
		}
		var draw [1]byte
		if _, err := rand.Read(draw[:]); err != nil {
			t.Fatal(err)
		}
		start := int(draw[0]) % len(names)
		names = append(append([]string{}, names[start:]...), names[:start]...)
	}
	var stateA, decisionState string
	for i, name := range names {
		id := string(rune('a' + i))
		if observe {
			id = map[string]string{"小径": "komichi", "白波": "shiranami", "夕凪": "yunagi", "薄明": "hakumei", "小川": "ogawa", "風音": "kazaoto"}[name]
		}
		cfg, grantPath := recoveryConfig(t)
		cfg.StartKey = ""
		cfg.Plan.Phase = id
		wp := &cfg.Plan.Packages[0]
		content := name + "\n"
		wp.Attempts[0].Edits[0].Content = content
		wp.Contract.Conditions[0].SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
		role := []string{"view"}
		if i == 1 {
			decisionState = filepath.Join(cfg.Directory, "controller", "phase.json")
			role = append(role, "decide")
		}
		cfg.Plan.Delegates = []rdad.Delegation{{Actor: "reviewer", WP: recoveryWP, Operations: role, Expires: cfg.Plan.Expires}}
		if i == 0 {
			stateA = filepath.Join(cfg.Directory, "controller", "phase.json")
			cfg.Plan.Delegates = append(cfg.Plan.Delegates, rdad.Delegation{Actor: "reader", WP: recoveryWP, Operations: []string{"view"}, Expires: cfg.Plan.Expires})
			if observe {
				// Keep a real dispatched job waiting for its local fixture result.
				// The mailbox has no broker or external model attached.
				cfg.CodexDirectory = filepath.Join(filepath.Dir(grantPath), "mailbox")
				for _, dir := range []string{cfg.CodexDirectory, filepath.Join(cfg.CodexDirectory, "jobs"), filepath.Join(cfg.CodexDirectory, "results")} {
					if err := os.Mkdir(dir, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				wp.Capabilities = []string{"engine:codex", "worker:local-fixture"}
				reg := codexRegistration{Protocol: 1, Worker: "local-fixture", Engine: "codex", OS: runtime.GOOS, Capabilities: []string{"isolated"}, Expires: cfg.Plan.Expires}
				saveRecoveryJSON(t, filepath.Join(cfg.CodexDirectory, "worker.json"), reg)
			}
		}
		if observe && i == 2 {
			wp.Capabilities = []string{"engine:uninstalled"}
		}
		saveRecoveryJSON(t, grantPath, cfg)
		catalog.Projects = append(catalog.Projects, projectSpec{projectName: projectName{ID: id, Name: name}, Config: grantPath})
	}
	slices.SortFunc(catalog.Projects, func(a, b projectSpec) int { return strings.Compare(a.ID, b.ID) })
	catalogFile := filepath.Join(root, "catalog.json")
	saveRecoveryJSON(t, catalogFile, catalog)
	t.Setenv("ARUN_HOME", filepath.Join(root, "arun"))
	t.Setenv("ARUN_RDAD_CONFIG", "")
	t.Setenv("ARUN_RDAD_PROJECTS", catalogFile)
	t.Setenv("ARUN_AUTH_REQUIRED", "true")
	t.Setenv("ARUN_SESSION_SECRET", randomToken()+randomToken())
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().(*net.TCPAddr)
	origin := "http://" + addr.String()
	if observe && width == 390 {
		// The observer can keep both views open in one browser. Session
		// cookies are scoped to host, irrespective of the listening port.
		origin = fmt.Sprintf("http://localhost:%d", addr.Port)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	entries := projectBrowserLogin(t, origin)
	app := NewServer(addr.Port)
	stopped := make(chan error, 1)
	go func() { stopped <- app.Start() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := app.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/health", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case err := <-stopped:
			t.Fatalf("server startup: %v", err)
		case <-ctx.Done():
			t.Fatal("local server did not start")
		case <-time.After(50 * time.Millisecond):
		}
	}
	fixture, err := json.Marshal(map[string]any{"origin": origin, "entries": entries, "width": width, "stateA": stateA, "observe": observe})
	if err != nil {
		t.Fatal(err)
	}
	// The checked-in browser script receives only synthetic, loopback-scoped
	// accounts for this run. All API requests reach the started Go server.
	cmd := exec.Command("node", "scripts/rdad-project-e2e.mjs")
	cmd.Dir = filepath.Join("..", "..", "web")
	cmd.Env = browserEnv
	cmd.Stdin = bytes.NewReader(fixture)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("browser: %v", err)
	}
	if observe {
		t.Logf("評価中の参加・再入場用リンク（25分間、同じ試験用評価者） %s", entries["participant"])
		t.Logf("同じプロファイルでの再表示 %s", origin)
		timer := time.NewTimer(25 * time.Minute)
		defer timer.Stop()
		poll := time.NewTicker(3 * time.Second)
		defer poll.Stop()
		for {
			select {
			case <-timer.C:
				return
			case err := <-stopped:
				t.Fatalf("observation server stopped: %v", err)
			case <-poll.C:
				data, err := os.ReadFile(decisionState)
				var st rdad.State
				if err != nil || json.Unmarshal(data, &st) != nil {
					continue
				}
				for _, request := range st.Requests {
					if d := request.Decision; d != nil {
						t.Logf("観察用案件の保存済み判断 phase=%s wp=%s actor=%s action=%s at=%s candidate=%s manifest=%s", st.Phase, request.WP, d.Actor, d.Action, d.At.Format(time.RFC3339), request.Target.CandidateSHA, request.Target.ManifestSHA256)
						poll.Stop()
						break
					}
				}
			}
		}
	}
}

// The fixture replaces only the remote OAuth provider. ARUN handles its
// normal state check, token exchange, identity lookup and signed session.
func projectBrowserLogin(t *testing.T, origin string) map[string]string {
	t.Helper()
	mux := http.NewServeMux()
	provider := httptest.NewServer(mux)
	t.Cleanup(provider.Close)
	callback := origin + "/auth/callback"
	secret := randomToken() + randomToken()
	t.Setenv("GITHUB_OAUTH_CLIENT_ID", "browser-fixture")
	t.Setenv("GITHUB_OAUTH_CLIENT_SECRET", secret)
	t.Setenv("GITHUB_OAUTH_SCOPE", "read:user")
	t.Setenv("GITHUB_OAUTH_CALLBACK_URL", callback)
	t.Setenv("GITHUB_OAUTH_AUTHORIZE_URL", provider.URL+"/authorize")
	t.Setenv("GITHUB_OAUTH_TOKEN_URL", provider.URL+"/token")
	t.Setenv("GITHUB_OAUTH_USER_URL", provider.URL+"/user")
	var entries, tickets, codes, tokens sync.Map
	links := map[string]string{}
	for _, actor := range []string{"owner", "reviewer", "reader"} {
		nonce := randomToken() + randomToken()
		entries.Store(nonce, actor)
		links[actor] = provider.URL + "/entry/" + nonce
	}
	// Only the synthetic participant can reenter their timed fixture from
	// the same invitation. Every visit still performs a fresh OAuth exchange.
	participant := randomToken() + randomToken()
	links["participant"] = provider.URL + "/entry/" + participant
	mux.HandleFunc("GET /entry/{nonce}", func(w http.ResponseWriter, r *http.Request) {
		nonce := r.PathValue("nonce")
		actor, ok := entries.LoadAndDelete(nonce)
		if nonce == participant {
			actor, ok = "reviewer", true
		}
		if !ok {
			t.Log("fixture entry rejected: HTTP 404")
			http.NotFound(w, r)
			return
		}
		ticket := randomToken() + randomToken()
		tickets.Store(ticket, actor)
		http.SetCookie(w, &http.Cookie{Name: "project_fixture", Value: ticket, Path: "/authorize", MaxAge: 60, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		http.Redirect(w, r, origin+"/auth/login", http.StatusFound)
	})
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie("project_fixture")
		if err != nil || r.URL.Query().Get("redirect_uri") != callback {
			http.NotFound(w, r)
			return
		}
		actor, ok := tickets.LoadAndDelete(cookie.Value)
		if !ok {
			http.NotFound(w, r)
			return
		}
		code := randomToken() + randomToken()
		codes.Store(code, actor)
		q := url.Values{"code": {code}, "state": {r.URL.Query().Get("state")}}
		http.Redirect(w, r, callback+"?"+q.Encode(), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		var request map[string]string
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&request) != nil || request["client_secret"] != secret {
			http.NotFound(w, r)
			return
		}
		actor, ok := codes.LoadAndDelete(request["code"])
		if !ok {
			http.NotFound(w, r)
			return
		}
		token := randomToken() + randomToken()
		tokens.Store("Bearer "+token, actor)
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": token})
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		actor, ok := tokens.LoadAndDelete(r.Header.Get("Authorization"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"login": actor})
	})
	return links
}
