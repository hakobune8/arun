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
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/llm"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

// The historical fixture policy has a stable JSON fingerprint. The approved
// gateway grant embeds the same per-goal ceilings and has its own fingerprint.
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

var errProbeOverrun = errors.New("probe usage exceeded its reservation or goal budget; new model calls are blocked")
var errProbeNoCompletion = errors.New("fixture usage recorded; probe returned no usable completion")

func (p *preflightPolicy) validate() error {
	u, err := url.Parse(p.Endpoint)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.Port() == "" || !net.ParseIP(u.Hostname()).IsLoopback() || u.Path != "/v1/chat/completions" || u.RawPath != "" {
		return errors.New("expected an HTTP loopback IP, explicit port and /v1/chat/completions")
	}
	if p.Environment != "local-fixture" || !identifier.MatchString(p.Goal) || !identifier.MatchString(p.Model) || p.Expires.IsZero() {
		return errors.New("expected an identified local fixture, goal, model and expiry")
	}
	return p.validateCeilings(4, 64000)
}

func (p *preflightPolicy) validateCeilings(maxCalls, maxTokens int) error {
	return p.validateCeilingsWithTime(maxCalls, maxTokens, 3600)
}

func (p *preflightPolicy) validateCeilingsWithTime(maxCalls, maxTokens, maxSeconds int) error {
	if p.MaxCalls < 1 || p.MaxCalls > maxCalls || p.MaxTokens < 1 || p.MaxTokens > maxTokens || p.MaxSeconds < 1 || p.MaxSeconds > maxSeconds ||
		p.InputTokenCap < 1 || p.InputTokenCap > p.MaxTokens || p.OutputTokenCap < 1 || p.OutputTokenCap > p.MaxTokens-p.InputTokenCap ||
		p.TimeoutSeconds < 1 || p.TimeoutSeconds > p.MaxSeconds {
		return errors.New("invalid probe budget or per-call reservation")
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
	Execution       string              `json:"executionId"`
	RFCSourceSHA256 string              `json:"rfcSourceSHA256,omitempty"`
	ReservedAt      *time.Time          `json:"reservedAt,omitempty"`
	Comparison      *gatewayBilling     `json:"comparison,omitempty"`
	BillingProofs   []string            `json:"priorBillingEvidence,omitempty"`
	Receipt         *ProbeReceipt       `json:"receipt,omitempty"`
	NoCompletion    bool                `json:"noCompletion,omitempty"`
	Observation     *gatewayObservation `json:"observation,omitempty"`
	Billing         *gatewayBilling     `json:"billing,omitempty"`
}

type probeLedger struct {
	FinalRoundSHA256 string      `json:"finalRoundSHA256,omitempty"`
	FinalPlanSHA256  string      `json:"finalPlanAmendmentSHA256,omitempty"`
	RevisionSHA256s  []string    `json:"revisionSHA256s,omitempty"`
	SuccessorSHA256  string      `json:"successorSHA256,omitempty"`
	Policy           string      `json:"policySHA256"`
	Calls            []probeCall `json:"calls"`
}

// PreflightResult distinguishes a model response from independently accounted usage.
type PreflightResult struct {
	GoalBalance             *probeGoalBalance   `json:"goalBalance,omitempty"`
	Environment             string              `json:"environment"`
	Execution               string              `json:"executionId"`
	Policy                  string              `json:"policySHA256"`
	Status                  string              `json:"status"`
	ReservedTokens          int                 `json:"reservedTokens"`
	ReservedMillis          int64               `json:"reservedMillis"`
	Receipt                 *ProbeReceipt       `json:"receipt,omitempty"`
	ReservedAt              *time.Time          `json:"reservedAt,omitempty"`
	Connectivity            string              `json:"connectivity,omitempty"`
	Accounting              string              `json:"accounting,omitempty"`
	Comparison              *gatewayBilling     `json:"comparison,omitempty"`
	RouteViolationExecution string              `json:"routeViolationExecutionId,omitempty"`
	OverrunExecution        string              `json:"overrunExecutionId,omitempty"`
	NoCompletion            bool                `json:"noCompletion,omitempty"`
	Observation             *gatewayObservation `json:"observation,omitempty"`
	Billing                 *gatewayBilling     `json:"billing,omitempty"`
	ReservedCostMicros      *int64              `json:"reservedCostMicros,omitempty"`
	ReservedGPUMillis       *int64              `json:"reservedGpuMillis,omitempty"`
	EstimatedCostMicros     string              `json:"estimatedCostMicros,omitempty"`
	Currency                string              `json:"currency,omitempty"`
}

func (r *PreflightResult) settle(call *probeCall, overrun string) error {
	r.Receipt, r.NoCompletion, r.OverrunExecution = call.Receipt, call.NoCompletion, overrun
	r.ReservedTokens, r.ReservedMillis = 0, 0
	switch {
	case overrun == call.Execution:
		r.Status = "over_budget"
		return errProbeOverrun
	case call.NoCompletion:
		r.Status = "no_completion"
		return errProbeNoCompletion
	default:
		r.Status = "settled"
		return nil
	}
}

const maxProbeFileBytes = 64 << 10
const maxProbeLedgerBytes = maxProbeApprovals * 7 * maxProbeFileBytes

func privateProbeBytes(path string, maxBytes int64) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || !protectedfs.Private(path, st) || st.Size() > maxBytes {
		return nil, fmt.Errorf("expected a private regular probe file: %s", filepath.Base(path))
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(st, info) {
		return nil, errors.New("private probe file changed during open")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(b)) > maxBytes {
		return nil, errors.New("could not read bounded probe file")
	}
	return b, nil
}

func readPreflight(path string, v any) error {
	return readProbeFile(path, maxProbeFileBytes, v)
}

func readProbeFile(path string, limit int64, v any) error {
	data, err := privateProbeBytes(path, limit)
	if err != nil {
		return err
	}
	return decodeProbeJSON(data, v)
}

func decodeProbeJSON(data []byte, v any) error {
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

func (r *ProbeReceipt) matches(execution, policy string) bool {
	return r.ExecutionID == execution && r.PolicySHA256 == policy && identifier.MatchString(r.ReceiptID) &&
		r.InputTokens >= 0 && r.OutputTokens >= 0 && r.ElapsedMillis > 0
}

func (r *ProbeReceipt) exceedsReservation(p *preflightPolicy) bool {
	return r.InputTokens > p.InputTokenCap || r.OutputTokens > p.OutputTokenCap || r.ElapsedMillis > int64(p.TimeoutSeconds)*1000
}

type probeBalance struct {
	tokens           int
	millis           int64
	overrunExecution string
}

func (l *probeLedger) balance(p *preflightPolicy) (probeBalance, error) {
	left := probeBalance{tokens: p.MaxTokens, millis: int64(p.MaxSeconds) * 1000}
	seenExecutions, seenReceipts := map[string]bool{}, map[string]bool{}
	if len(l.RevisionSHA256s) != 0 || l.SuccessorSHA256 != "" || len(l.Calls) > p.MaxCalls {
		return probeBalance{}, ErrInvalid
	}
	for _, c := range l.Calls {
		if c.ReservedAt != nil || c.Comparison != nil || len(c.BillingProofs) != 0 || c.Observation != nil || c.Billing != nil || !identifier.MatchString(c.Execution) || seenExecutions[c.Execution] {
			return probeBalance{}, ErrInvalid
		}
		seenExecutions[c.Execution] = true
		input, output, millis := p.InputTokenCap, p.OutputTokenCap, int64(p.TimeoutSeconds)*1000
		if c.Receipt == nil {
			if c.NoCompletion || input+output > left.tokens || millis > left.millis {
				return probeBalance{}, ErrInvalid
			}
		} else {
			r := c.Receipt
			if !r.matches(c.Execution, l.Policy) || seenReceipts[r.ReceiptID] {
				return probeBalance{}, ErrInvalid
			}
			seenReceipts[r.ReceiptID] = true
			input, output, millis = r.InputTokens, r.OutputTokens, r.ElapsedMillis
			// A receipt may exceed the entire integer-sized budget. Compare
			// each debit separately and keep the full values in the receipt.
			if left.overrunExecution == "" && (r.exceedsReservation(p) || input > left.tokens || output > left.tokens-input || millis > left.millis) {
				left.overrunExecution = c.Execution
			}
		}
		left.tokens -= min(left.tokens, input)
		left.tokens -= min(left.tokens, output)
		left.millis -= min(left.millis, millis)
	}
	return left, nil
}

func lockProbeState(directory, execution string) (io.Closer, error) {
	if !filepath.IsAbs(directory) || !identifier.MatchString(execution) {
		return nil, errors.New("absolute private directory and execution ID required")
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || !protectedfs.Private(directory, info) {
		return nil, errors.New("expected an existing private probe directory")
	}
	return lockWriter(filepath.Join(directory, "model-preflight.lock"))
}

func loadProbeLedger(path, policy string) (probeLedger, error) {
	var ledger probeLedger
	if err := readPreflight(path, &ledger); errors.Is(err, os.ErrNotExist) {
		ledger.Policy = policy
	} else if err != nil {
		return ledger, err
	} else if len(ledger.Calls) == 0 {
		return ledger, errors.New("invalid empty probe ledger")
	}
	if ledger.Policy != policy {
		return ledger, errors.New("saved probe budget belongs to a different policy")
	}
	return ledger, nil
}

// ModelPreflight durably reserves the shared fixture budget before its only send.
// On restart or an ambiguous result, another invocation can only read or reconcile
// that execution. The operator can supply a protected receipt from the local fixture.
func ModelPreflight(ctx context.Context, directory, execution, receiptFile string) (PreflightResult, error) {
	result := PreflightResult{Environment: "local-fixture", Execution: execution}
	lock, err := lockProbeState(directory, execution)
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
	ledger, err := loadProbeLedger(path, result.Policy)
	if err != nil {
		return result, err
	}
	left, err := ledger.balance(&p)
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
	result.OverrunExecution = left.overrunExecution
	result.ReservedTokens = p.InputTokenCap + p.OutputTokenCap
	result.ReservedMillis = int64(p.TimeoutSeconds) * 1000
	if call != nil && call.Receipt != nil {
		_ = result.settle(call, left.overrunExecution)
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
		if left.overrunExecution != "" {
			result.Status, result.ReservedTokens, result.ReservedMillis = "blocked_by_overrun", 0, 0
			return result, errProbeOverrun
		}
		if err := ctx.Err(); err != nil {
			return PreflightResult{}, err
		}
		if unresolved || len(ledger.Calls) >= p.MaxCalls || left.tokens < result.ReservedTokens || left.millis < result.ReservedMillis ||
			!time.Now().Add(time.Duration(p.TimeoutSeconds)*time.Second).Before(p.Expires) {
			return PreflightResult{}, errors.New("probe held by outstanding usage, expiry or budget")
		}
		ledger.Calls = append(ledger.Calls, probeCall{Execution: execution})
		call = &ledger.Calls[len(ledger.Calls)-1]
		if err := ledger.save(path); err != nil {
			return PreflightResult{}, err
		}
		observation, err := p.send(ctx, execution, result.Policy)
		if err != nil {
			return result, err
		}
		receipt, call.NoCompletion = observation.Receipt, observation.NoCompletion
	}
	if receipt != nil {
		if !receipt.matches(execution, result.Policy) || (call.Receipt != nil && *receipt != *call.Receipt) {
			return result, errors.New("receipt does not match the reserved probe")
		}
		if call.Receipt == nil {
			call.Receipt = receipt
			if left, err = ledger.balance(&p); err != nil {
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
	err = result.settle(call, left.overrunExecution)
	return result, err
}

func (p *preflightPolicy) send(ctx context.Context, execution, policy string) (*probeCall, error) {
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
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("probe returned HTTP %d; reservation retained", resp.StatusCode)
	}
	for _, name := range []string{"X-ARUN-Execution-ID", "X-ARUN-Policy-SHA256"} {
		if values := resp.Header.Values(name); len(values) > 0 && (len(values) != 1 || values[0] != req.Header.Get(name)) {
			return nil, errors.New("fixture response identity does not match the reserved probe; reservation retained")
		}
	}
	wire, err := readProbeResponse(resp.Body)
	if err != nil || wire.Model != p.Model || wire.Usage == nil {
		return nil, errors.New("incomplete probe response; reservation retained")
	}
	u := wire.Usage
	if u.Input == nil || u.Output == nil || u.Total == nil {
		return nil, errors.New("missing probe usage; reservation retained")
	}
	input, output := *u.Input, *u.Output
	if input < 0 || output < 0 || *u.Total != uint64(input)+uint64(output) {
		return nil, errors.New("invalid probe usage; reservation retained")
	}
	elapsed := max(1, (time.Since(start) + time.Millisecond - 1).Milliseconds())
	receipt := &ProbeReceipt{ExecutionID: execution, PolicySHA256: policy, ReceiptID: wire.ID, InputTokens: input, OutputTokens: output, ElapsedMillis: elapsed}
	// Usage and generation are independent. A refused or filtered completion
	// can carry authoritative usage even when it has no usable text.
	usable := input > 0 && output > 0 && wire.usable(resp.StatusCode)
	return &probeCall{Execution: execution, Receipt: receipt, NoCompletion: !usable}, nil
}

type probeResponse struct {
	ID      string          `json:"id"`
	Model   string          `json:"model"`
	Choices json.RawMessage `json:"choices"`
	Usage   *struct {
		Input  *int    `json:"prompt_tokens"`
		Output *int    `json:"completion_tokens"`
		Total  *uint64 `json:"total_tokens"`
	} `json:"usage"`
}

func readProbeResponse(body io.Reader) (*probeResponse, error) {
	var wire probeResponse
	if err := decodeProbeResponse(body, &wire); err != nil {
		return nil, err
	}
	return &wire, nil
}

func decodeProbeResponse(body io.Reader, wire any) error {
	data, err := io.ReadAll(io.LimitReader(body, maxProbeFileBytes+1))
	if err != nil || len(data) > maxProbeFileBytes || json.Unmarshal(data, wire) != nil {
		return errors.New("invalid model response")
	}
	return nil
}

func (wire *probeResponse) usable(status int) bool {
	var choices []struct {
		Message struct {
			Content string `json:"content"`
			Refusal string `json:"refusal"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	}
	return status == http.StatusOK && json.Unmarshal(wire.Choices, &choices) == nil && len(choices) > 0 &&
		strings.TrimSpace(choices[0].Message.Content) != "" && choices[0].Message.Refusal == "" && choices[0].FinishReason != "content_filter"
}
