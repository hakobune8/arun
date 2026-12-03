package rdad

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/llm"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestModelGatewayRequiresExplicitDestination(t *testing.T) {
	dir := rdadtest.PrivateTempDir(t)
	g := modelGateway{Provider: "stapis-k3s", KeyFile: filepath.Join(dir, "key")}
	for _, endpoint := range []string{"https://litellm.example/v1/chat/completions", "https://litellm.service:8443/v1/chat/completions", "https://[::1]/v1/chat/completions", "https://litellm.example/v1/responses"} {
		g.Endpoint = endpoint
		if err := g.validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, endpoint := range []string{
		"http://model.invalid/v1/chat/completions", "https://name:secret@model.invalid/v1/chat/completions",
		"https://model.invalid/v1/chat/completions?key=secret", "https://model.invalid/v1/chat/completions#",
		"https://model.invalid/v1/%63hat/completions", "https://model.invalid/v1/chat/completions?",
		"https://:443/v1/chat/completions", "https://model.invalid:/v1/chat/completions",
		"https://model.invalid:65536/v1/chat/completions", "https://model.invalid/v1/models",
		"https://model.invalid/v1/responses/", "https://model.invalid/v1/responses?stream=1", "https://model.invalid/v1/responses/previous",
		"https://model.invalid/v1/%72esponses", "http://model.invalid/v1/responses",
	} {
		g.Endpoint = endpoint
		if err := g.validate(); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unsafe or unredacted validation: %v", err)
		}
	}
	g.Endpoint = "https://model.invalid/v1/chat/completions"
	g.Provider = "another-provider"
	if err := g.validate(); err == nil {
		t.Fatal("provider substitution accepted")
	}
	g.Provider, g.KeyFile = "stapis-k3s", "relative"
	if err := g.validate(); err == nil {
		t.Fatal("relative key accepted")
	}
}

func TestModelGatewayUsesPinnedResponsesRequest(t *testing.T) {
	dir := rdadtest.PrivateTempDir(t)
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("responses-test-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy := strings.Repeat("b", 64)
	var sends atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		var body struct {
			Model string `json:"model"`
			Input []struct {
				Role    string `json:"role"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"input"`
			MaxOutputTokens  int                       `json:"max_output_tokens"`
			Stream           *bool                     `json:"stream"`
			Store            *bool                     `json:"store"`
			NumRetries       *int                      `json:"num_retries"`
			MaxRetries       *int                      `json:"max_retries"`
			Timeout          float64                   `json:"timeout"`
			ModelRetryPolicy map[string]map[string]int `json:"model_group_retry_policy"`
			DisableFallbacks bool                      `json:"disable_fallbacks"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if r.Method != http.MethodPost || r.URL.String() != "/v1/responses" || r.TLS == nil || r.Header.Get("Authorization") != "Bearer responses-test-key" ||
			r.Header.Get("X-ARUN-Execution-ID") != "once" || r.Header.Get("X-ARUN-Policy-SHA256") != policy || decoder.Decode(&body) != nil ||
			body.Model != "provider/pinned" || body.MaxOutputTokens != 32 || len(body.Input) != 1 || body.Input[0].Role != "user" || len(body.Input[0].Content) != 1 ||
			body.Input[0].Content[0].Type != "input_text" || body.Input[0].Content[0].Text != probePrompt {
			t.Error("wrong Responses API destination, identity, prompt or generation ceiling")
		}
		want := map[string]int{"AuthenticationErrorRetries": 0, "BadRequestErrorRetries": 0, "TimeoutErrorRetries": 0, "RateLimitErrorRetries": 0,
			"ContentPolicyViolationErrorRetries": 0, "InternalServerErrorRetries": 0}
		if body.Store == nil || *body.Store || body.Stream == nil || *body.Stream || !body.DisableFallbacks || body.MaxRetries == nil || *body.MaxRetries != 0 ||
			body.NumRetries == nil || *body.NumRetries != 0 || body.Timeout <= 0 || body.Timeout > 3 || len(body.ModelRetryPolicy) != 1 || !maps.Equal(body.ModelRetryPolicy[body.Model], want) {
			t.Error("incomplete Responses API execution controls")
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	g := modelGateway{Provider: "stapis-k3s", Endpoint: srv.URL + "/v1/responses", KeyFile: key, roots: roots}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := g.send(ctx, "provider/pinned", "once", policy, 32, probePrompt)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || sends.Load() != 1 {
		t.Fatal("failed response caused a retry or endpoint change")
	}
}

func TestModelGatewayProjectedKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Kubernetes projected Secret on Linux")
	}
	dir := rdadtest.PrivateTempDir(t)
	if err := os.Symlink("..data/key", filepath.Join(dir, "key")); err != nil {
		t.Fatal(err)
	}
	for _, gen := range []string{"one", "two"} {
		target := filepath.Join(dir, ".."+gen)
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
		//nolint:gosec // Simulate a read-only group-readable Secret for the Pod's fsGroup.
		if err := os.WriteFile(filepath.Join(target, "key"), []byte(gen+"\n"), 0o440); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(".."+gen, filepath.Join(dir, "..new")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, "..new"), filepath.Join(dir, "..data")); err != nil {
			t.Fatal(err)
		}
		if got, err := mountedGatewayBearer(filepath.Join(dir, "key")); err != nil || got != gen {
			t.Fatalf("rotation not observed: %v", err)
		}
	}
	path := filepath.Join(dir, "outside")
	other := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(other, []byte("sensitive-outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{path, dir, filepath.Join(dir, "missing")} {
		if _, err := mountedGatewayBearer(path); err == nil || strings.Contains(err.Error(), "sensitive-outside") {
			t.Fatalf("read outside key projection or exposed secret: %v", err)
		}
	}
}

func TestModelGatewayUsesOneAuthenticatedTLSRequest(t *testing.T) {
	key := filepath.Join(rdadtest.PrivateTempDir(t), "key")
	if err := os.WriteFile(key, []byte("only-this-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var leaked, calls atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Add(1) }))
	defer target.Close()
	t.Setenv("HTTPS_PROXY", target.URL)
	t.Setenv("LITELLM_BASE_URL", target.URL)
	t.Setenv("LITELLM_API_KEY", "ambient")
	policy := strings.Repeat("a", 64)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var req struct {
			Model               string                    `json:"model"`
			Messages            []llm.Message             `json:"messages"`
			MaxCompletionTokens int                       `json:"max_completion_tokens"`
			NumRetries          *int                      `json:"num_retries"`
			MaxRetries          *int                      `json:"max_retries"`
			Timeout             float64                   `json:"timeout"`
			ModelRetryPolicy    map[string]map[string]int `json:"model_group_retry_policy"`
			DisableFallbacks    bool                      `json:"disable_fallbacks"`
			Store               *bool                     `json:"store"`
		}
		if r.Method != http.MethodPost || r.URL.String() != "/v1/chat/completions" || r.TLS == nil ||
			r.Header.Get("Authorization") != "Bearer only-this-key" || r.Header.Get("X-ARUN-Execution-ID") != "run-1" ||
			r.Header.Get("X-ARUN-Policy-SHA256") != policy || json.NewDecoder(r.Body).Decode(&req) != nil ||
			req.Model != "chosen" || req.MaxCompletionTokens != 4 || req.NumRetries == nil || *req.NumRetries != 0 || !req.DisableFallbacks ||
			req.MaxRetries == nil || *req.MaxRetries != 0 || req.Timeout <= 0 || req.Timeout > 3 ||
			req.Store == nil || *req.Store || len(req.Messages) != 1 || req.Messages[0] != (llm.Message{Role: llm.RoleUser, Content: probePrompt}) {
			t.Error("request exceeded the selected model, credential or fixed input")
		}
		if len(req.ModelRetryPolicy) != 1 || len(req.ModelRetryPolicy[req.Model]) != 6 {
			t.Error("model-specific retry policy missing")
		}
		for _, n := range req.ModelRetryPolicy[req.Model] {
			if n != 0 {
				t.Error("authorized single call permits an exception-specific retry")
			}
		}
		if n == 2 {
			http.Redirect(w, r, target.URL+"/secret-body", http.StatusTemporaryRedirect)
		}
	}))
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	g := modelGateway{Provider: "stapis-k3s", Endpoint: srv.URL + "/v1/chat/completions", KeyFile: key, roots: roots}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := g.send(ctx, "chosen", "run-1", policy, 4, probePrompt)
	if err != nil || resp.StatusCode != http.StatusOK || resp.Request != nil {
		t.Fatalf("TLS response: %v", err)
	}
	resp.Body.Close()
	if _, err = g.send(ctx, "chosen", "run-1", policy, 4, probePrompt); err == nil || strings.Contains(err.Error(), "secret-body") {
		t.Fatalf("unexpected redirect result: %v", err)
	}
	g.roots = x509.NewCertPool()
	if _, err = g.send(ctx, "chosen", "run-1", policy, 4, probePrompt); err == nil || strings.Contains(err.Error(), key) {
		t.Fatalf("untrusted TLS result: %v", err)
	}
	if _, err = g.send(context.Background(), "chosen", "run-1", policy, 4, probePrompt); err == nil {
		t.Fatal("unbounded probe accepted")
	}
	if err := os.WriteFile(key, []byte("invalid\r\nsecret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = g.send(ctx, "chosen", "run-1", policy, 4, probePrompt); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("invalid key result: %v", err)
	}
	if calls.Load() != 2 || leaked.Load() != 0 {
		t.Fatalf("unexpected request counts: gateway=%d other=%d", calls.Load(), leaked.Load())
	}
}
