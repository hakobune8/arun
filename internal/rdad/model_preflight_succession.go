package rdad

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// An operator installs one successor alongside the original grant. Its digest
// binds the new route and sole execution to the exact previous reservation,
// independent terminal audit and recorded authorization.
type probeSuccession struct {
	PreviousPolicySHA256 string       `json:"previousPolicySHA256"`
	PreviousLedgerSHA256 string       `json:"previousLedgerSHA256"`
	PreviousExecutionID  string       `json:"previousExecutionId"`
	ApprovalRef          string       `json:"approvalRef"`
	AuditSHA256          string       `json:"auditSHA256"`
	Grant                gatewayGrant `json:"grant"`

	original        *gatewayGrant
	originalReserve int64
	digest          string
}

type rejectionEvidence struct {
	ExecutionID   string `json:"executionId"`
	PolicySHA256  string `json:"policySHA256"`
	GatewayCallID string `json:"gatewayCallId"`
	HTTPStatus    int    `json:"httpStatus"`
	Outcome       string `json:"outcome"`
	Source        string `json:"source"`
	SourceSHA256  string `json:"sourceSHA256"`
}

const successorClaim = "model-preflight-successor.claim"

func loadProbeSuccession(directory string, original *gatewayGrant, ledger *probeLedger) (*probeSuccession, error) {
	var s probeSuccession
	err := readPreflight(filepath.Join(directory, "model-preflight-successor.json"), &s)
	claimed, claimErr := os.Lstat(filepath.Join(directory, successorClaim))
	if claimErr != nil && !errors.Is(claimErr, os.ErrNotExist) {
		return nil, claimErr
	}
	if claimed != nil && (!claimed.IsDir() || ledger.SuccessorSHA256 == "") {
		return nil, errors.New("goal ledger is missing its durable successor reservation")
	}
	if errors.Is(err, os.ErrNotExist) && ledger.SuccessorSHA256 == "" {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("protected successor grant unavailable")
	}
	s.original = original
	g := &s.Grant
	oldID := s.PreviousExecutionID
	if len(original.Executions) != 1 || original.Executions[0] != oldID || len(g.Executions) != 1 || g.Executions[0] == oldID ||
		s.PreviousPolicySHA256 != ledger.Policy || !sha256Text.MatchString(s.PreviousLedgerSHA256) ||
		!sha256Text.MatchString(s.AuditSHA256) || strings.TrimSpace(s.ApprovalRef) == "" ||
		len(ledger.Calls) < 1 || len(ledger.Calls) > 2 || ledger.Calls[0].Execution != oldID {
		return nil, errors.New("successor must name the original reservation and exactly one different execution")
	}
	if g.Directory != original.Directory || g.Environment != original.Environment || g.Goal != original.Goal || g.WorkPackage != original.WorkPackage ||
		g.Provider != original.Provider || g.Endpoint != original.Endpoint || g.Owner != original.Owner || g.Operator != original.Operator ||
		g.Pricing.Currency != original.Pricing.Currency || g.Pricing.GPUMode != original.Pricing.GPUMode || !reflect.DeepEqual(g.Pricing.GPUGoalMillisCap, original.Pricing.GPUGoalMillisCap) {
		return nil, errors.New("successor changed the original goal, authority, destination or budget units")
	}
	if err := g.validate(directory, g.Executions[0], modelGateway{Provider: g.Provider, Endpoint: g.Endpoint, KeyFile: g.KeyFile}); err != nil {
		return nil, err
	}
	if g.MaxCalls != 2 || *g.Pricing.MaxCostMicros > *original.Pricing.MaxCostMicros ||
		g.MaxTokens > max(original.MaxTokens, original.InputTokenCap+original.OutputTokenCap+g.InputTokenCap+g.OutputTokenCap) ||
		g.MaxSeconds > max(original.MaxSeconds, original.TimeoutSeconds+g.TimeoutSeconds) {
		return nil, errors.New("successor exceeds the common goal or the one additional call")
	}
	if s.digest, err = fingerprint(s); err != nil {
		return nil, err
	}
	if ledger.SuccessorSHA256 != "" && (s.digest != ledger.SuccessorSHA256 || len(ledger.Calls) != 2 || ledger.Calls[1].Execution != g.Executions[0]) {
		return nil, errors.New("saved successor does not match the approved execution")
	}
	archive := "model-preflight-ledger-" + s.PreviousLedgerSHA256 + ".json"
	archived, err := probeEvidenceBytes(directory, archive, s.PreviousLedgerSHA256)
	if err != nil {
		return nil, err
	}
	if err := verifyProbeEvidence(directory, "model-preflight-controls.evidence", original.Controls.EvidenceSHA256); err != nil {
		return nil, err
	}
	var previous probeLedger
	if err := decodeProbeJSON(archived, &previous); err != nil || previous.Policy != ledger.Policy || previous.SuccessorSHA256 != "" || len(previous.Calls) != 1 {
		return nil, errors.New("invalid archived first reservation")
	}
	old := &previous.Calls[0]
	o := old.Observation
	if old.Execution != oldID || old.Billing != nil || o == nil || o.HTTPStatus != 403 || !identifier.MatchString(o.GatewayCallID) ||
		o.Usage != nil || o.CompletionID != "" || o.Usable || o.Determinate || o.Model != "" || o.ResponseStatus != "" {
		return nil, errors.New("first reservation lacks an unambiguous rejected gateway response")
	}
	current := ledger.Calls[0]
	// Later independent accounting may be appended. It cannot rewrite
	// the original observation, the reserved time or earlier evidence.
	if ledger.SuccessorSHA256 != "" {
		current.Billing = nil
		current.BillingProofs = old.BillingProofs
		if old.Comparison == nil {
			current.Comparison = nil
		}
	}
	if !reflect.DeepEqual(current, *old) {
		return nil, errors.New("the original reserved execution has changed")
	}
	if ledger.SuccessorSHA256 == "" {
		if len(ledger.Calls) != 1 {
			return nil, errors.New("unexpected calls before succession")
		}
		if err := verifyProbeEvidence(directory, "model-preflight-ledger.json", s.PreviousLedgerSHA256); err != nil {
			return nil, err
		}
	}
	if err := s.verifyRejection(directory, o.GatewayCallID); err != nil {
		return nil, err
	}
	if s.originalReserve, err = original.Pricing.reservation(original.InputTokenCap, original.OutputTokenCap); err != nil {
		return nil, err
	}
	return &s, nil
}

func (s *probeSuccession) verifyRejection(directory, gatewayCallID string) error {
	normalized, err := probeEvidenceBytes(directory, "model-preflight-rejection.evidence", s.AuditSHA256)
	if err != nil {
		return err
	}
	var audit rejectionEvidence
	if err := decodeProbeJSON(normalized, &audit); err != nil || audit.ExecutionID != s.PreviousExecutionID ||
		audit.PolicySHA256 != s.PreviousPolicySHA256 || audit.GatewayCallID != gatewayCallID || audit.HTTPStatus != 403 || audit.Outcome != "terminal_rejection" ||
		strings.TrimSpace(audit.Source) == "" || !sha256Text.MatchString(audit.SourceSHA256) {
		return errors.New("independent audit does not confirm the exact terminal rejection")
	}
	source, err := probeEvidenceBytes(directory, "model-preflight-audit-"+audit.SourceSHA256+".evidence", audit.SourceSHA256)
	if err != nil {
		return err
	}
	// The authenticated operator's redacted audit excerpt may include other
	// provenance. Check its actual identity and terminal fields as well as
	// the normalized record; unrelated source bytes cannot authorize a send.
	var upstream struct {
		RequestID     string `json:"requestId"`
		ExecutionID   string `json:"executionId"`
		HTTP          int    `json:"responseHTTP"`
		ModelResponse *bool  `json:"modelResponseReceived"`
		Retries       *int   `json:"gatewayAttemptedRetries"`
	}
	if json.Unmarshal(source, &upstream) != nil || upstream.RequestID != gatewayCallID || upstream.ExecutionID != s.PreviousExecutionID || upstream.HTTP != 403 ||
		upstream.ModelResponse == nil || *upstream.ModelResponse || upstream.Retries == nil || *upstream.Retries != 0 {
		return errors.New("independent gateway readback does not confirm the original terminal rejection")
	}
	return nil
}
