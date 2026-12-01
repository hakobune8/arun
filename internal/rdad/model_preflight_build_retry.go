package rdad

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"time"
)

type buildRetryApproval struct {
	ApprovalRef          string    `json:"approvalRef"`
	PreviousExecutionID  string    `json:"previousExecutionId"`
	PreviousPolicySHA256 string    `json:"previousPolicySHA256"`
	PreviousBuildSHA256  string    `json:"previousBuildSHA256"`
	BuildVerifier        string    `json:"buildVerifier"`
	BuilderScriptSHA256  string    `json:"builderScriptSHA256"`
	ContextSHA256        string    `json:"contextSHA256"`
	MaxCalls             int       `json:"maxCalls"`
	MaxTokens            int       `json:"maxTokens"`
	MaxCostMicrosUSD     int64     `json:"maxCostMicrosUSD"`
	Expires              time.Time `json:"expires"`
}

type terminalBuildProof struct {
	ExecutionID          string `json:"executionId"`
	PolicySHA256         string `json:"policySHA256"`
	SourceProposalSHA256 string `json:"sourceProposalSHA256"`
	PlanSHA256           string `json:"planSHA256"`
	BaseSHA              string `json:"baseSHA"`
	BuilderScriptSHA256  string `json:"builderScriptSHA256"`
	DiagnosticSHA256     string `json:"diagnosticSHA256"`
	CompletionSHA256     string `json:"completionIdSHA256"`
	Outcome              string `json:"outcome"`
	ExitCode             int    `json:"exitCode"`
}

// The sixth-call amendment is specific to the Web build that failed before a
// Native candidate existed. The predecessor remains fully reserved.
func (s *probeSuccession) validateBuildRetry(directory string, parent *probeApproval, call *probeCall) error {
	invalid := errors.New("retry requires the same authorized Web proposal and a signed terminal build failure")
	g, prior, o := &s.Grant, parent.grant, call.Observation
	if !sha256Text.MatchString(s.BuildRetrySHA256) || prior.Builder == nil || call.Billing != nil ||
		o == nil || !o.Usable || !o.Determinate || o.HTTPStatus != http.StatusOK || o.ResponseStatus != "completed" ||
		o.CompletionID == "" || !sha256Text.MatchString(o.ProposalSHA256) || o.Usage == nil ||
		o.Usage.Input == nil || o.Usage.Output == nil {
		return invalid
	}
	raw, err := probeEvidenceBytes(directory, "model-preflight-build-retry-"+s.BuildRetrySHA256+".evidence", s.BuildRetrySHA256)
	if err != nil {
		return err
	}
	var approval buildRetryApproval
	if decodeProbeJSON(raw, &approval) != nil || approval.ApprovalRef != s.ApprovalRef ||
		approval.PreviousExecutionID != call.Execution || approval.PreviousPolicySHA256 != parent.digest ||
		approval.PreviousBuildSHA256 != s.AuditSHA256 || !sha256Text.MatchString(approval.BuildVerifier) ||
		!sha256Text.MatchString(approval.BuilderScriptSHA256) || !sha256Text.MatchString(approval.ContextSHA256) ||
		approval.MaxCalls != buildFailureSlot || approval.MaxTokens != 92000 || approval.MaxCostMicrosUSD != 700000 ||
		g.MaxCalls != approval.MaxCalls || g.MaxTokens > approval.MaxTokens ||
		*g.Pricing.MaxCostMicros != approval.MaxCostMicrosUSD || !g.Expires.Equal(approval.Expires) ||
		!g.Expires.Equal(prior.Expires) || g.BillingCorrelation != prior.BillingCorrelation || g.BillingSource != prior.BillingSource {
		return invalid
	}
	binding := *prior.Builder
	binding.ContextSHA256 = approval.ContextSHA256
	if *g.Builder != binding {
		return invalid
	}
	signed, err := probeEvidenceBytes(directory, "model-preflight-build-failure-"+s.AuditSHA256+".evidence", s.AuditSHA256)
	if err != nil {
		return err
	}
	var envelope struct {
		Payload   []byte `json:"payload"`
		Signature []byte `json:"signature"`
	}
	pub, _ := hex.DecodeString(approval.BuildVerifier)
	var proof terminalBuildProof
	completion := sha256.Sum256([]byte(o.CompletionID))
	if decodeProbeJSON(signed, &envelope) != nil || !ed25519.Verify(pub, envelope.Payload, envelope.Signature) ||
		decodeProbeJSON(envelope.Payload, &proof) != nil || proof.Outcome != "web_build_failed" || proof.ExitCode <= 0 ||
		proof.ExecutionID != call.Execution || proof.PolicySHA256 != parent.digest || proof.SourceProposalSHA256 != o.ProposalSHA256 ||
		proof.PlanSHA256 != binding.PlanSHA256 || proof.BaseSHA != binding.BaseSHA ||
		proof.BuilderScriptSHA256 != approval.BuilderScriptSHA256 || !sha256Text.MatchString(proof.DiagnosticSHA256) ||
		proof.CompletionSHA256 != hex.EncodeToString(completion[:]) {
		return invalid
	}
	return verifyProbeEvidence(directory, "model-preflight-build-diagnostic-"+proof.DiagnosticSHA256+".evidence", proof.DiagnosticSHA256)
}
