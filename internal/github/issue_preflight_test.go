package github

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The entry point still constructs all URLs and grants itself. Only the socket
// transport is redirected to this test's local HTTP provider.
type issueFixtureTransport struct{ server *httptest.Server }

func (f issueFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" {
		return nil, fmt.Errorf("unexpected test destination")
	}
	req := r.Clone(r.Context())
	req.URL.Scheme = "http"
	req.URL.Host = strings.TrimPrefix(f.server.URL, "http://")
	return f.server.Client().Transport.RoundTrip(req)
}

func TestIssuePreflight(t *testing.T) {
	keyPEM := testRSAPrivateKeyPEM(t)
	key, err := parseRSAPrivateKey([]byte(keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_APP_ID", "123")
	t.Setenv("GITHUB_APP_INSTALLATION_ID", "99")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", keyPEM)
	t.Setenv("GITHUB_APP_PRIVATE_KEY_FILE", "")
	t.Setenv("GITHUB_TOKEN", "must-never-be-used")
	t.Setenv("GH_TOKEN", "must-never-be-used")
	t.Setenv("GITHUB_API_URL", "https://invalid.test")
	const (
		exchangeRoute = "/app/installations/99/access_tokens"
		repoPath      = "/repositories/321"
		issuePath     = "/repos/Owner/repo/issues/7"
	)
	for _, tc := range []struct {
		name  string
		calls int32
		ok    bool
	}{
		{"read", 3, true}, {"signedStdin", 3, true}, {"wrongIssuerStdin", 0, false}, {"expiredStdin", 0, false}, {"tokenStdin", 0, false}, {"incompleteApp", 0, false}, {"invalidRepo", 0, false},
		{"tokenRefused", 1, false}, {"tokenRedirect", 1, false}, {"writeGrant", 1, false},
		{"extraPermission", 1, false}, {"expired", 1, false}, {"unscoped", 1, false},
		{"wrongTokenRepo", 1, false}, {"repoRenamed", 2, false}, {"repoReplaced", 2, false},
		{"wrongNumber", 3, false}, {"wrongURL", 3, false}, {"sourceMoved", 3, false}, {"pullRequest", 3, false},
		{"missingBody", 3, false}, {"issueRedirect", 3, false}, {"issueRefused", 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" || r.Header.Get("Accept") != "application/vnd.github+json" {
					t.Error("unexpected GitHub request headers")
				}
				if i > 1 && r.Header.Get("Authorization") != "Bearer scoped-test-token" {
					t.Error("did not use short-lived scoped token")
				}
				switch {
				case i == 1 && r.Method == http.MethodPost && r.URL.RequestURI() == exchangeRoute:
					if !validFixtureAppJWT(r.Header.Get("Authorization"), &key.PublicKey) {
						t.Error("unexpected test App JWT")
					}
					var scope struct {
						Repositories []int64           `json:"repository_ids"`
						Permissions  map[string]string `json:"permissions"`
					}
					dec := json.NewDecoder(r.Body)
					dec.DisallowUnknownFields()
					if err := dec.Decode(&scope); err != nil || len(scope.Repositories) != 1 || scope.Repositories[0] != 321 || len(scope.Permissions) != 1 || scope.Permissions["issues"] != "read" {
						t.Error("token request was not scoped to one repo with issues:read")
					}
					permissions := map[string]string{"issues": "read", "metadata": "read"}
					grant := map[string]any{"token": "scoped-test-token", "expires_at": time.Now().UTC().Add(time.Hour), "permissions": permissions, "repository_selection": "selected", "repositories": []map[string]any{{"id": 321}}}
					switch tc.name {
					case "tokenRefused":
						http.Error(w, "private fixture body", http.StatusUnauthorized)
						return
					case "tokenRedirect":
						http.Redirect(w, r, "https://api.github.com/redirect", http.StatusTemporaryRedirect)
						return
					case "writeGrant":
						permissions["issues"] = "write"
					case "extraPermission":
						permissions["administration"] = "write"
					case "expired":
						grant["expires_at"] = time.Now().UTC().Add(-time.Hour)
					case "unscoped":
						grant["repository_selection"] = "all"
					case "wrongTokenRepo":
						grant["repositories"] = []map[string]any{{"id": 999}}
					}
					w.WriteHeader(http.StatusCreated)
					if err := json.NewEncoder(w).Encode(grant); err != nil {
						t.Error(err)
					}
				case i == 2 && r.Method == http.MethodGet && r.URL.RequestURI() == repoPath:
					repo := map[string]any{"id": 321, "full_name": "Owner/repo"}
					if tc.name == "repoRenamed" {
						repo["full_name"] = "Owner/another"
					}
					if tc.name == "repoReplaced" {
						repo["id"] = 111
					}
					if err := json.NewEncoder(w).Encode(repo); err != nil {
						t.Error(err)
					}
				case i == 3 && r.Method == http.MethodGet && r.URL.RequestURI() == issuePath:
					issue := map[string]any{"id": 654, "number": 7, "title": "private fixture title", "body": "private fixture body", "state": "open", "updated_at": "2026-11-01T12:30:00Z", "url": issueProbeAPI + issuePath, "repository_url": issueProbeAPI + "/repos/Owner/repo", "html_url": "https://github.com/Owner/repo/issues/7"}
					switch tc.name {
					case "issueRedirect":
						http.Redirect(w, r, "https://api.github.com/redirect", http.StatusMovedPermanently)
						return
					case "issueRefused":
						http.Error(w, "private fixture body", http.StatusForbidden)
						return
					case "pullRequest":
						issue["pull_request"] = map[string]string{"url": "pulls/7"}
					case "wrongNumber":
						issue["number"] = 8
					case "wrongURL":
						issue["html_url"] = "https://github.com/Other/repo/issues/7"
					case "sourceMoved":
						issue["repository_url"] = issueProbeAPI + "/repos/Other/repo"
					case "missingBody":
						delete(issue, "body")
					}
					if err := json.NewEncoder(w).Encode(issue); err != nil {
						t.Error(err)
					}
				default:
					t.Errorf("unexpected request %d: %s %s", i, r.Method, r.URL.Path)
					w.WriteHeader(http.StatusForbidden)
				}
			}))
			defer fixture.Close()
			repository := "owner/repo"
			if tc.name == "invalidRepo" {
				repository = "owner/.."
			}
			if tc.name == "incompleteApp" {
				t.Setenv("GITHUB_APP_PRIVATE_KEY", "")
			}
			var jwtInput io.Reader
			if strings.HasSuffix(tc.name, "Stdin") {
				t.Setenv("GITHUB_APP_PRIVATE_KEY", "")
				signer := AppInstallationTokenProvider{appID: "123", privateKey: key}
				now := time.Now()
				switch tc.name {
				case "wrongIssuerStdin":
					signer.appID = "124"
				case "expiredStdin":
					now = now.Add(-time.Hour)
				}
				signed, err := signer.jwt(now)
				if err != nil {
					t.Fatal(err)
				}
				if tc.name == "tokenStdin" {
					signed = "ghs_private_fixture_value"
				}
				jwtInput = strings.NewReader(signed + "\n")
			}
			got, err := preflightIssue(context.Background(), issueFixtureTransport{fixture}, repository, 321, 7, jwtInput)
			if calls.Load() != tc.calls {
				t.Fatalf("sent %d requests, expected %d", calls.Load(), tc.calls)
			}
			if !tc.ok {
				if err == nil || got != nil {
					t.Fatal("unexpected evidence for rejected issue read")
				}
				if strings.Contains(err.Error(), "private fixture") || strings.Contains(err.Error(), "scoped-test-token") {
					t.Error("response body or credential included in error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			canonical := `{"schema":"arun.github.issue.v1","repositoryId":321,"issueId":654,"number":7,"title":"private fixture title","body":"private fixture body","state":"open","updatedAt":"2026-11-01T12:30:00Z"}`
			want := sha256.Sum256([]byte(canonical))
			if got.SnapshotSHA256 != hex.EncodeToString(want[:]) || got.RepositoryID != 321 || got.Repository != "Owner/repo" || got.IssueID != 654 || got.Number != 7 ||
				got.AppID != 123 || got.InstallationID != 99 || got.HTMLURL != "https://github.com/Owner/repo/issues/7" {
				t.Fatalf("unexpected evidence: %+v", got)
			}
			output, err := json.Marshal(got)
			if err != nil || strings.Contains(string(output), "private fixture") || strings.Contains(string(output), "scoped-test-token") {
				t.Error("unexpected content in public evidence")
			}
		})
	}
}

func TestPreflightAppJWTStdinBounds(t *testing.T) {
	now := time.Unix(1800000000, 0)
	encode := base64.RawURLEncoding.EncodeToString
	compact := func(algorithm string, issuer any, iat, exp int64) string {
		header, _ := json.Marshal(map[string]string{"alg": algorithm, "typ": "JWT"})
		claims, _ := json.Marshal(map[string]any{"iss": issuer, "iat": iat, "exp": exp})
		return encode(header) + "." + encode(claims) + "." + encode(make([]byte, 256))
	}
	iat, exp := now.Unix()-60, now.Unix()+300
	for _, tc := range []struct {
		name, issuer, input string
		ok                  bool
	}{
		{"stringIssuer", "123", compact("RS256", "123", iat, exp), true},
		{"clientID", "Iv23test", compact("RS256", "Iv23test", iat, exp), true},
		{"wrongAlgorithm", "123", compact("HS256", "123", iat, exp), false},
		{"tooLong", "123", strings.Repeat("s", 8193), false},
		{"future", "123", compact("RS256", 123, now.Unix()+1, exp), false},
		{"expiryTooFar", "123", compact("RS256", 123, iat, now.Unix()+601), false},
		{"emptySignature", "123", strings.TrimSuffix(compact("RS256", 123, iat, exp), encode(make([]byte, 256))), false},
		{"twoTokens", "123", compact("RS256", 123, iat, exp) + "\n" + compact("RS256", 123, iat, exp), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := preflightAppJWT(tc.issuer, "99", strings.NewReader(tc.input), now)
			if tc.ok {
				if err != nil || got != tc.input {
					t.Fatal("valid stdin credential was rejected")
				}
			} else if err == nil || got != "" || strings.Contains(err.Error(), tc.input) {
				t.Fatal("invalid stdin credential accepted or disclosed")
			}
		})
	}
}
