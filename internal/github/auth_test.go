// Copyright 2026 ARUN Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAppInstallationTokenProvider_TokenCachesInstallationToken(t *testing.T) {
	t.Parallel()

	keyPEM := testRSAPrivateKeyPEM(t)
	var tokenRequests int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app/installations/99/access_tokens" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s, want POST", r.Method)
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") || strings.Count(strings.TrimPrefix(auth, "Bearer "), ".") != 2 {
			t.Fatalf("expected JWT bearer auth, got %q", auth)
		}
		atomic.AddInt32(&tokenRequests, 1)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{ //nolint:errcheck // test helper
			"token":      "installation-token",
			"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	}))
	defer ts.Close()

	provider, err := NewAppInstallationTokenProvider(&AppConfig{
		AppID:          "123",
		InstallationID: "99",
		PrivateKeyPEM:  keyPEM,
		BaseURL:        ts.URL,
		HTTPClient:     ts.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		token, err := provider.Token(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if token != "installation-token" {
			t.Fatalf("token = %q, want installation-token", token)
		}
	}
	if got := atomic.LoadInt32(&tokenRequests); got != 1 {
		t.Fatalf("token endpoint calls = %d, want 1", got)
	}
}

func TestClient_UsesGitHubAppInstallationToken(t *testing.T) {
	keyPEM := testRSAPrivateKeyPEM(t)
	key, err := parseRSAPrivateKey([]byte(keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	want := Issue{
		Number: 7, Title: "Read this issue", Body: "Original fixture body",
		State: "open", HTMLURL: "https://github.test/owner/repo/issues/7",
	}
	var tokenRequests, issueReads atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.RequestURI() == "/app/installations/99/access_tokens":
			tokenRequests.Add(1)
			if !validFixtureAppJWT(r.Header.Get("Authorization"), &key.PublicKey) {
				http.Error(w, "invalid fixture App JWT", http.StatusUnauthorized)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{ //nolint:errcheck // test helper
				"token":      "installation-token",
				"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/repos/owner/repo/issues/7":
			issueReads.Add(1)
			if r.Header.Get("Authorization") != "Bearer installation-token" {
				http.Error(w, "installation token required", http.StatusForbidden)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck // test helper
				"number": want.Number, "title": want.Title, "body": want.Body,
				"state": want.State, "html_url": want.HTMLURL,
			})
		default:
			t.Errorf("unexpected fixture request: %s %s", r.Method, r.URL.RequestURI())
			http.Error(w, "fixture permits only token exchange and designated issue read", http.StatusForbidden)
		}
	}))
	defer ts.Close()

	t.Setenv("GITHUB_API_URL", ts.URL)
	t.Setenv("GITHUB_TOKEN", "personal-token")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_APP_ID", "123")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "99")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", keyPEM)
	t.Setenv("GITHUB_APP_PRIVATE_KEY_FILE", "")

	c := NewClient("owner", "repo")
	if c.Token != "installation-token" {
		t.Fatal("client did not use the installation token")
	}
	got, err := c.GetIssue(7)
	if err != nil {
		t.Fatal(err)
	}
	if got.Number != want.Number || got.Title != want.Title || got.Body != want.Body || got.State != want.State || got.HTMLURL != want.HTMLURL {
		t.Errorf("unexpected issue snapshot: %+v", got)
	}
	if tokenRequests.Load() != 1 || issueReads.Load() != 1 {
		t.Fatalf("token exchanges = %d, issue reads = %d, want one each", tokenRequests.Load(), issueReads.Load())
	}
}

func validFixtureAppJWT(auth string, key *rsa.PublicKey) bool {
	token, ok := strings.CutPrefix(auth, "Bearer ")
	parts := strings.Split(token, ".")
	if !ok || len(parts) != 3 {
		return false
	}
	headerData, err := base64.RawURLEncoding.DecodeString(parts[0])
	var header struct {
		Algorithm string `json:"alg"`
	}
	if err != nil || json.Unmarshal(headerData, &header) != nil || header.Algorithm != "RS256" {
		return false
	}
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	var values struct {
		Issuer int64 `json:"iss"`
		Issued int64 `json:"iat"`
		Expiry int64 `json:"exp"`
	}
	now := time.Now().Unix()
	if err != nil || json.Unmarshal(claims, &values) != nil || values.Issuer != 123 || values.Issued > now || values.Expiry <= now {
		return false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return err == nil && rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) == nil
}

func TestTokenFromEnv_ReturnsErrorForInvalidGitHubAppKey(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "personal-token")
	t.Setenv("GITHUB_APP_ID", "123")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "99")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", "not a pem key")

	_, err := TokenFromEnv(context.Background())
	if err == nil {
		t.Fatal("expected invalid GitHub App private key error")
	}
	if !strings.Contains(err.Error(), "private key") {
		t.Fatalf("expected private key error, got %v", err)
	}
}

func testRSAPrivateKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	return string(pem.EncodeToMemory(block))
}
