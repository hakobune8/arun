package rdad

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

type probeFailedRetry struct {
	ApprovalRef          string    `json:"approvalRef"`
	PreviousExecutionID  string    `json:"previousExecutionId"`
	PreviousPolicySHA256 string    `json:"previousPolicySHA256"`
	SourceProposalSHA256 string    `json:"sourceProposalSHA256"`
	CandidateSHA         string    `json:"candidateSHA"`
	ManifestSHA256       string    `json:"manifestSHA256"`
	ReceiptSHA256        string    `json:"receiptSHA256"`
	ContextSHA256        string    `json:"contextSHA256"`
	PreviousWindowEnd    time.Time `json:"previousWindowEnd"`
	RetainedReservation  bool      `json:"retainedReservation,omitempty"`
	RenewedPlan          Plan      `json:"renewedPlan"`
}

// The operator's protected approval links the recorded proposal to a candidate.
// The existing verifier pin authenticates that candidate's failed check.
func (s *probeSuccession) validateFailedCandidateRetry(directory string, parent *probeApproval, call *probeCall) error {
	invalid := errors.New("retry does not match the authorized proposal and signed failed verification")
	if !sha256Text.MatchString(s.FailedRetrySHA256) || call.Observation == nil ||
		!call.Observation.Determinate || !call.Observation.Usable || !sha256Text.MatchString(call.Observation.ProposalSHA256) {
		return invalid
	}
	raw, err := probeEvidenceBytes(directory, "model-preflight-failed-retry-"+s.FailedRetrySHA256+".evidence", s.FailedRetrySHA256)
	if err != nil {
		return err
	}
	var approval probeFailedRetry
	if decodeProbeJSON(raw, &approval) != nil || approval.ApprovalRef != s.ApprovalRef ||
		approval.PreviousExecutionID != call.Execution || approval.PreviousPolicySHA256 != parent.digest ||
		approval.SourceProposalSHA256 != call.Observation.ProposalSHA256 || !gitSHA.MatchString(approval.CandidateSHA) ||
		!sha256Text.MatchString(approval.ReceiptSHA256) || !sha256Text.MatchString(approval.ManifestSHA256) ||
		!sha256Text.MatchString(approval.ContextSHA256) {
		return invalid
	}
	prior, g := parent.grant, &s.Grant
	before := *prior.Builder
	before.ContextSHA256, before.PlanSHA256 = approval.ContextSHA256, g.Builder.PlanSHA256
	plan := &approval.RenewedPlan
	if before != *g.Builder || before.Revision != 1 || before.ContractIndex != 0 || plan.Revoked || len(plan.Delegates) != 0 ||
		validatePlan(plan) != nil || !plan.MatchesDigest(g.Builder.PlanSHA256) || !plan.Expires.Equal(g.Expires) ||
		!plan.Expires.After(prior.Expires) || plan.Owner != g.Builder.PlanOwner || plan.Goal != g.Goal ||
		prior.BillingSource != g.BillingSource || prior.BillingCorrelation != g.BillingCorrelation {
		return invalid
	}
	originalPlan := *plan
	originalPlan.Expires = prior.Expires
	if !originalPlan.MatchesDigest(prior.Builder.PlanSHA256) {
		return invalid
	}
	controller := &Controller{plan: originalPlan, planSHA: prior.Builder.PlanSHA256}
	wp := controller.spec(prior.Builder.WP)
	if wp == nil || wp.BaseSHA != prior.Builder.BaseSHA || approval.CandidateSHA == wp.BaseSHA {
		return invalid
	}
	digest, err := verify.ContractDigest(wp.Contract)
	if err != nil || digest != g.ContractSHA256 || wp.Contract.TargetOS != "linux" {
		return invalid
	}
	var verifierKey string
	for _, cap := range wp.Capabilities {
		key, ok := strings.CutPrefix(cap, "verifier:")
		if !ok {
			continue
		}
		if verifierKey != "" || !sha256Text.MatchString(key) {
			return invalid
		}
		verifierKey = key
	}
	if verifierKey == "" {
		return invalid
	}
	receipt, err := probeEvidenceLimited(directory, "model-preflight-failed-receipt-"+approval.ReceiptSHA256+".evidence", approval.ReceiptSHA256, verifylink.MaxFrameBytes)
	if err != nil {
		return err
	}
	id := controller.attemptID("", wp.ID, 1)
	request := verify.Request{Commit: approval.CandidateSHA, ExecutionID: id, AttemptID: id}
	if err := verifylink.CheckSignedFailure(verifierKey, wp.Contract, request, receipt, approval.ManifestSHA256); err != nil {
		return err
	}
	if approval.RetainedReservation {
		return s.validateRetainedReservation(directory, parent, call, approval.PreviousWindowEnd)
	}
	if call.Billing == nil || call.Billing.Attribution != "attributed_window" || call.Billing.WindowEnd == nil ||
		!call.Billing.WindowEnd.Equal(approval.PreviousWindowEnd) || approval.PreviousWindowEnd.After(time.Now()) {
		return errors.New("retry requires the closed and reconciled billing window")
	}
	return nil
}

func (s *probeSuccession) validateRetainedReservation(directory string, parent *probeApproval, call *probeCall, windowEnd time.Time) error {
	o := call.Observation
	if call.Billing != nil || call.ReservedAt == nil || o.HTTPStatus != http.StatusOK || o.ResponseStatus != "completed" ||
		o.CompletionID == "" || o.Usage == nil || o.Usage.Input == nil || o.Usage.Output == nil ||
		!windowEnd.After(*call.ReservedAt) || windowEnd.Sub(*call.ReservedAt).Milliseconds() < o.ElapsedMillis {
		return errors.New("the retained reservation requires a confirmed terminal response and no final billing")
	}
	raw, err := probeEvidenceBytes(directory, "model-preflight-retained-"+s.AuditSHA256+".evidence", s.AuditSHA256)
	if err != nil {
		return err
	}
	var proof struct {
		ExecutionID  string        `json:"executionId"`
		Policy       string        `json:"policySHA256"`
		Completion   string        `json:"completionIdSHA256"`
		Credential   string        `json:"upstreamCredentialSHA256"`
		WindowEnd    time.Time     `json:"bucketEndUTC"`
		RequestCount int           `json:"requestCount"`
		Held         int64         `json:"heldReservationMicrosUSD"`
		Settled      *bool         `json:"ledgerSettlementRecorded"`
		Usage        gatewayTokens `json:"usage"`
	}
	completion := sha256.Sum256([]byte(o.CompletionID))
	if json.Unmarshal(raw, &proof) != nil || proof.ExecutionID != call.Execution || proof.Policy != parent.digest ||
		proof.Completion != hex.EncodeToString(completion[:]) || !sha256Text.MatchString(proof.Credential) ||
		!proof.WindowEnd.Equal(windowEnd) || proof.RequestCount != 1 || proof.Held != parent.reserve ||
		proof.Settled == nil || *proof.Settled || proof.Usage.Input == nil || proof.Usage.Output == nil ||
		!o.Usage.agrees(*proof.Usage.Input, *proof.Usage.Output) {
		return errors.New("upstream comparison differs from the retained predecessor reservation")
	}
	return nil
}
