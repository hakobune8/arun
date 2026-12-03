// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestRDADWebTLSRequiresCompleteConfiguration(t *testing.T) {
	t.Setenv("ARUN_RDAD_LISTEN_HOST", "127.0.0.1")
	t.Setenv("ARUN_TLS_CERT_FILE", filepath.Join(t.TempDir(), "missing.crt"))
	t.Setenv("ARUN_TLS_KEY_FILE", filepath.Join(t.TempDir(), "missing.key"))
	t.Setenv("ARUN_AUTH_REQUIRED", "true")
	t.Setenv("ARUN_SESSION_SECRET", "fixture-session-secret")
	t.Setenv("ARUN_PUBLIC_URL", "https://arun.example")
	t.Setenv("GITHUB_OAUTH_CLIENT_ID", "fixture")
	t.Setenv("GITHUB_OAUTH_CLIENT_SECRET", "fixture-secret")
	t.Setenv("GITHUB_OAUTH_CALLBACK_URL", "https://arun.example/auth/callback")
	t.Setenv("ARUN_RDAD_CONFIG", "")
	t.Setenv("ARUN_RDAD_PROJECTS", "")
	for _, tc := range []struct{ key, value, want string }{
		{"ARUN_RDAD_LISTEN_HOST", "", "bind IP"},
		{"ARUN_TLS_KEY_FILE", "", "ARUN_TLS_KEY_FILE"},
		{"ARUN_AUTH_REQUIRED", "false", "ARUN_AUTH_REQUIRED"},
		{"ARUN_SESSION_SECRET", "", "ARUN_SESSION_SECRET"},
		{"GITHUB_OAUTH_CLIENT_ID", "", "GitHub OAuth"},
		{"ARUN_PUBLIC_URL", "http://arun.example", "HTTPS origin"},
		{"ARUN_PUBLIC_URL", "https://name@arun.example", "HTTPS origin"},
		{"GITHUB_OAUTH_CALLBACK_URL", "https://elsewhere.example/auth/callback", "GITHUB_OAUTH_CALLBACK_URL"},
		{"ARUN_RDAD_LISTEN_HOST", "127.0.0.1", "load Web TLS certificate"},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			err := NewServer(0).Start()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("startup error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRDADWebTLSDefaultPort(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://arun.example/api/rdad/projects", http.NoBody)
	req.Header.Set("Origin", "https://arun.example:443")
	result := httptest.NewRecorder()
	publicWebHandler("arun.example:443", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(result, req)
	if result.Code != http.StatusNoContent {
		t.Fatalf("default HTTPS port rejected: %d", result.Code)
	}
}

func TestRDADWebTLSProjectRegistration(t *testing.T) {
	root, err := filepath.EvalSymlinks(rdadtest.PrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg, cfgPath := recoveryConfig(t)
	cfg.StartKey = ""
	saveRecoveryJSON(t, cfgPath, &cfg)
	catalog := projectCatalog{Directory: filepath.Join(root, "registry"), Registrars: []string{"owner"},
		Projects: []projectSpec{{projectName: projectName{ID: "tls", Name: "TLS project"}, Config: cfgPath}}}
	if err := os.Mkdir(catalog.Directory, 0o700); err != nil {
		t.Fatal(err)
	}
	catalogPath := filepath.Join(root, "catalog.json")
	saveRecoveryJSON(t, catalogPath, &catalog)
	t.Setenv("ARUN_RDAD_CONFIG", "")
	t.Setenv("ARUN_RDAD_PROJECTS", catalogPath)
	t.Setenv("ARUN_RDAD_LISTEN_HOST", "127.0.0.1")
	t.Setenv("ARUN_AUTH_REQUIRED", "true")
	t.Setenv("ARUN_SESSION_SECRET", "local-web-tls-test")

	// Use the standard library's loopback certificate and its matching trust
	// pool. The service under test loads the certificate from mounted files.
	issuer := httptest.NewTLSServer(nil)
	t.Cleanup(issuer.Close)
	pair := issuer.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath := filepath.Join(root, "tls.crt"), filepath.Join(root, "tls.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARUN_TLS_CERT_FILE", certPath)
	t.Setenv("ARUN_TLS_KEY_FILE", keyPath)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().(*net.TCPAddr)
	origin := "https://" + addr.String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARUN_PUBLIC_URL", origin)
	login := projectBrowserLogin(t, origin, "owner")
	client := issuer.Client()
	client.Jar, err = cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}

	start := func() func() {
		t.Helper()
		s := NewServer(addr.Port)
		done := make(chan struct{})
		var startErr error
		go func() { defer close(done); startErr = s.Start() }()
		stop := sync.OnceFunc(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := s.Shutdown(ctx); err != nil {
				t.Error(err)
			}
			select {
			case <-done:
				if !errors.Is(startErr, http.ErrServerClosed) {
					t.Errorf("unexpected server exit: %v", startErr)
				}
			case <-ctx.Done():
				t.Error("Web TLS shutdown timed out")
			}
		})
		t.Cleanup(stop)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case <-done:
				t.Fatalf("Web TLS startup: %v", startErr)
			default:
			}
			resp, err := client.Get(origin + "/api/health")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK && resp.TLS != nil {
					return stop
				}
				t.Fatalf("TLS health status = %d", resp.StatusCode)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("Web TLS listener did not become ready")
		return nil
	}
	stop := start()
	resp, err := client.Get(login["owner"])
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.TLS == nil || resp.Request.URL.String() != origin+"/" {
		t.Fatalf("OAuth login did not return to the expected TLS origin: %d", resp.StatusCode)
	}
	register := func(host, requestOrigin string, want int) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, origin+"/api/rdad/projects", strings.NewReader(`{"id":"tls"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", requestOrigin)
		req.Header.Set("X-Forwarded-Host", addr.String())
		req.Header.Set("X-Forwarded-Proto", "https")
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("registration host %q origin %q: got %d, want %d", host, requestOrigin, response.StatusCode, want)
		}
	}
	register(addr.String(), "https://elsewhere.example", http.StatusForbidden)
	register(addr.String(), "", http.StatusForbidden)
	register("elsewhere.example", origin, http.StatusForbidden)
	if _, err = os.Stat(filepath.Join(catalog.Directory, "tls.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("denied requests changed the registry: %v", err)
	}
	register(addr.String(), origin, http.StatusOK)
	stop()
	start()
	resp, err = client.Get(origin + "/api/rdad/projects")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list projectList
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || len(list.Projects) != 1 || list.Projects[0].ID != "tls" {
		t.Fatalf("registered project missing after restart: %+v", list)
	}
}
