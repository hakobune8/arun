package rdad

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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

	Protocol             string `json:"protocol,omitempty"`
	MaxReservationMicros *int64 `json:"maxReservationMicros,omitempty"`
	BudgetApprovalSHA256 string `json:"budgetApprovalSHA256,omitempty"`
	FailedRetrySHA256    string `json:"failedRetrySHA256,omitempty"`
	BuildRetrySHA256     string `json:"buildRetrySHA256,omitempty"`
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

// The first successor uses the dev.5 names and unmodified wire digest.
// Each later slot has a separate immutable grant, controls, audit and claim.
type probeApproval struct {
	grant          *gatewayGrant
	digest         string
	reserve        int64
	controlsFile   string
	claim          string
	budgetApproval string
	final          bool
	candidate      string
}

type probeHistory []probeApproval

func (h probeHistory) latest() *probeApproval { return &h[len(h)-1] }
func (h probeHistory) forExecution(id string) *probeApproval {
	for i := range h {
		if slices.Contains(h[i].grant.Executions, id) || (!h[i].final && h[i].grant.RFC != nil && rfcExecutionID.MatchString(id)) {
			return &h[i]
		}
	}
	return nil
}

const (
	signedFailureSlot = 5
	buildFailureSlot  = 6
	maxProbeApprovals = buildFailureSlot
)

func (l *probeLedger) approvalDigest(slot int) string {
	switch {
	case slot == 1:
		return l.Policy
	case slot == 2:
		return l.SuccessorSHA256
	case slot >= 3 && slot-3 < len(l.RevisionSHA256s):
		return l.RevisionSHA256s[slot-3]
	default:
		return ""
	}
}

func loadProbeHistory(directory string, original *gatewayGrant, ledger *probeLedger) (probeHistory, error) {
	reserve, err := original.Pricing.reservation(original.InputTokenCap, original.OutputTokenCap)
	if err != nil {
		return nil, err
	}
	history := probeHistory{{grant: original, digest: ledger.Policy, reserve: reserve, controlsFile: "model-preflight-controls.evidence"}}
	if original.RFC != nil {
		if ledger.SuccessorSHA256 != "" || len(ledger.RevisionSHA256s) != 0 {
			return nil, ErrInvalid
		}
		for _, call := range ledger.Calls {
			if call.Billing != nil && call.Billing.Attribution == "single_key_day" {
				if err := verifySingleKeyDay(directory, &history[0], &call, call.Billing); err != nil {
					return nil, err
				}
			}
		}
		return history, nil
	}
	if len(ledger.RevisionSHA256s) > maxProbeApprovals-2 {
		return nil, ErrInvalid
	}
	for _, digest := range ledger.RevisionSHA256s {
		if !sha256Text.MatchString(digest) {
			return nil, ErrInvalid
		}
	}
	for slot := 2; slot <= maxProbeApprovals; slot++ {
		stem := fmt.Sprintf("model-preflight-revision-%d", slot)
		auditName := stem + "-rejection.evidence"
		if slot == 2 {
			stem = "model-preflight-successor"
			auditName = "model-preflight-rejection.evidence"
		}
		sealed := ledger.approvalDigest(slot)
		claim := stem + ".claim"
		claimed, err := os.Lstat(filepath.Join(directory, claim))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if claimed != nil && (!claimed.IsDir() || sealed == "") {
			return nil, errors.New("goal ledger is missing its durable reservation")
		}
		// An observed request was sent only after claiming this slot. A crash
		// between reservation and claim may leave an unobserved held attempt.
		if sealed != "" && (len(ledger.Calls) < slot || (ledger.Calls[slot-1].Observation != nil && claimed == nil)) {
			return nil, errors.New("claimed execution and durable goal ledger disagree")
		}
		var rev probeSuccession
		err = readPreflight(filepath.Join(directory, stem+".json"), &rev)
		if errors.Is(err, os.ErrNotExist) && sealed == "" {
			continue
		}
		if err != nil {
			return nil, errors.New("protected approval history is unavailable")
		}
		if len(history) != slot-1 || len(ledger.Calls) < slot-1 || (sealed == "" && len(ledger.Calls) != slot-1) {
			return nil, errors.New("approval must extend a contiguous ledger by one execution")
		}
		entry, err := rev.validateRevision(directory, history, ledger, slot, auditName)
		if err != nil {
			return nil, err
		}
		if sealed != "" && (sealed != entry.digest || ledger.Calls[slot-1].Execution != entry.grant.Executions[0]) {
			return nil, errors.New("saved authorization does not match its execution")
		}
		entry.controlsFile, entry.claim = stem+"-controls.evidence", claim
		history = append(history, entry)
	}
	if len(history) > 1 && len(ledger.Calls) > len(history) {
		return nil, ErrInvalid
	}
	for i := range ledger.Calls {
		call := &ledger.Calls[i]
		if call.Billing != nil && call.Billing.Attribution == "single_key_day" {
			approval := history.forExecution(call.Execution)
			if approval == nil {
				return nil, ErrInvalid
			}
			if err := verifySingleKeyDay(directory, approval, call, call.Billing); err != nil {
				return nil, err
			}
		}
	}
	return history, nil
}

func (s *probeSuccession) validateRevision(directory string, h probeHistory, l *probeLedger, slot int, auditName string) (probeApproval, error) {
	var empty probeApproval
	parent := h.latest()
	prior, g := parent.grant, &s.Grant
	if g.RFC != nil {
		return empty, ErrInvalid
	}
	if s.FailedRetrySHA256 != "" && (slot != signedFailureSlot || g.Builder == nil || s.BudgetApprovalSHA256 == "") {
		return empty, errors.New("a signed failed candidate can authorize only the fifth validation call")
	}
	if (s.BuildRetrySHA256 != "") != (slot == buildFailureSlot) || slot == buildFailureSlot && g.Builder == nil {
		return empty, errors.New("a separately approved build failure is required for the sixth validation call")
	}
	if len(prior.Executions) != 1 || prior.Executions[0] != s.PreviousExecutionID || len(g.Executions) != 1 || h.forExecution(g.Executions[0]) != nil ||
		s.PreviousPolicySHA256 != parent.digest || !sha256Text.MatchString(s.PreviousLedgerSHA256) || !sha256Text.MatchString(s.AuditSHA256) || strings.TrimSpace(s.ApprovalRef) == "" {
		return empty, errors.New("approval must name its parent, independent evidence and exactly one new execution")
	}
	if g.Directory != prior.Directory || g.Environment != prior.Environment || g.Goal != prior.Goal ||
		(g.WorkPackage != prior.WorkPackage && g.Builder == nil) ||
		g.Provider != prior.Provider || g.Owner != prior.Owner || g.Operator != prior.Operator || g.Pricing.Currency != prior.Pricing.Currency ||
		g.Pricing.GPUMode != prior.Pricing.GPUMode || !reflect.DeepEqual(g.Pricing.GPUGoalMillisCap, prior.Pricing.GPUGoalMillisCap) {
		return empty, errors.New("approval changed the goal, authority, provider or budget units")
	}
	gateway := modelGateway{Endpoint: g.Endpoint, Provider: g.Provider, KeyFile: g.KeyFile}
	if err := g.validate(directory, g.Executions[0], gateway); err != nil {
		return empty, err
	}
	reserve, err := g.Pricing.reservation(g.InputTokenCap, g.OutputTokenCap)
	if err != nil {
		return empty, err
	}
	if slot == 2 && g.Builder == nil {
		if g.Endpoint != prior.Endpoint || s.Protocol != "" || s.MaxReservationMicros != nil {
			return empty, errors.New("legacy successor requires its original endpoint contract")
		}
	} else {
		// Both complete URLs pass gateway.validate. A new Responses route must
		// be named by the approval and stay on the original TLS authority.
		u, _ := url.Parse(g.Endpoint)
		p, _ := url.Parse(prior.Endpoint)
		if !gateway.responsesAPI() || s.Protocol != "responses" || !strings.EqualFold(u.Host, p.Host) || s.MaxReservationMicros == nil ||
			*s.MaxReservationMicros < reserve || *s.MaxReservationMicros > *g.Pricing.MaxCostMicros {
			return empty, errors.New("new approval lacks the same-origin Responses route or sufficient explicit per-call funds")
		}
	}
	tokens, seconds := g.InputTokenCap+g.OutputTokenCap, g.TimeoutSeconds
	for _, a := range h {
		tokens += a.grant.InputTokenCap + a.grant.OutputTokenCap
		seconds += a.grant.TimeoutSeconds
	}
	if g.MaxCalls != slot ||
		g.MaxTokens > max(prior.MaxTokens, tokens) || g.MaxSeconds > max(prior.MaxSeconds, seconds) {
		return empty, errors.New("approval exceeds the cumulative goal or the single additional call")
	}
	if err := s.validateBudget(directory, h, slot); err != nil {
		return empty, err
	}
	archived, err := probeEvidenceLimited(directory, "model-preflight-ledger-"+s.PreviousLedgerSHA256+".json", s.PreviousLedgerSHA256, maxProbeLedgerBytes)
	if err != nil {
		return empty, err
	}
	var before probeLedger
	if err := decodeProbeJSON(archived, &before); err != nil || before.Policy != l.Policy || len(before.Calls) != slot-1 || len(before.RevisionSHA256s) != max(0, slot-3) ||
		before.approvalDigest(slot) != "" {
		return empty, errors.New("invalid archived predecessor ledger")
	}
	for i, checkpoint := range before.Calls {
		if len(h[i].grant.Executions) != 1 || checkpoint.Execution != h[i].grant.Executions[0] || before.approvalDigest(i+1) != h[i].digest || !preservesCall(&l.Calls[i], &checkpoint) {
			return empty, errors.New("previous grant or execution history has changed")
		}
	}
	if l.approvalDigest(slot) == "" {
		if _, err := probeEvidenceLimited(directory, "model-preflight-ledger.json", s.PreviousLedgerSHA256, maxProbeLedgerBytes); err != nil {
			return empty, err
		}
	}
	if err := verifyProbeEvidence(directory, parent.controlsFile, prior.Controls.EvidenceSHA256); err != nil {
		return empty, err
	}
	old := before.Calls[slot-2]
	if g.Builder != nil {
		left, err := before.gatewayBalance(h)
		if err != nil {
			return empty, err
		}
		parentResult, err := gatewayResult(prior, parent.digest, old.Execution, left, &old, parent.reserve)
		admittedRetry := slot == signedFailureSlot && parentResult.Status == "no_completion" && old.Observation != nil &&
			old.Observation.Determinate && !old.Observation.Usable && old.Observation.ProposalSHA256 == ""
		if left.overrunExecution != "" || left.routeViolation != "" {
			return empty, errors.New("model proposal cannot extend an overrun or a changed model route")
		}
		if slot == buildFailureSlot {
			if err := s.validateBuildRetry(directory, parent, &old); err != nil {
				return empty, err
			}
			digest, err := fingerprint(s)
			return probeApproval{grant: g, digest: digest, reserve: reserve, budgetApproval: s.BudgetApprovalSHA256}, err
		}
		if s.FailedRetrySHA256 != "" {
			if err := s.validateFailedCandidateRetry(directory, parent, &old); err != nil {
				return empty, err
			}
		}
		// The signed fifth-call approval can retain a fully funded predecessor
		// reservation. It never installs a bill or credits the provisional cost.
		if s.FailedRetrySHA256 != "" && old.Billing == nil {
			digest, err := fingerprint(s)
			return probeApproval{grant: g, digest: digest, reserve: reserve, budgetApproval: s.BudgetApprovalSHA256}, err
		}
		if (!admittedRetry && (err != nil || parentResult.Status != "settled")) ||
			old.Billing == nil || old.Billing.EvidenceSHA256 != s.AuditSHA256 {
			return empty, errors.New("model proposal requires settled predecessor usage and its independent billing evidence")
		}
		if s.FailedRetrySHA256 == "" && slot == signedFailureSlot && !admittedRetry {
			return empty, errors.New("the final call requires an authorized retry")
		}
		if slot == 4 && s.BudgetApprovalSHA256 != "" &&
			(old.Billing.Attribution != "single_key_day" || old.Billing.BudgetApprovalSHA256 != s.BudgetApprovalSHA256) {
			return empty, errors.New("the budget amendment must pin the approved key-day settlement")
		}
		bill := "model-preflight-bill-" + old.Execution + "-" + s.AuditSHA256 + ".evidence"
		if err := verifyProbeEvidence(directory, bill, s.AuditSHA256); err != nil {
			return empty, err
		}
		digest, err := fingerprint(s)
		return probeApproval{grant: g, digest: digest, reserve: reserve, budgetApproval: s.BudgetApprovalSHA256}, err
	}
	o := old.Observation
	rejected := o != nil && (o.HTTPStatus == http.StatusForbidden || (slot > 2 && o.HTTPStatus == http.StatusUnauthorized))
	if !rejected || old.Billing != nil || !identifier.MatchString(o.GatewayCallID) ||
		o.Usage != nil || o.CompletionID != "" || o.Usable || o.Determinate || o.Model != "" || o.ResponseStatus != "" {
		return empty, errors.New("parent lacks an unambiguous rejected gateway response")
	}
	if err := s.verifyRejection(directory, auditName, o.GatewayCallID, o.HTTPStatus); err != nil {
		return empty, err
	}
	digest, err := fingerprint(s)
	return probeApproval{grant: g, digest: digest, reserve: reserve}, err
}

// Previously observed responses and billing evidence can only be augmented by
// separately verified accounting. A revised grant never rewrites history.
func preservesCall(current, archived *probeCall) bool {
	comparison := *current
	if archived.Comparison == nil {
		comparison.Comparison = nil
	}
	if len(current.BillingProofs) < len(archived.BillingProofs) || !slices.Equal(current.BillingProofs[:len(archived.BillingProofs)], archived.BillingProofs) {
		return false
	}
	if archived.Billing != nil && !reflect.DeepEqual(current.Billing, archived.Billing) {
		if current.Billing == nil || !current.Billing.extends(archived.Billing) || !slices.Contains(current.BillingProofs, archived.Billing.EvidenceSHA256) {
			return false
		}
	}
	comparison.Billing, comparison.BillingProofs = archived.Billing, archived.BillingProofs
	return reflect.DeepEqual(comparison, *archived)
}

func (s *probeSuccession) verifyRejection(directory, auditName, gatewayCallID string, status int) error {
	normalized, err := probeEvidenceBytes(directory, auditName, s.AuditSHA256)
	if err != nil {
		return err
	}
	var audit rejectionEvidence
	if err := decodeProbeJSON(normalized, &audit); err != nil || audit.ExecutionID != s.PreviousExecutionID ||
		audit.PolicySHA256 != s.PreviousPolicySHA256 || audit.GatewayCallID != gatewayCallID || audit.HTTPStatus != status || audit.Outcome != "terminal_rejection" ||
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
	if json.Unmarshal(source, &upstream) != nil || upstream.RequestID != gatewayCallID || upstream.ExecutionID != s.PreviousExecutionID || upstream.HTTP != status ||
		upstream.ModelResponse == nil || *upstream.ModelResponse || upstream.Retries == nil || *upstream.Retries != 0 {
		return errors.New("independent gateway readback does not confirm the original terminal rejection")
	}
	return nil
}
