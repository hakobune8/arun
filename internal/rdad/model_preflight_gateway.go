package rdad

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/llm"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

// modelGateway is constructed from the protected operator grant. Its endpoint
// and model must come from the same policy as the durable execution reservation.
type modelGateway struct {
	Provider string
	Endpoint string
	KeyFile  string
	roots    *x509.CertPool
}

var gatewayDNS = regexp.MustCompile(`(?i)^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
var gatewayBearer = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*(\r?\n)?$`)
var gatewayModelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

const gatewayResponsesPath = "/v1/responses"

func (g modelGateway) responsesAPI() bool {
	return strings.HasSuffix(g.Endpoint, gatewayResponsesPath)
}

// validate rejects query strings, fragments and alternate path spellings.
func (g modelGateway) validate() error {
	if g.Provider != "stapis-k3s" {
		return errors.New("expected the stapis-k3s model provider")
	}
	invalidURL := errors.New("expected a trusted HTTPS host and /v1/chat/completions or /v1/responses endpoint")
	u, err := url.Parse(g.Endpoint)
	if err != nil || u.Scheme != "https" || (u.Path != "/v1/chat/completions" && u.Path != gatewayResponsesPath) || u.RawPath != "" || u.User != nil ||
		u.ForceQuery || u.RawQuery != "" || strings.Contains(g.Endpoint, "#") {
		return invalidURL
	}
	host := u.Hostname()
	if len(host) > 253 || (!gatewayDNS.MatchString(host) && net.ParseIP(host) == nil) {
		return invalidURL
	}
	authority := host
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
			return invalidURL
		}
		authority = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		authority = "[" + host + "]"
	}
	if u.Host != authority {
		return invalidURL
	}
	if !filepath.IsAbs(g.KeyFile) || filepath.Clean(g.KeyFile) != g.KeyFile || filepath.Dir(g.KeyFile) == g.KeyFile {
		return errors.New("expected an absolute mounted model key file")
	}
	return nil
}

// Kubernetes projects a Secret as key -> ..data/key -> ..timestamp/key.
// Resolve inside the configured mount and retain the opened file across rotations.
func mountedGatewayBearer(path string) (string, error) {
	unavailable := errors.New("mounted model key unavailable or invalid")
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", unavailable
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", unavailable
	}
	relative, err := filepath.Rel(dir, target)
	if err != nil || !filepath.IsLocal(relative) || relative == "." {
		return "", unavailable
	}
	before, err := os.Lstat(target)
	if err != nil || !before.Mode().IsRegular() || !protectedfs.WriteProtected(target, before) {
		return "", unavailable
	}
	f, err := os.Open(target)
	if err != nil {
		return "", unavailable
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) {
		return "", unavailable
	}
	const maxKeyBytes = 16 << 10
	raw, err := io.ReadAll(io.LimitReader(f, maxKeyBytes+1))
	if err != nil || len(raw) > maxKeyBytes || !gatewayBearer.Match(raw) {
		return "", unavailable
	}
	return string(bytes.TrimSpace(raw)), nil
}

// send makes one request, with no proxy, redirect, ambient credential or
// reusable connection. The caller owns the response body and measures usage.
func (g modelGateway) send(ctx context.Context, model, execution, policySHA string, outputTokenCap int, prompt string) (*http.Response, error) {
	if err := g.validate(); err != nil {
		return nil, err
	}
	deadline, bounded := ctx.Deadline()
	if !bounded || !gatewayModelName.MatchString(model) || !identifier.MatchString(execution) ||
		!sha256Text.MatchString(policySHA) || outputTokenCap < 1 || outputTokenCap > 64000 {
		return nil, errors.New("invalid bounded model probe")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key, err := mountedGatewayBearer(g.KeyFile)
	if err != nil {
		return nil, err
	}
	// LiteLLM 1.97 uses the same router retry policy for non-streaming
	// Responses and Chat Completions. The zero limits must be explicit.
	type inputText struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	type responseInput struct {
		Role    llm.Role    `json:"role"`
		Content []inputText `json:"content"`
	}
	request := struct {
		Model               string                    `json:"model"`
		Messages            []llm.Message             `json:"messages,omitempty"`
		MaxCompletionTokens int                       `json:"max_completion_tokens,omitempty"`
		Input               []responseInput           `json:"input,omitempty"`
		MaxOutputTokens     int                       `json:"max_output_tokens,omitempty"`
		Stream              *bool                     `json:"stream,omitempty"`
		NumRetries          int                       `json:"num_retries"`
		MaxRetries          int                       `json:"max_retries"`
		Timeout             float64                   `json:"timeout"`
		ModelRetryPolicy    map[string]map[string]int `json:"model_group_retry_policy"`
		DisableFallbacks    bool                      `json:"disable_fallbacks"`
		Store               bool                      `json:"store"`
	}{
		Model: model, DisableFallbacks: true, Timeout: time.Until(deadline).Seconds(),
		// The per-error policy can take precedence over num_retries on LiteLLM 1.97.
		ModelRetryPolicy: map[string]map[string]int{model: {
			"AuthenticationErrorRetries": 0, "BadRequestErrorRetries": 0, "TimeoutErrorRetries": 0,
			"RateLimitErrorRetries": 0, "ContentPolicyViolationErrorRetries": 0, "InternalServerErrorRetries": 0,
		}},
	}
	if g.responsesAPI() {
		stream := false
		request.Input = []responseInput{{Role: llm.RoleUser, Content: []inputText{{Type: "input_text", Text: prompt}}}}
		request.MaxOutputTokens = outputTokenCap
		request.Stream = &stream
	} else {
		request.Messages = []llm.Message{{Role: llm.RoleUser, Content: prompt}}
		request.MaxCompletionTokens = outputTokenCap
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, errors.New("model probe encoding failed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("invalid model request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-ARUN-Execution-ID", execution)
	req.Header.Set("X-ARUN-Policy-SHA256", policySHA)
	transport := &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: g.roots}}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return nil, errors.New("model gateway response unavailable")
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		return nil, errors.New("model gateway redirected the request; reservation retained")
	}
	resp.Request = nil
	return resp, nil
}
