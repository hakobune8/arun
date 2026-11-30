package rdad

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/hakobune8/arun/internal/llm"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

// ModelPreflight only speaks to an operator-installed, unbilled local fixture.
// It deliberately has no route to the model used by either acceptance cluster.
type preflightPolicy struct {
	Environment    string    `json:"environment"`
	Goal           string    `json:"goal"`
	Model          string    `json:"model"`
	Endpoint       string    `json:"endpoint"`
	Expires        time.Time `json:"expires"`
	MaxCalls       int       `json:"maxCalls"`
	MaxTokens      int       `json:"maxTokens"`
	MaxSeconds     int       `json:"maxSeconds"`
	InputTokenCap  int       `json:"inputTokenCap"`
	OutputTokenCap int       `json:"outputTokenCap"`
	TimeoutSeconds int       `json:"timeoutSeconds"`
}

const probePrompt = "Reply with OK."

func (p *preflightPolicy) validate() error {
	u, err := url.Parse(p.Endpoint)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.Port() == "" || !net.ParseIP(u.Hostname()).IsLoopback() || u.Path != "/v1/chat/completions" || u.RawPath != "" {
		return errors.New("expected an HTTP loopback IP, explicit port and /v1/chat/completions")
	}
	if p.Environment != "local-fixture" || !identifier.MatchString(p.Goal) || !identifier.MatchString(p.Model) || p.Expires.IsZero() {
		return errors.New("expected an identified local fixture, goal, model and expiry")
	}
	if p.MaxCalls < 1 || p.MaxCalls > 4 || p.MaxTokens < 1 || p.MaxTokens > 64000 || p.MaxSeconds < 1 || p.MaxSeconds > 3600 ||
		p.InputTokenCap < 1 || p.InputTokenCap > p.MaxTokens || p.OutputTokenCap < 1 || p.OutputTokenCap > p.MaxTokens-p.InputTokenCap ||
		p.TimeoutSeconds < 1 || p.TimeoutSeconds > p.MaxSeconds {
		return errors.New("invalid local probe budget or per-call reservation")
	}
	return nil
}

// ProbeReceipt ties one fixture observation to the original execution and grant.
type ProbeReceipt struct {
	ExecutionID   string `json:"executionId"`
	PolicySHA256  string `json:"policySHA256"`
	ReceiptID     string `json:"receiptId"`
	InputTokens   int    `json:"inputTokens"`
	OutputTokens  int    `json:"outputTokens"`
	ElapsedMillis int64  `json:"elapsedMillis"`
}

// Explicit zero usage can settle a rejected request. Missing usage cannot.
func (r *ProbeReceipt) UnmarshalJSON(data []byte) error {
	type receiptFields ProbeReceipt
	wire := struct {
		receiptFields
		Input  *int `json:"inputTokens"`
		Output *int `json:"outputTokens"`
	}{}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return err
	}
	if wire.Input == nil || wire.Output == nil {
		return errors.New("probe receipt lacks explicit usage")
	}
	*r = ProbeReceipt(wire.receiptFields)
	r.InputTokens, r.OutputTokens = *wire.Input, *wire.Output
	return nil
}

type probeCall struct {
	Execution string        `json:"executionId"`
	Receipt   *ProbeReceipt `json:"receipt,omitempty"`
}

type probeLedger struct {
	Policy string      `json:"policySHA256"`
	Calls  []probeCall `json:"calls"`
}

// PreflightResult contains only fixture usage. Its evidence cannot settle a live invoice.
type PreflightResult struct {
	Environment    string        `json:"environment"`
	Execution      string        `json:"executionId"`
	Policy         string        `json:"policySHA256"`
	Status         string        `json:"status"`
	ReservedTokens int           `json:"reservedTokens"`
	ReservedMillis int64         `json:"reservedMillis"`
	Receipt        *ProbeReceipt `json:"receipt,omitempty"`
}

func readPreflight(path string, v any) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || !protectedfs.Private(path, st) || st.Size() > 64<<10 {
		return fmt.Errorf("expected a private regular probe file: %s", filepath.Base(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("unexpected trailing probe data")
	}
	return nil
}

func (l *probeLedger) save(path string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".probe-pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(l); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return protectedfs.SyncParent(path)
}

func (p *preflightPolicy) matches(r *ProbeReceipt, execution, policy string) bool {
	return r.ExecutionID == execution && r.PolicySHA256 == policy && identifier.MatchString(r.ReceiptID) &&
		r.InputTokens >= 0 && r.InputTokens <= p.InputTokenCap && r.OutputTokens >= 0 && r.OutputTokens <= p.OutputTokenCap &&
		r.ElapsedMillis > 0 && r.ElapsedMillis <= int64(p.TimeoutSeconds)*1000
}

func (l *probeLedger) balance(p *preflightPolicy) (remainingTokens int, remainingMillis int64, err error) {
	remainingTokens, remainingMillis = p.MaxTokens, int64(p.MaxSeconds)*1000
	seenExecutions, seenReceipts := map[string]bool{}, map[string]bool{}
	if len(l.Calls) > p.MaxCalls {
		return 0, 0, ErrInvalid
	}
	for _, c := range l.Calls {
		if !identifier.MatchString(c.Execution) || seenExecutions[c.Execution] {
			return 0, 0, ErrInvalid
		}
		seenExecutions[c.Execution] = true
		if c.Receipt == nil {
			remainingTokens -= p.InputTokenCap + p.OutputTokenCap
			remainingMillis -= int64(p.TimeoutSeconds) * 1000
			continue
		}
		r := c.Receipt
		if !p.matches(r, c.Execution, l.Policy) || seenReceipts[r.ReceiptID] {
			return 0, 0, ErrInvalid
		}
		seenReceipts[r.ReceiptID] = true
		remainingTokens -= r.InputTokens + r.OutputTokens
		remainingMillis -= r.ElapsedMillis
	}
	if remainingTokens < 0 || remainingMillis < 0 {
		return 0, 0, ErrInvalid
	}
	return remainingTokens, remainingMillis, nil
}

// ModelPreflight durably reserves the shared fixture budget before its only send.
// On restart or an ambiguous result, another invocation can only read or reconcile
// that execution. The operator can supply a protected receipt from the local fixture.
func ModelPreflight(ctx context.Context, directory, execution, receiptFile string) (PreflightResult, error) {
	result := PreflightResult{Environment: "local-fixture", Execution: execution}
	if !filepath.IsAbs(directory) || !identifier.MatchString(execution) {
		return result, errors.New("absolute private directory and execution ID required")
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || !protectedfs.Private(directory, info) {
		return result, errors.New("expected an existing private probe directory")
	}
	lock, err := lockWriter(filepath.Join(directory, "model-preflight.lock"))
	if err != nil {
		return result, err
	}
	defer lock.Close()
	var p preflightPolicy
	if err := readPreflight(filepath.Join(directory, "model-preflight-policy.json"), &p); err != nil {
		return result, err
	}
	if err := p.validate(); err != nil {
		return result, err
	}
	result.Policy, err = fingerprint(p)
	if err != nil {
		return result, err
	}
	path := filepath.Join(directory, "model-preflight-ledger.json")
	var ledger probeLedger
	if err := readPreflight(path, &ledger); errors.Is(err, os.ErrNotExist) {
		ledger.Policy = result.Policy
	} else if err != nil {
		return result, err
	} else if len(ledger.Calls) == 0 {
		return result, errors.New("invalid empty probe ledger")
	}
	if ledger.Policy != result.Policy {
		return result, errors.New("saved probe budget belongs to a different policy")
	}
	tokens, millis, err := ledger.balance(&p)
	if err != nil {
		return result, err
	}
	var call *probeCall
	unresolved := false
	for i := range ledger.Calls {
		c := &ledger.Calls[i]
		if c.Execution == execution {
			call = c
		}
		unresolved = unresolved || c.Receipt == nil
	}
	result.Status = "held"
	result.ReservedTokens = p.InputTokenCap + p.OutputTokenCap
	result.ReservedMillis = int64(p.TimeoutSeconds) * 1000
	if call != nil && call.Receipt != nil {
		result.Status, result.ReservedTokens, result.ReservedMillis, result.Receipt = "settled", 0, 0, call.Receipt
	}
	var receipt *ProbeReceipt
	if receiptFile != "" {
		if call == nil {
			return PreflightResult{}, errors.New("no matching reservation")
		}
		receipt = new(ProbeReceipt)
		if err := readPreflight(receiptFile, receipt); err != nil {
			return result, err
		}
	} else if call == nil {
		if err := ctx.Err(); err != nil {
			return PreflightResult{}, err
		}
		if unresolved || len(ledger.Calls) >= p.MaxCalls || tokens < result.ReservedTokens || millis < result.ReservedMillis ||
			!time.Now().Add(time.Duration(p.TimeoutSeconds)*time.Second).Before(p.Expires) {
			return PreflightResult{}, errors.New("probe held by outstanding usage, expiry or budget")
		}
		ledger.Calls = append(ledger.Calls, probeCall{Execution: execution})
		call = &ledger.Calls[len(ledger.Calls)-1]
		if err := ledger.save(path); err != nil {
			return PreflightResult{}, err
		}
		receipt, err = p.send(ctx, execution, result.Policy)
		if err != nil {
			return result, err
		}
	}
	if receipt != nil {
		if !p.matches(receipt, execution, result.Policy) || (call.Receipt != nil && *receipt != *call.Receipt) {
			return result, errors.New("receipt does not match the reserved probe")
		}
		if call.Receipt == nil {
			call.Receipt = receipt
			if _, _, err := ledger.balance(&p); err != nil {
				return result, err
			}
			if err := ledger.save(path); err != nil {
				return result, err
			}
		}
	}
	if call.Receipt == nil {
		return result, errors.New("probe outcome unknown; reconcile the fixture receipt")
	}
	result.Status, result.ReservedTokens, result.ReservedMillis, result.Receipt = "settled", 0, 0, call.Receipt
	return result, nil
}

func (p *preflightPolicy) send(ctx context.Context, execution, policy string) (*ProbeReceipt, error) {
	start := time.Now()
	deadline := start.Add(time.Duration(p.TimeoutSeconds) * time.Second)
	if deadline.After(p.Expires) {
		return nil, errors.New("probe grant expires before timeout")
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	body, err := json.Marshal(llm.ChatRequest{Model: p.Model, Messages: []llm.Message{{Role: llm.RoleUser, Content: probePrompt}}, MaxTokens: p.OutputTokenCap})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-ARUN-Execution-ID", execution)
	req.Header.Set("X-ARUN-Policy-SHA256", policy)
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("probe response unavailable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("probe returned HTTP %d; reservation retained", resp.StatusCode)
	}
	var wire struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		llm.ChatResponse
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (64<<10)+1))
	if err != nil || len(data) > 64<<10 || json.Unmarshal(data, &wire) != nil || wire.Model != p.Model ||
		len(wire.Choices) == 0 || wire.Choices[0].Message.Content == "" || wire.Usage == nil {
		return nil, errors.New("incomplete probe response; reservation retained")
	}
	u := wire.Usage
	if u.PromptTokens < 1 || u.PromptTokens > p.InputTokenCap || u.CompletionTokens < 1 || u.CompletionTokens > p.OutputTokenCap ||
		u.TotalTokens != u.PromptTokens+u.CompletionTokens {
		return nil, errors.New("invalid probe usage; reservation retained")
	}
	elapsed := (time.Since(start) + time.Millisecond - 1).Milliseconds()
	return &ProbeReceipt{ExecutionID: execution, PolicySHA256: policy, ReceiptID: wire.ID, InputTokens: u.PromptTokens, OutputTokens: u.CompletionTokens, ElapsedMillis: elapsed}, nil
}
