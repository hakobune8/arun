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
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
// observe and observe-mobile serve separate first-use tasks on loopback for up
// to 25 minutes (use -timeout 30m). ARUN_PROJECT_OBSERVATION_STAGE=proposal
// prepares a fresh pending plan change for a focused follow-up in either mode.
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
	names := []string{"Project A", "Project B", "Proposal", "Restorable", "No recovery agent", "Owner decision", "Declined proposal"}
	if observe {
		names = []string{"朝市", "並木", "川岸", "港町"}
		if width == 390 {
			names = []string{"高原", "夏木", "松風", "水辺"}
		}
		var draw [1]byte
		if _, err := rand.Read(draw[:]); err != nil {
			t.Fatal(err)
		}
		start := int(draw[0]) % len(names)
		names = append(append([]string{}, names[start:]...), names[:start]...)
	}
	proposalTrial := observe && os.Getenv("ARUN_PROJECT_OBSERVATION_STAGE") == "proposal"
	executionTrial := observe && os.Getenv("ARUN_PROJECT_OBSERVATION_STAGE") == "execution"
	var stateA string
	var states []string
	recoveries := make(map[string]browserRecoveryTarget)
	control := filepath.Join(root, "browser-control")
	if err := os.Mkdir(control, 0o700); err != nil {
		t.Fatal(err)
	}
	for i, name := range names {
		if (proposalTrial || executionTrial) && i != 2 {
			continue
		}
		id := string(rune('a' + i))
		if executionTrial {
			id, name = "namiki-execution", "並木［Linux 再開試験］"
			if width == 390 {
				id, name = "matsukaze-execution", "松風［Linux 再開試験］"
			}
		} else if proposalTrial {
			id, name = "namiki-review", "並木（再評価）"
		} else if observe {
			id = map[string]string{"朝市": "asaichi", "並木": "namiki", "川岸": "kawagishi", "港町": "minato", "高原": "kogen", "夏木": "natsuki", "松風": "matsukaze", "水辺": "mizube"}[name]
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
			role = append(role, "decide")
			if !observe {
				addBrowserReviewAssets(t, cfg.Repository, wp)
			}
		}
		cfg.Plan.Delegates = []rdad.Delegation{{Actor: "reviewer", WP: recoveryWP, Operations: role, Expires: cfg.Plan.Expires}}
		if !observe && i == 2 {
			cfg.Plan.Delegates = append(cfg.Plan.Delegates, rdad.Delegation{Actor: "judge", WP: recoveryWP, Operations: []string{"view", "decide"}, Expires: cfg.Plan.Expires})
		}
		if i == 0 {
			stateA = filepath.Join(cfg.Directory, "controller", "phase.json")
			cfg.Plan.Delegates = append(cfg.Plan.Delegates, rdad.Delegation{Actor: "reader", WP: recoveryWP, Operations: []string{"view"}, Expires: cfg.Plan.Expires})
			if observe {
				browserBuildMailbox(t, &cfg, grantPath, true)
			}
		}
		if i == 2 || i == 4 || i == 6 {
			wp.Capabilities = []string{"engine:uninstalled"}
		}
		if i == 3 {
			browserBuildMailbox(t, &cfg, grantPath, false)
			startBrowserBuildWorker(t, &cfg, grantPath)
		}
		if i == 2 || i == 3 || i == 6 {
			outcome := "proposal"
			if i == 3 {
				outcome = "recheck"
			}
			destination := ""
			if i == 2 && os.Getenv("ARUN_PROJECT_VERIFIER_PUBLIC_KEY") != "" {
				destination = "registered-native"
			}
			target := startBrowserRecoveryAgent(t, &cfg, grantPath, id, outcome, destination, observe)
			if i == 2 {
				target.Revision = startBrowserPlanRevisionWorker(t, &cfg, grantPath, &target, observe)
				if executionTrial && target.Revision == nil {
					t.Fatal("execution observation requires a registered Linux Native and independent verifier")
				}
			}
			recoveries[id] = target
		}
		states = append(states, filepath.Join(cfg.Directory, "controller", "phase.json"))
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
	participantActor := "reviewer"
	if observe {
		participantActor = "owner"
	}
	entries := projectBrowserLogin(t, origin, participantActor)
	app := NewServer(addr.Port)
	stopped := make(chan error, 1)
	go func(s *Server) { stopped <- s.Start() }(app)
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
	fixture, err := json.Marshal(map[string]any{"origin": origin, "entries": entries, "width": width, "stateA": stateA, "observe": observe, "proposalTrial": proposalTrial, "executionTrial": executionTrial, "recoveryTargets": recoveries, "control": control})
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
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	restarts := 0
waitBrowser:
	for {
		select {
		case err = <-done:
			break waitBrowser
		case <-ticker.C:
			marker := filepath.Join(control, fmt.Sprintf("restart-%d", restarts+1))
			if _, statErr := os.Stat(marker); statErr != nil {
				continue
			}
			shutdown, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
			stopErr := app.Shutdown(shutdown)
			cancelShutdown()
			if stopErr != nil {
				t.Fatal(stopErr)
			}
			if serveErr := <-stopped; serveErr != http.ErrServerClosed {
				t.Fatal(serveErr)
			}
			app = NewServer(addr.Port)
			go func(s *Server) { stopped <- s.Start() }(app)
			restarts++
			if err := os.WriteFile(marker+".done", []byte("reopened"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err != nil {
		t.Fatalf("browser: %v", err)
	}
	if observe {
		if executionTrial {
			t.Log("Linux の再開試験用に案件を新規登録し、実行承認待ちまでを準備しました。具体的な改訂計画は未承認です。")
		}
		if proposalTrial {
			t.Log("独立した再評価用ストアに変更案を用意済み。登録・再開依頼・AIの回答は試料の準備操作です。")
		}
		t.Logf("評価中の参加・再入場用リンク（25分間、同じ試験用評価者） %s", entries["participant"])
		t.Logf("同じプロファイルでの再表示 %s", origin)
		timer := time.NewTimer(25 * time.Minute)
		defer timer.Stop()
		poll := time.NewTicker(time.Second)
		defer poll.Stop()
		seen := map[string]string{}
		for {
			select {
			case <-timer.C:
				return
			case err := <-stopped:
				t.Fatalf("observation server stopped: %v", err)
			case <-poll.C:
				for _, path := range states {
					logBrowserObservation(t, path, seen)
				}
			}
		}
	}
}

func addBrowserReviewAssets(t *testing.T, repo string, wp *rdad.Package) {
	t.Helper()
	const pngPath = "contact-sheet.png"
	const svgPath = "diagram.svg"
	demo := image.NewRGBA(image.Rect(0, 0, 320, 200))
	draw.Draw(demo, demo.Bounds(), &image.Uniform{C: color.RGBA{R: 15, G: 24, B: 35, A: 255}}, image.Point{}, draw.Src)
	for _, rect := range []image.Rectangle{image.Rect(14, 18, 306, 42), image.Rect(14, 52, 148, 186), image.Rect(160, 52, 306, 186)} {
		draw.Draw(demo, rect, &image.Uniform{C: color.RGBA{R: 40, G: 108, B: 145, A: 255}}, image.Point{}, draw.Src)
	}
	var raster bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&raster, demo); err != nil {
		t.Fatal(err)
	}
	vector := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10"/></svg>`)
	for _, asset := range []struct {
		path string
		data []byte
	}{{pngPath, raster.Bytes()}, {svgPath, vector}} {
		if err := os.WriteFile(filepath.Join(repo, asset.path), asset.data, 0o600); err != nil {
			t.Fatal(err)
		}
		condition := wp.Contract.Conditions[0]
		condition.ID = asset.path
		condition.Path = asset.path
		condition.SHA256 = fmt.Sprintf("%x", sha256.Sum256(asset.data))
		wp.Contract.Conditions = append(wp.Contract.Conditions, condition)
	}
	selfGit(t, repo, "add", "--", pngPath, svgPath)
	selfGit(t, repo, "commit", "-qm", "Version verified review images")
	wp.BaseSHA = selfGit(t, repo, "rev-parse", "HEAD")
}

// The fixture replaces only the remote OAuth provider. ARUN handles its
// normal state check, token exchange, identity lookup and signed session.
func projectBrowserLogin(t *testing.T, origin, participantActor string) map[string]string {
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
	for _, actor := range []string{"owner", "reviewer", "reader", "judge"} {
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
			actor, ok = participantActor, true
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
