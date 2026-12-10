package rdad

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

// These are operator-normalized limits backed by the pinned, protected evidence.
// They describe effective server-side limits across all backends for this key
// and route. A client timeout or a sampled token count cannot establish them.
type gatewayControls struct {
	Source           string `json:"source"`
	EvidenceSHA256   string `json:"evidenceSHA256"`
	InputTokenCap    int    `json:"inputTokenCap"`
	OutputTokenCap   int    `json:"outputTokenCap"`
	TimeoutSeconds   int    `json:"timeoutSeconds"`
	MaxAttempts      int    `json:"maxAttempts"`
	GPUCallMillisCap *int64 `json:"gpuCallMillisCap,omitempty"`
	GatewayID        string `json:"gatewayId,omitempty"`
	ModelVersion     string `json:"modelVersion,omitempty"`
	HarnessVersion   string `json:"harnessVersion,omitempty"`
	DataClass        string `json:"dataClass,omitempty"`
	ContextTokens    int    `json:"contextTokens,omitempty"`

	GatewayDeploymentID string `json:"gatewayDeploymentId,omitempty"`
}

type gatewayGrant struct {
	preflightPolicy
	Directory          string                `json:"directory"`
	WorkPackage        string                `json:"workPackage"`
	Executions         []string              `json:"executions"`
	Owner              string                `json:"owner"`
	Operator           string                `json:"operator"`
	ContractSHA256     string                `json:"contractSHA256"`
	Provider           string                `json:"provider"`
	KeyFile            string                `json:"keyFile"`
	ResolvedModel      string                `json:"resolvedModel,omitempty"`
	BillingCorrelation string                `json:"billingCorrelation"`
	BillingSource      string                `json:"billingSource"`
	Controls           gatewayControls       `json:"controls"`
	Pricing            probePricing          `json:"pricing"`
	Builder            *modelProposalBinding `json:"builder,omitempty"`
	RFC                *rfcModelBinding      `json:"rfc,omitempty"`
}

func (g *gatewayGrant) validate(dir, execution string, gateway modelGateway) error {
	return g.validateForRound(dir, execution, gateway, false)
}

func (g *gatewayGrant) validateForRound(dir, execution string, gateway modelGateway, final bool) error {
	purpose := ((g.WorkPackage == "WP-01" && g.Builder == nil) ||
		(g.WorkPackage == builderWP && g.Builder != nil && g.Builder.validate() == nil && gateway.responsesAPI())) && g.RFC == nil
	allowedExecution := slices.Contains(g.Executions, execution)
	validEnvironment := g.Environment == "rancher-desktop" || (final && g.Environment == "operations")
	if g.RFC != nil {
		approvedID := (!final && len(g.Executions) == 0) || (final && allowedExecution)
		purpose = g.WorkPackage == "RFC" && g.Builder == nil && g.RFC.valid() && gateway.responsesAPI() &&
			approvedID && (final || g.RFC.ProjectOwner == "")
		allowedExecution = rfcExecutionID.MatchString(execution)
		validEnvironment = validEnvironment || g.Environment == "operations"
	}
	if g.Directory != dir || filepath.Clean(dir) != dir || !purpose || !validEnvironment || !allowedExecution ||
		!identifier.MatchString(g.Goal) || !gatewayModelName.MatchString(g.Model) || (g.ResolvedModel != "" && !gatewayModelName.MatchString(g.ResolvedModel)) ||
		g.Expires.IsZero() || strings.TrimSpace(g.Owner) == "" || strings.TrimSpace(g.Operator) == "" || !sha256Text.MatchString(g.ContractSHA256) ||
		(g.BillingCorrelation != "exclusive_credential" && g.BillingCorrelation != "execution_policy" && g.BillingCorrelation != "period_only") ||
		strings.TrimSpace(g.BillingSource) == "" || len(g.Executions) > g.MaxCalls {
		return errors.New("expected a named environment grant for this purpose, directory, goal and execution")
	}
	seen := map[string]bool{}
	for _, id := range g.Executions {
		if !identifier.MatchString(id) || seen[id] {
			return errors.New("invalid approved execution list")
		}
		seen[id] = true
	}
	maxCalls, maxTokens := 4, 64000
	if g.Builder != nil {
		maxCalls = maxProbeApprovals
		if g.MaxCalls == buildFailureSlot {
			maxTokens = 92000 // The sixth-call succession must separately authorize this envelope.
		}
	}
	maxSeconds := 3600
	if final {
		maxCalls, maxTokens, maxSeconds = maxProbeApprovals+maxFinalModelCalls, 92000+64000, 7200
	}
	if err := g.validateCeilingsWithTime(maxCalls, maxTokens, maxSeconds); err != nil {
		return err
	}
	if err := gateway.validate(); err != nil {
		return err
	}
	if err := g.Pricing.validate(); err != nil {
		return err
	}
	c := g.Controls
	if strings.TrimSpace(c.Source) == "" || !sha256Text.MatchString(c.EvidenceSHA256) || c.MaxAttempts != 1 ||
		c.InputTokenCap < 1 || c.InputTokenCap > g.InputTokenCap || c.OutputTokenCap < 1 || c.OutputTokenCap > g.OutputTokenCap ||
		c.TimeoutSeconds < 1 || c.TimeoutSeconds > g.TimeoutSeconds {
		return errors.New("upstream limits must bound this fixed request, response, deadline and all attempts")
	}
	if c.GatewayDeploymentID != "" && (g.RFC == nil || (g.RFC.AdmissionSHA256 == "" && g.RFC.SelectionSHA256 == "") ||
		c.GatewayID == "" || c.HarnessVersion != RFCResponsesHarnessVersion || g.ResolvedModel == "" || g.ResolvedModel == g.Model ||
		!identifier.MatchString(c.GatewayDeploymentID) || c.ModelVersion != g.ResolvedModel+"@"+c.GatewayDeploymentID) {
		return errors.New("a LiteLLM deployment identity requires a pinned RFC Responses model version")
	}
	gpu := g.Pricing.GPUCallMillisCap
	if (gpu == nil) != (c.GPUCallMillisCap == nil) || (gpu != nil && (*c.GPUCallMillisCap < 0 || *c.GPUCallMillisCap > *gpu)) {
		return errors.New("missing or conflicting upstream allocated GPU limit")
	}
	return nil
}

func verifyProbeEvidence(directory, name, digest string) error {
	_, err := probeEvidenceBytes(directory, name, digest)
	return err
}

func probeEvidenceBytes(directory, name, digest string) ([]byte, error) {
	return probeEvidenceLimited(directory, name, digest, maxProbeFileBytes)
}

func probeEvidenceLimited(directory, name, digest string, limit int64) ([]byte, error) {
	b, err := privateProbeBytes(filepath.Join(directory, name), limit)
	if err != nil || len(b) == 0 {
		return nil, errors.New("private probe evidence unavailable")
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, errors.New("private probe evidence digest mismatch")
	}
	return b, nil
}

type gatewayTokens struct {
	Input                 *int    `json:"inputTokens,omitempty"`
	Output                *int    `json:"outputTokens,omitempty"`
	Total                 *uint64 `json:"totalTokens,omitempty"`
	CachedInputTokens     *int    `json:"cachedInputTokens,omitempty"`
	CacheWriteInputTokens *int    `json:"cacheWriteInputTokens,omitempty"`
	ReasoningOutputTokens *int    `json:"reasoningOutputTokens,omitempty"`
}

// No generated text, upstream error body, key or HTTP request is persisted.
type gatewayObservation struct {
	ResponseStatus   string         `json:"responseStatus,omitempty"`
	IncompleteReason string         `json:"incompleteReason,omitempty"`
	HTTPStatus       int            `json:"httpStatus,omitempty"`
	GatewayCallID    string         `json:"gatewayCallId,omitempty"`
	CompletionID     string         `json:"completionId,omitempty"`
	Model            string         `json:"model,omitempty"`
	Usage            *gatewayTokens `json:"usage,omitempty"`
	ElapsedMillis    int64          `json:"elapsedMillis"`
	Determinate      bool           `json:"determinate"`
	Usable           bool           `json:"usable"`
	ProposalSHA256   string         `json:"proposalSHA256,omitempty"`
	RFCDraftSHA256   string         `json:"rfcDraftSHA256,omitempty"`

	GatewayDeploymentID string `json:"gatewayDeploymentId,omitempty"`
}

// A record is installed in the grant directory by its authenticated operator
// after inspecting an independent, correlated upstream billing or meter line.
type gatewayBilling struct {
	BudgetApprovalSHA256 string     `json:"budgetApprovalSHA256,omitempty"`
	ExecutionID          string     `json:"executionId"`
	PolicySHA256         string     `json:"policySHA256"`
	Attribution          string     `json:"attribution"`
	UpstreamIsolationRef string     `json:"upstreamIsolationRef,omitempty"`
	WindowStart          *time.Time `json:"windowStart,omitempty"`
	WindowEnd            *time.Time `json:"windowEnd,omitempty"`
	EvidenceSHA256       string     `json:"evidenceSHA256"`
	LineID               string     `json:"lineId"`
	Source               string     `json:"source"`
	TariffVersion        string     `json:"tariffVersion"`
	Currency             string     `json:"currency"`
	GatewayCallID        string     `json:"gatewayCallId,omitempty"`
	CompletionID         string     `json:"completionId,omitempty"`
	Input                *int       `json:"inputTokens"`
	Output               *int       `json:"outputTokens"`
	AmountMicros         *big.Int   `json:"amountMicros"`
	GPUMillis            *int64     `json:"gpuMillis,omitempty"`
	ElapsedMillis        *int64     `json:"elapsedMillis,omitempty"`
}

func (b *gatewayBilling) matches(g *gatewayGrant, call *probeCall, digest string) bool {
	if b.Attribution != "single_key_day" && b.BudgetApprovalSHA256 != "" {
		return false
	}
	if b.ExecutionID != call.Execution || b.PolicySHA256 != digest || !identifier.MatchString(b.LineID) || !sha256Text.MatchString(b.EvidenceSHA256) || b.Source != g.BillingSource ||
		b.TariffVersion != g.Pricing.Version || b.Currency != g.Pricing.Currency || b.AmountMicros == nil || b.AmountMicros.Sign() < 0 ||
		(b.Input != nil && *b.Input < 0) || (b.Output != nil && *b.Output < 0) || (b.CompletionID != "" && !g.validCompletionID(b.CompletionID)) || (b.GatewayCallID != "" && !identifier.MatchString(b.GatewayCallID)) ||
		(g.Pricing.GPUCallMillisCap == nil && b.GPUMillis != nil) || (b.GPUMillis != nil && *b.GPUMillis < 0) ||
		(b.ElapsedMillis != nil && *b.ElapsedMillis <= 0) {
		return false
	}
	o := call.Observation
	switch b.Attribution {
	case "individual":
		if b.WindowStart != nil || b.WindowEnd != nil || b.UpstreamIsolationRef != "" {
			return false
		}
		// Either identifier can join to an independent line. A declared
		// identifier cannot contradict the corresponding observed value.
		matched := o != nil && ((o.CompletionID != "" && b.CompletionID == o.CompletionID) || (o.GatewayCallID != "" && b.GatewayCallID == o.GatewayCallID))
		if !matched && (g.BillingCorrelation != "execution_policy" || (o != nil && (o.CompletionID != "" || o.GatewayCallID != ""))) {
			return false
		}

	case "attributed_window", "period_comparison", "single_key_day":
		if call.ReservedAt == nil || b.WindowStart == nil || b.WindowEnd == nil || b.WindowStart.After(*call.ReservedAt) ||
			!b.WindowEnd.After(*b.WindowStart) || b.WindowEnd.Before(*call.ReservedAt) {
			return false
		}
		if o != nil && b.WindowEnd.Sub(*call.ReservedAt).Milliseconds() < o.ElapsedMillis {
			return false
		}
		if b.Attribution == "period_comparison" {
			return true
		}
		if b.Attribution == "single_key_day" {
			if g.BillingCorrelation != "period_only" || !sha256Text.MatchString(b.BudgetApprovalSHA256) || b.CompletionID != "" || b.GatewayCallID != "" || b.UpstreamIsolationRef != "" {
				return false
			}
		} else if g.BillingCorrelation != "exclusive_credential" || strings.TrimSpace(b.UpstreamIsolationRef) == "" {
			return false
		}
		if b.ElapsedMillis != nil && b.WindowEnd.Sub(*call.ReservedAt).Milliseconds() < *b.ElapsedMillis {
			return false
		}
	default:
		return false
	}
	if o == nil {
		return true
	}
	if (b.CompletionID != "" && o.CompletionID != "" && b.CompletionID != o.CompletionID) || (b.GatewayCallID != "" && o.GatewayCallID != "" && b.GatewayCallID != o.GatewayCallID) {
		return false
	}
	u := o.Usage
	if u == nil {
		return true
	}
	if b.Input != nil && u.Input != nil && *b.Input != *u.Input {
		return false
	}
	if b.Output != nil && u.Output != nil && *b.Output != *u.Output {
		return false
	}
	input, output := u.Input, u.Output
	if b.Input != nil {
		input = b.Input
	}
	if b.Output != nil {
		output = b.Output
	}
	return input == nil || output == nil || u.agrees(*input, *output)
}

func (u *gatewayTokens) agrees(input, output int) bool {
	if input < 0 || output < 0 {
		return false
	}
	return u.Total == nil || *u.Total == uint64(input)+uint64(output)
}

// Keep previously observed facts immutable while allowing a later operator
// record to fill missing counters. Its new provenance digest is retained.
func (b *gatewayBilling) extends(old *gatewayBilling) bool {
	prior := *b
	prior.EvidenceSHA256 = old.EvidenceSHA256
	if old.Input == nil {
		prior.Input = nil
	}
	if old.Output == nil {
		prior.Output = nil
	}
	if old.ElapsedMillis == nil {
		prior.ElapsedMillis = nil
	}
	if old.GPUMillis == nil {
		prior.GPUMillis = nil
	}
	return reflect.DeepEqual(&prior, old)
}

func (g *gatewayGrant) observe(ctx context.Context, gateway modelGateway, execution, digest, prompt string) (obs *gatewayObservation, output string) {
	start := time.Now()
	obs = new(gatewayObservation)
	defer func() { obs.ElapsedMillis = max(1, (time.Since(start) + time.Millisecond - 1).Milliseconds()) }()
	ctx, cancel := context.WithDeadline(ctx, minTime(start.Add(time.Duration(g.TimeoutSeconds)*time.Second), g.Expires))
	defer cancel()
	resp, err := gateway.send(ctx, g.Model, execution, digest, g.OutputTokenCap, prompt)
	if err != nil {
		return obs, ""
	}
	defer resp.Body.Close()
	obs.HTTPStatus = resp.StatusCode

	for name, want := range map[string]string{"X-ARUN-Execution-ID": execution, "X-ARUN-Policy-SHA256": digest} {
		if values := resp.Header.Values(name); len(values) != 0 && (len(values) != 1 || values[0] != want) {
			return obs, ""
		}
	}
	if values := resp.Header.Values("X-LiteLLM-Call-ID"); len(values) == 1 && identifier.MatchString(values[0]) {
		obs.GatewayCallID = values[0]
	}
	if g.Controls.GatewayDeploymentID != "" {
		if values := resp.Header.Values("X-LiteLLM-Model-ID"); len(values) == 1 && identifier.MatchString(values[0]) {
			obs.GatewayDeploymentID = values[0]
		}
	}
	if gateway.responsesAPI() {
		return obs, g.readResponsesObservation(resp.Body, obs)
	}
	wire, err := readProbeResponse(resp.Body)
	if err != nil {
		return obs, ""
	}
	if identifier.MatchString(wire.ID) {
		obs.CompletionID = wire.ID
	}
	if gatewayModelName.MatchString(wire.Model) {
		obs.Model = wire.Model
	}
	u := wire.Usage
	if u != nil {
		usage := &gatewayTokens{Total: u.Total}
		if u.Input != nil && *u.Input >= 0 {
			usage.Input = u.Input
		}
		if u.Output != nil && *u.Output >= 0 {
			usage.Output = u.Output
		}
		if usage.Input != nil || usage.Output != nil || usage.Total != nil {
			obs.Usage = usage
		}
	}
	expected := g.expectedModel()
	obs.Determinate = obs.CompletionID != "" && obs.Model == expected
	obs.Usable = obs.Determinate && wire.usable(resp.StatusCode)
	return obs, ""
}

// LiteLLM wraps a Responses ID as resp_ followed by standard base64
// (including +, / and padding). It is opaque and never used as a file path.
var wrappedResponseID = regexp.MustCompile(`^resp_[A-Za-z0-9_+/=-]+$`)

func (g *gatewayGrant) validCompletionID(id string) bool {
	return identifier.MatchString(id) || ((modelGateway{Endpoint: g.Endpoint}).responsesAPI() && len(id) <= 1024 && wrappedResponseID.MatchString(id))
}

// readResponsesObservation extracts the Responses API identity and counters even
// when no usable message was generated. All provider text stays in memory.
func (g *gatewayGrant) readResponsesObservation(body io.Reader, o *gatewayObservation) string {
	var wire struct {
		Object            string          `json:"object"`
		ID                string          `json:"id"`
		Model             string          `json:"model"`
		Status            string          `json:"status"`
		Usage             json.RawMessage `json:"usage"`
		Output            json.RawMessage `json:"output"`
		Error             json.RawMessage `json:"error"`
		IncompleteDetails json.RawMessage `json:"incomplete_details"`
	}
	var err error
	if g.Builder == nil {
		err = decodeProbeResponse(body, &wire)
	} else {
		const maxBuilderWire = 8 << 20
		var raw []byte
		raw, err = io.ReadAll(io.LimitReader(body, maxBuilderWire+1))
		if err == nil && (len(raw) > maxBuilderWire || json.Unmarshal(raw, &wire) != nil) {
			err = ErrInvalid
		}
	}
	if err != nil || wire.Object != "response" {
		return ""
	}
	if g.validCompletionID(wire.ID) {
		o.CompletionID = wire.ID
	}
	if gatewayModelName.MatchString(wire.Model) {
		o.Model = wire.Model
	}
	o.Usage = responsesUsage(wire.Usage)
	switch wire.Status {
	case "failed", "cancelled", "incomplete", "completed": //nolint:misspell // Exact Responses API wire spelling.
		o.ResponseStatus = wire.Status
		o.Determinate = o.CompletionID != "" && g.matchesResponseModel(o)
	case "in_progress", "queued":
		o.ResponseStatus = wire.Status
	}
	if wire.Status == "incomplete" {
		var info struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(wire.IncompleteDetails, &info) == nil && (info.Reason == "max_output_tokens" || info.Reason == "content_filter") {
			o.IncompleteReason = info.Reason
		}
	}
	complete := o.Determinate && o.HTTPStatus == http.StatusOK && wire.Status == "completed" &&
		(len(wire.Error) == 0 || string(wire.Error) == "null") && (len(wire.IncompleteDetails) == 0 || string(wire.IncompleteDetails) == "null")
	if !complete {
		return ""
	}
	answer := responsesAssistantText(wire.Output, g.Builder != nil)
	o.Usable = answer != ""
	return answer
}

func responsesUsage(raw json.RawMessage) *gatewayTokens {
	// Decode counters independently. A missing or malformed counter cannot
	// turn into zero or erase another measured counter in the same response.
	var usage struct {
		Input         json.RawMessage `json:"input_tokens"`
		Output        json.RawMessage `json:"output_tokens"`
		Total         json.RawMessage `json:"total_tokens"`
		InputDetails  json.RawMessage `json:"input_tokens_details"`
		OutputDetails json.RawMessage `json:"output_tokens_details"`
	}
	if json.Unmarshal(raw, &usage) != nil {
		return nil
	}
	counters := &gatewayTokens{Input: responseCounter(usage.Input, nil), Output: responseCounter(usage.Output, nil)}
	var total *uint64
	if json.Unmarshal(usage.Total, &total) == nil {
		counters.Total = total
	}
	var input struct {
		Cached  json.RawMessage `json:"cached_tokens"`
		Written json.RawMessage `json:"cache_write_tokens"`
	}
	if json.Unmarshal(usage.InputDetails, &input) == nil {
		counters.CachedInputTokens = responseCounter(input.Cached, counters.Input)
		counters.CacheWriteInputTokens = responseCounter(input.Written, counters.Input)
	}
	var output struct {
		Reasoning json.RawMessage `json:"reasoning_tokens"`
	}
	if json.Unmarshal(usage.OutputDetails, &output) == nil {
		counters.ReasoningOutputTokens = responseCounter(output.Reasoning, counters.Output)
	}
	if *counters == (gatewayTokens{}) {
		return nil
	}
	return counters
}

func responseCounter(raw json.RawMessage, total *int) *int {
	var count *int
	if json.Unmarshal(raw, &count) != nil || count == nil || *count < 0 || (total != nil && *count > *total) {
		return nil
	}
	return count
}

func responsesAssistantText(raw json.RawMessage, proposal bool) string {
	var items []struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		Status  string          `json:"status"`
		Phase   string          `json:"phase"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return ""
	}
	answer := ""
	for _, item := range items {
		if item.Status == "incomplete" || item.Status == "in_progress" || item.Status == "failed" {
			return ""
		}
		if item.Type != "message" {
			if proposal && item.Type != "reasoning" {
				return ""
			}
			continue
		}
		if item.Role != "assistant" || item.Status != "completed" {
			return ""
		}
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(item.Content, &parts) != nil {
			return ""
		}
		for _, part := range parts {
			if part.Type == "refusal" {
				return ""
			}
			if part.Type == "output_text" && (item.Phase == "" || item.Phase == "final_answer") && strings.TrimSpace(part.Text) != "" {
				if proposal && answer != "" {
					return ""
				}
				answer = part.Text
			}
		}
	}
	return answer
}

func (g *gatewayGrant) expectedModel() string {
	if g.ResolvedModel != "" {
		return g.ResolvedModel
	}
	return g.Model
}

// A gateway can return the requested alias even when it selected the pinned
// deployment. Keep its original model, call ID and deployment ID as evidence.
func (g *gatewayGrant) matchesResponseModel(o *gatewayObservation) bool {
	expected := g.expectedModel()
	if g.Controls.GatewayDeploymentID == "" {
		return o.Model == expected
	}
	return o.GatewayDeploymentID == g.Controls.GatewayDeploymentID && o.GatewayCallID != "" &&
		(o.Model == expected || o.Model == g.Model)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

type gatewayBalance struct {
	probeBalance
	cost           int64
	gpu            int64
	pending        bool
	routeViolation string
}

// Each unknown dimension keeps its original reservation. A billing period
// comparison never participates in the debit calculation.
type gatewayUsage struct {
	input, output *int
	millis, gpu   *int64
	tariff        *big.Int
}

func (g *gatewayGrant) usage(c *probeCall) gatewayUsage {
	var m gatewayUsage
	o := c.Observation
	if o != nil {
		if o.Usage != nil {
			m.input, m.output = o.Usage.Input, o.Usage.Output
		}
		if o.Determinate {
			m.millis = &o.ElapsedMillis
		}
	}
	b := c.Billing
	if b != nil {
		if b.Input != nil {
			m.input = b.Input
		}
		if b.Output != nil {
			m.output = b.Output
		}
		if b.ElapsedMillis != nil {
			v := *b.ElapsedMillis
			if o != nil {
				v = max(v, o.ElapsedMillis)
			}
			m.millis = &v
		}
		m.gpu = b.GPUMillis
	}
	if m.input != nil && m.output != nil && (o == nil || o.Usage == nil || o.Usage.agrees(*m.input, *m.output)) {
		m.tariff, _ = g.Pricing.estimate(*m.input, *m.output, m.gpu)
	}
	return m
}

type probeGoalBalance struct {
	RemainingCalls      int    `json:"remainingCalls"`
	RemainingTokens     int    `json:"remainingTokens"`
	RemainingMillis     int64  `json:"remainingMillis"`
	RemainingCostMicros int64  `json:"remainingCostMicros"`
	RemainingGPUMillis  *int64 `json:"remainingGpuMillis,omitempty"`
}

func (l *probeLedger) gatewayBalance(history probeHistory) (gatewayBalance, error) {
	latest := history.latest()
	goal := latest.grant
	left := gatewayBalance{probeBalance: probeBalance{tokens: goal.MaxTokens, millis: int64(goal.MaxSeconds) * 1000}, cost: *goal.Pricing.MaxCostMicros}
	if goal.Pricing.GPUGoalMillisCap != nil {
		left.gpu = *goal.Pricing.GPUGoalMillisCap
	}
	if len(l.Calls) > goal.MaxCalls {
		return left, ErrInvalid
	}
	seenExecutions, seenLines, billedCompletions := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var rfcSource string
	var windowEnd *time.Time
	var priorCall *probeCall
	var priorElapsed int64
	for i := range l.Calls {
		c := &l.Calls[i]
		approval := history.forExecution(c.Execution)
		if approval == nil {
			return left, ErrInvalid
		}
		g, reserve, digest := approval.grant, approval.reserve, approval.digest
		previous := approval != latest
		gpuCap := int64(0)
		if g.Pricing.GPUCallMillisCap != nil {
			gpuCap = *g.Pricing.GPUCallMillisCap
		}
		if c.ReservedAt == nil || c.ReservedAt.IsZero() || seenExecutions[c.Execution] || c.Receipt != nil || c.NoCompletion {
			return left, ErrInvalid
		}
		seenExecutions[c.Execution] = true
		if g.RFC != nil {
			if !sha256Text.MatchString(c.RFCSourceSHA256) || (rfcSource != "" && rfcSource != c.RFCSourceSHA256) ||
				(g.RFC.SourceSHA256 != "" && g.RFC.SourceSHA256 != c.RFCSourceSHA256) {
				return left, ErrInvalid
			}
			rfcSource = c.RFCSourceSHA256
		} else if c.RFCSourceSHA256 != "" {
			return left, ErrInvalid
		}
		if windowEnd != nil && c.ReservedAt.Before(*windowEnd) {
			return left, errors.New("another execution falls inside an attributed billing window")
		}
		if c.Comparison != nil && (c.Comparison.Attribution != "period_comparison" || !c.Comparison.matches(g, c, digest)) {
			return left, ErrInvalid
		}
		b, o := c.Billing, c.Observation
		if o != nil && (o.ElapsedMillis <= 0 || (o.CompletionID != "" && !g.validCompletionID(o.CompletionID)) || (o.Model != "" && !gatewayModelName.MatchString(o.Model))) {
			return left, ErrInvalid
		}
		if o != nil && o.ProposalSHA256 != "" &&
			(g.Builder == nil || !o.Usable || !sha256Text.MatchString(o.ProposalSHA256)) {
			return left, ErrInvalid
		}
		if o != nil && o.RFCDraftSHA256 != "" &&
			(g.RFC == nil || !o.Usable || !sha256Text.MatchString(o.RFCDraftSHA256)) {
			return left, ErrInvalid
		}
		if b != nil {
			if b.Attribution == "period_comparison" || !b.matches(g, c, digest) || seenLines[b.LineID] {
				return left, ErrInvalid
			}
			id := b.CompletionID
			if o != nil && o.CompletionID != "" {
				id = o.CompletionID
			}
			if id != "" && billedCompletions[id] {
				return left, ErrInvalid
			}
			billedCompletions[id], seenLines[b.LineID] = true, true
			if b.Attribution == "attributed_window" {
				if (windowEnd != nil && b.WindowStart.Before(*windowEnd)) || (priorCall != nil && b.WindowStart.Sub(*priorCall.ReservedAt).Milliseconds() < priorElapsed) {
					return left, errors.New("upstream attribution windows overlap")
				}
				windowEnd = b.WindowEnd
			}
		}
		m := g.usage(c)
		input, output, millis, gpu, cost := g.InputTokenCap, g.OutputTokenCap, int64(g.TimeoutSeconds)*1000, gpuCap, big.NewInt(reserve)
		if b != nil {
			cost = b.AmountMicros
		}
		if m.input != nil {
			input = *m.input
		}
		if m.output != nil {
			output = *m.output
		}
		if m.millis != nil {
			millis = *m.millis
		}
		if m.gpu != nil {
			gpu = *m.gpu
		}
		if input < 0 || output < 0 || millis < 0 {
			return left, ErrInvalid
		}
		if b == nil || m.tariff == nil || m.millis == nil {
			// Terminal refusal has separate evidence and a single approved
			// successor. Its entire pending reservation still debits the goal.
			left.pending = left.pending || !previous
			if b == nil {
				input = max(input, g.InputTokenCap)
				output = max(output, g.OutputTokenCap)
				millis = max(millis, int64(g.TimeoutSeconds)*1000)
				gpu = max(gpu, gpuCap)
			}
		}
		excess := input > g.InputTokenCap || output > g.OutputTokenCap || millis > int64(g.TimeoutSeconds)*1000 || gpu > gpuCap || cost.Cmp(big.NewInt(reserve)) > 0 ||
			input > left.tokens || output > left.tokens-input || millis > left.millis || gpu > left.gpu || cost.Cmp(big.NewInt(left.cost)) > 0
		if b != nil {
			excess = excess || (m.tariff != nil && b.AmountMicros.Cmp(m.tariff) > 0) || (b.ElapsedMillis != nil && *b.ElapsedMillis > int64(g.Controls.TimeoutSeconds)*1000) ||
				(b.GPUMillis != nil && *b.GPUMillis > *g.Controls.GPUCallMillisCap)
		}
		excess = excess || (m.input != nil && *m.input > g.Controls.InputTokenCap) || (m.output != nil && *m.output > g.Controls.OutputTokenCap)
		if o != nil {
			excess = excess || o.ElapsedMillis > int64(g.TimeoutSeconds)*1000
			if o.Usage != nil && o.Usage.Total != nil {
				total := *o.Usage.Total
				excess = excess || total > math.MaxInt || int(total) > g.Controls.InputTokenCap+g.Controls.OutputTokenCap
			}
			if o.Model != "" && !g.matchesResponseModel(o) && left.routeViolation == "" {
				left.routeViolation = c.Execution
			}
		}
		if excess && left.overrunExecution == "" {
			left.overrunExecution = c.Execution
		}
		priorCall, priorElapsed = c, millis
		left.tokens -= min(left.tokens, input)
		left.tokens -= min(left.tokens, output)
		left.millis -= min(left.millis, millis)
		left.gpu -= min(left.gpu, gpu)
		if cost.Cmp(big.NewInt(left.cost)) >= 0 {
			left.cost = 0
		} else {
			left.cost -= cost.Int64()
		}
	}
	return left, nil
}

var errAwaitingBilling = errors.New("usage or independent billing remains outstanding; reservation retained")

func gatewayResult(g *gatewayGrant, digest, execution string, left gatewayBalance, call *probeCall, reserve int64) (PreflightResult, error) {
	r := PreflightResult{Environment: g.Environment, Execution: execution, Policy: digest, Currency: g.Pricing.Currency, OverrunExecution: left.overrunExecution, RouteViolationExecution: left.routeViolation}
	if call == nil {
		if left.overrunExecution != "" {
			r.Status = "blocked_by_overrun"
			return r, errProbeOverrun
		}
		if left.routeViolation != "" {
			r.Status = "blocked_by_route"
			return r, errors.New("confirmed model differs from the approved route; new calls blocked")
		}
		return r, nil
	}
	r.Observation, r.Billing, r.Comparison, r.ReservedAt = call.Observation, call.Billing, call.Comparison, call.ReservedAt
	r.Connectivity = "unknown"
	if o := call.Observation; o != nil && o.Determinate {
		r.Connectivity = "failed"
		if o.Usable {
			r.Connectivity = "confirmed"
		}
	}
	m := g.usage(call)
	if m.tariff != nil {
		r.EstimatedCostMicros = m.tariff.String()
	}
	r.Accounting = "reconciled"
	if call.Billing == nil {
		r.Accounting, r.Status = "actual_cost_unknown", "awaiting_billing"
		r.ReservedTokens, r.ReservedMillis = g.InputTokenCap+g.OutputTokenCap, int64(g.TimeoutSeconds)*1000
		r.ReservedCostMicros, r.ReservedGPUMillis = &reserve, g.Pricing.GPUCallMillisCap
	} else {
		r.NoCompletion = r.Connectivity != "confirmed" && (r.Connectivity == "failed" || (m.input != nil && *m.input == 0) || (m.output != nil && *m.output == 0))
		if m.tariff == nil || m.millis == nil {
			r.Accounting = "usage_incomplete"
			if m.input == nil {
				r.ReservedTokens += g.InputTokenCap
			}
			if m.output == nil {
				r.ReservedTokens += g.OutputTokenCap
			}
			if m.millis == nil {
				r.ReservedMillis = int64(g.TimeoutSeconds) * 1000
			}
			if m.gpu == nil {
				r.ReservedGPUMillis = g.Pricing.GPUCallMillisCap
			}
		}
	}
	switch {
	case left.overrunExecution == execution:
		r.Status = "over_budget"
		return r, errProbeOverrun
	case left.routeViolation == execution:
		r.Status = "route_mismatch"
		return r, errors.New("observed response model differs from approved route")
	case call.Billing == nil:
		return r, errAwaitingBilling
	case r.Accounting == "usage_incomplete":
		r.Status = "awaiting_usage"
		return r, errAwaitingBilling
	case r.NoCompletion:
		r.Status = "no_completion"
		return r, errors.New("billing reconciled; no usable model completion")
	case r.Observation == nil || !r.Observation.Usable:
		r.Status = "completion_unknown"
		return r, errors.New("billing reconciled; model completion unconfirmed")
	default:
		r.Status = "settled"
		return r, nil
	}
}

// ModelGatewayPreflight is the explicit, single-writer WP-01 real-model entry.
// The same persistent ledger is used for every allowed execution in this goal.
func ModelGatewayPreflight(ctx context.Context, directory, execution, billingFile string) (PreflightResult, error) {
	return modelGatewayPreflight(ctx, directory, execution, billingFile, nil)
}

func modelGatewayPreflight(ctx context.Context, directory, execution, billingFile string, roots *x509.CertPool) (PreflightResult, error) {
	return modelGatewayPreflightMode(ctx, directory, execution, billingFile, roots, false)
}

// InspectModelGatewayPreflight reads the same locked state and budget without sending.
func InspectModelGatewayPreflight(ctx context.Context, directory, execution string) (PreflightResult, error) {
	return modelGatewayPreflightMode(ctx, directory, execution, "", nil, true)
}

func modelGatewayPreflightMode(ctx context.Context, directory, execution, billingFile string, roots *x509.CertPool, inspect bool) (PreflightResult, error) {
	return runApprovedGateway(ctx, directory, execution, billingFile, roots, inspect, false)
}

// ModelGatewayProposal obtains a Builder proposal under the same goal ledger as
// the fixed probe. Inspection never sends or publishes an edit proposal.
func ModelGatewayProposal(ctx context.Context, directory, execution, billingFile string, inspect bool, authorize ModelProposalAuthorizer) (PreflightResult, error) {
	return runGateway(ctx, directory, execution, billingFile, nil, inspect, true, nil, authorize)
}

func runApprovedGateway(ctx context.Context, directory, execution, billingFile string, roots *x509.CertPool, inspect, builder bool) (PreflightResult, error) {
	return runGateway(ctx, directory, execution, billingFile, roots, inspect, builder, nil, nil)
}

func gatewayExecutionFits(g, goal *gatewayGrant, left gatewayBalance, calls int, reserve int64, deadline time.Time) bool {
	return calls < goal.MaxCalls && left.tokens >= g.InputTokenCap+g.OutputTokenCap && left.millis >= int64(g.TimeoutSeconds)*1000 &&
		left.cost >= reserve && (g.Pricing.GPUCallMillisCap == nil || left.gpu >= *g.Pricing.GPUCallMillisCap) && deadline.Before(g.Expires)
}

func runGateway(ctx context.Context, directory, execution, billingFile string, roots *x509.CertPool, inspect, builder bool, rfc *rfcModelJob, authorizeProposal ModelProposalAuthorizer) (PreflightResult, error) {
	var empty PreflightResult
	if inspect && billingFile != "" {
		return empty, errors.New("inspection cannot import billing")
	}
	lock, err := lockProbeState(directory, execution)
	if err != nil {
		return empty, err
	}
	defer lock.Close()
	path := filepath.Join(directory, modelLedgerFile)
	var ledger probeLedger
	// There is a bounded billing record per execution. JSON escaping when
	// re-encoding operator source text can expand each input byte sixfold.
	rawLedger, err := privateProbeBytes(path, maxProbeLedgerBytes)
	if err != nil || decodeProbeJSON(rawLedger, &ledger) != nil || ledger.Calls == nil {
		return empty, errors.New("existing private goal ledger required")
	}
	history, round, err := loadModelGatewayHistory(directory, execution, &ledger, rfc != nil, rawLedger, false)
	if err != nil {
		return empty, err
	}
	approval := history.forExecution(execution)
	if approval == nil {
		return empty, errors.New("execution absent from the approved grant history")
	}
	latest := history.latest()
	goal := latest.grant
	g, digest, reserve := approval.grant, approval.digest, approval.reserve
	if builder != (g.Builder != nil) || (g.RFC != nil) != (rfc != nil) {
		return empty, errors.New("gateway execution belongs to a different work purpose")
	}
	if rfc != nil {
		if err := rfc.validateGrant(g); err != nil {
			return empty, err
		}
	}
	gateway := modelGateway{Provider: g.Provider, Endpoint: g.Endpoint, KeyFile: g.KeyFile, roots: roots}
	left, err := ledger.gatewayBalance(history)
	if err != nil {
		return empty, err
	}
	describe := func(call *probeCall) (PreflightResult, error) {
		result, err := gatewayResult(g, digest, execution, left, call, reserve)
		result.GoalBalance = &probeGoalBalance{RemainingCalls: goal.MaxCalls - len(ledger.Calls), RemainingTokens: left.tokens, RemainingMillis: left.millis, RemainingCostMicros: left.cost}
		if goal.Pricing.GPUCallMillisCap != nil {
			gpu := left.gpu
			result.GoalBalance.RemainingGPUMillis = &gpu
		}
		if approval != latest && !approval.final {
			result.Connectivity = "failed"
		}
		return result, err
	}
	var call *probeCall
	for i := range ledger.Calls {
		if ledger.Calls[i].Execution == execution {
			call = &ledger.Calls[i]
			break
		}
	}
	if rfc != nil {
		rfc.outcome.Reserved = call != nil
		if err := rfc.checkClaims(&ledger); err != nil {
			return empty, err
		}
	}
	if rfc != nil && !rfc.accounting {
		for _, saved := range ledger.Calls {
			if saved.RFCSourceSHA256 != "" && saved.RFCSourceSHA256 != rfc.input.SourceSHA256 {
				return empty, errors.New("RFC budget already belongs to a different source issue snapshot")
			}
		}
	}
	result, statusErr := describe(call)
	var job *modelProposalJob
	deliver := func() (PreflightResult, error) {
		if rfc != nil && call != nil {
			rfc.outcome.Determinate = call.Observation != nil && call.Observation.Determinate
			if !rfc.accounting && call.Observation != nil && call.Observation.RFCDraftSHA256 != "" && left.overrunExecution == "" &&
				left.routeViolation == "" && ctx.Err() == nil && time.Now().Before(g.Expires) {
				if approval.final {
					if err := round.verifyTarget(g, approval.candidate); err != nil {
						return result, err
					}
				}
				draft, err := rfc.readDraft(call.Observation.RFCDraftSHA256)
				if err != nil {
					return result, err
				}
				rfc.outcome.Draft = draft
			}
			return result, statusErr
		}
		if !builder || call == nil || call.Observation == nil || call.Observation.ProposalSHA256 == "" ||
			left.overrunExecution != "" || left.routeViolation != "" || (approval != latest && !approval.final) ||
			ctx.Err() != nil || !time.Now().Before(g.Expires) {
			return result, statusErr
		}
		if approval.final {
			if err := round.verifyTarget(g, approval.candidate); err != nil {
				return result, err
			}
		}
		current, err := loadModelProposal(g, execution, digest)
		if err != nil {
			return result, err
		}
		if err := current.deliver(call.Observation.ProposalSHA256); err != nil {
			if errors.Is(err, ErrProposalPending) {
				result.Status = "awaiting_web_assets"
			}
			return result, err
		}
		return result, statusErr
	}
	if inspect && call != nil {
		if rfc != nil && !rfc.accounting {
			return deliver()
		}
		return result, nil
	}
	if rfc != nil && rfc.accounting && call == nil {
		return empty, errors.New("RFC accounting needs an existing reservation")
	}
	if billingFile != "" {
		if (round != nil && ledger.FinalRoundSHA256 == "") ||
			(round == nil && len(history) > 1 && ledger.approvalDigest(len(history)) == "") {
			return result, errors.New("the successor pins this initial ledger; reconcile after its reservation or withdraw the unconsumed successor")
		}
		if call == nil || !filepath.IsLocal(billingFile) || filepath.Base(billingFile) != billingFile {
			return result, errors.New("expected reserved execution and private billing record filename in the grant directory")
		}
		var bill gatewayBilling
		if err := readPreflight(filepath.Join(directory, billingFile), &bill); err != nil {
			return result, err
		}
		if !bill.matches(g, call, digest) || (bill.WindowEnd != nil && bill.WindowEnd.After(time.Now())) {
			return result, errors.New("independent record conflicts with reservation or observation")
		}
		target := &call.Billing
		if bill.Attribution == "period_comparison" {
			target = &call.Comparison
		}
		if prior := *target; prior != nil {
			if reflect.DeepEqual(prior, &bill) {
				return deliver()
			}
			if target == &call.Comparison || !bill.extends(prior) {
				return result, errors.New("independent record conflicts with stored evidence")
			}
			// Additional evidence must add an actual missing measurement.
			enriched := (prior.Input == nil && bill.Input != nil) || (prior.Output == nil && bill.Output != nil) || (prior.ElapsedMillis == nil && bill.ElapsedMillis != nil) || (prior.GPUMillis == nil && bill.GPUMillis != nil)
			if !enriched {
				return result, errors.New("changed evidence does not add a missing measurement")
			}
			call.BillingProofs = append(call.BillingProofs, prior.EvidenceSHA256)
		}
		if err := verifyProbeEvidence(directory, "model-preflight-bill-"+execution+"-"+bill.EvidenceSHA256+".evidence", bill.EvidenceSHA256); err != nil {
			return result, err
		}
		if bill.Attribution == "single_key_day" {
			if err := verifySingleKeyDay(directory, approval, call, &bill); err != nil {
				return result, err
			}
		}
		*target = &bill
	} else {
		if call != nil {
			return deliver()
		}
		if statusErr != nil {
			return result, statusErr
		}
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		if round != nil {
			if err := round.checkNext(&ledger, history, approval); err != nil {
				result.Status = "blocked"
				return result, err
			}
		} else if os.Getenv(modelEnvironmentSetting) != "" {
			return empty, errors.New("managed model environment requires a protected Final approval")
		}
		deadline := time.Now().Add(time.Duration(g.TimeoutSeconds) * time.Second)
		if (round == nil && left.pending) || !gatewayExecutionFits(g, goal, left, len(ledger.Calls), reserve, deadline) {
			result.Status = "blocked"
			return result, errors.New("gateway probe held by an outstanding execution, expiry or insufficient goal budget")
		}
		if err := verifyProbeEvidence(directory, approval.controlsFile, g.Controls.EvidenceSHA256); err != nil {
			return empty, err
		}
		prompt := probePrompt
		if builder {
			job, err = loadModelProposal(g, execution, digest)
			if err != nil {
				return empty, err
			}
			if !deadline.Before(job.phase.plan.Expires) {
				return empty, errors.New("the current phase grant cannot cover the model deadline")
			}
			if err := job.awaiting(); err != nil {
				return empty, err
			}
			prompt = job.prompt
		}
		if rfc != nil {
			prompt, err = rfc.prompt(g.InputTokenCap)
			if err != nil {
				return result, err
			}
		}
		if inspect {
			result.Status = "ready"
			return result, nil
		}
		if _, err := mountedGatewayBearer(g.KeyFile); err != nil {
			return empty, err
		}
		if job != nil && job.admission != nil {
			if authorizeProposal == nil {
				return result, ErrForbidden
			}
			if err := authorizeProposal(ctx, job.admission); err != nil {
				return result, err
			}
			current, err := readModelProposalPhase(g.Builder)
			inbox, inboxErr := filepath.EvalSymlinks(current.ProposalDirectory)
			if err != nil || current.Plan.Revoked || !current.Plan.MatchesDigest(job.proposal.Model.PlanSHA256) ||
				current.Directory != job.admission.StateDir || inboxErr != nil || inbox != job.inbox {
				return result, ErrForbidden
			}
			deadline = time.Now().Add(time.Duration(g.TimeoutSeconds) * time.Second)
			if ctx.Err() != nil || !deadline.Before(job.phase.plan.Expires) ||
				!gatewayExecutionFits(g, goal, left, len(ledger.Calls), reserve, deadline) {
				result.Status = "blocked"
				return result, ErrForbidden
			}
			if err := job.awaiting(); err != nil {
				return result, err
			}
		}
		if rfc != nil {
			if err := rfc.admit(); err != nil {
				return result, err
			}
		}
		now := time.Now().UTC()
		ledger.Calls = append(ledger.Calls, probeCall{Execution: execution, ReservedAt: &now})
		call = &ledger.Calls[len(ledger.Calls)-1]
		if rfc != nil {
			call.RFCSourceSHA256 = rfc.input.SourceSHA256
		}
		switch {
		case round != nil:
			ledger.FinalRoundSHA256 = round.digest
		case len(history) == 2:
			ledger.SuccessorSHA256 = approval.digest
		case len(history) > 2:
			ledger.RevisionSHA256s = append(ledger.RevisionSHA256s, approval.digest)
		}
		if _, err := ledger.gatewayBalance(history); err != nil {
			return empty, err
		}
		if err := ledger.save(path); err != nil {
			return empty, err
		}
		// Even if just the mutable ledger is accidentally restored to its old
		// copy, this durable single-use claim prevents a second dispatch.
		if approval.claim != "" {
			if err := protectedfs.ClaimDirectory(filepath.Join(directory, approval.claim)); err != nil {
				return result, err
			}
		}
		if rfc != nil {
			rfc.outcome.Reserved = true
			if err := protectedfs.ClaimDirectory(rfc.claim); err != nil {
				return result, err
			}
		}
		observation, answer := g.observe(ctx, gateway, execution, digest, prompt)
		call.Observation = observation
		if rfc != nil && observation.Usable {
			draft, err := rfc.stage(answer)
			if err != nil {
				observation.Usable = false
			} else {
				observation.RFCDraftSHA256 = draft
			}
		}
		if builder && observation.Usable {
			proposal, err := job.stage(answer, observation.CompletionID)
			if err != nil {
				observation.Usable = false
			} else {
				observation.ProposalSHA256 = proposal
			}
		}
	}
	left, err = ledger.gatewayBalance(history)
	if err != nil {
		return result, err
	}
	if err := ledger.save(path); err != nil {
		return result, err
	}
	result, statusErr = describe(call)
	return deliver()
}
