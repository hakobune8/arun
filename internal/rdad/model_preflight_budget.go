package rdad

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

const finalValidationGoal = "final-rancher-goal"

// The protected amendment names the exact ledger lineage and the envelope
// agreed by the owner and validation operator. Earlier grant bytes stay sealed.
type probeBudgetAmendment struct {
	ApprovalRef       string    `json:"approvalRef"`
	Environment       string    `json:"environment"`
	Goal              string    `json:"goal"`
	Provider          string    `json:"provider"`
	Owner             string    `json:"owner"`
	Operator          string    `json:"operator"`
	PriorExecution    string    `json:"priorExecutionId"`
	PriorPolicySHA256 string    `json:"priorPolicySHA256"`
	ContractSHA256    string    `json:"contractSHA256"`
	ResolvedModel     string    `json:"resolvedModel"`
	MaxCalls          int       `json:"maxCalls"`
	MaxCostMicrosUSD  int64     `json:"maxCostMicrosUSD"`
	Expires           time.Time `json:"expires"`
}

func loadProbeBudget(directory, digest string, prior *probeApproval) (probeBudgetAmendment, error) {
	var a probeBudgetAmendment
	raw, err := probeEvidenceBytes(directory, "model-preflight-budget-"+digest+".evidence", digest)
	if err != nil {
		return a, err
	}
	g := prior.grant
	if decodeProbeJSON(raw, &a) != nil || a.Environment != "rancher-desktop" || a.Goal != finalValidationGoal || a.Provider != "stapis-k3s" ||
		a.Environment != g.Environment || a.Goal != g.Goal || a.Provider != g.Provider || a.Owner != g.Owner || a.Operator != g.Operator ||
		g.WorkPackage != "WP-01" || g.Pricing.Currency != "USD" || g.Pricing.GPUMode != "not_applicable" ||
		len(g.Executions) != 1 || a.PriorExecution != g.Executions[0] || a.PriorPolicySHA256 != prior.digest ||
		a.ResolvedModel != "openai/gpt-6.2-sol" || !sha256Text.MatchString(a.ContractSHA256) ||
		a.MaxCalls != signedFailureSlot || a.MaxCostMicrosUSD != 500000 || strings.TrimSpace(a.ApprovalRef) == "" || a.Expires.IsZero() {
		return a, errors.New("budget amendment does not match the approved Final validation goal")
	}
	if err := verifyBudgetRoute(directory, prior.controlsFile, g, a.ResolvedModel); err != nil {
		return a, err
	}
	return a, nil
}

func verifyBudgetRoute(directory, name string, grant *gatewayGrant, backend string) error {
	raw, err := probeEvidenceBytes(directory, name, grant.Controls.EvidenceSHA256)
	if err != nil {
		return err
	}
	var controls struct {
		CurrentRoute struct {
			ModelName     string `json:"modelName"`
			ProviderModel string `json:"providerModel"`
		} `json:"currentRoute"`
	}
	if json.Unmarshal(raw, &controls) != nil || controls.CurrentRoute.ModelName != grant.Model || controls.CurrentRoute.ProviderModel != backend {
		return errors.New("protected controls do not identify the approved model route")
	}
	return nil
}

func (s *probeSuccession) validateBudget(directory string, history probeHistory, slot int) error {
	g := &s.Grant
	parent := history.latest()
	if s.BudgetApprovalSHA256 == "" {
		if g.Builder != nil && g.Builder.PlanOwner != "" {
			return errors.New("a mapped phase owner requires the approved validation amendment")
		}
		if slot >= signedFailureSlot || *g.Pricing.MaxCostMicros > *parent.grant.Pricing.MaxCostMicros {
			return errors.New("budget increase or fifth call requires the approved validation amendment")
		}
		return nil
	}
	if slot < 4 || g.Builder == nil || !g.Builder.WebAssets || !identifier.MatchString(g.Builder.PlanOwner) ||
		!sha256Text.MatchString(s.BudgetApprovalSHA256) {
		return errors.New("budget amendment covers only the Final Web model proposal")
	}
	a, err := loadProbeBudget(directory, s.BudgetApprovalSHA256, &history[2])
	if err != nil {
		return err
	}
	costLimit := a.MaxCostMicrosUSD
	if slot == buildFailureSlot {
		costLimit = 700000
	}
	if (s.FailedRetrySHA256 == "" && s.BuildRetrySHA256 == "" && (s.ApprovalRef != a.ApprovalRef || g.Expires.After(a.Expires))) ||
		g.ContractSHA256 != a.ContractSHA256 || *g.Pricing.MaxCostMicros != costLimit ||
		g.InputTokenCap > 12000 || g.OutputTokenCap > 15000 || g.TimeoutSeconds > 300 ||
		*g.Pricing.InputMicrosPerMillion != 4600000 || *g.Pricing.OutputMicrosPerMillion != 10000000 ||
		s.MaxReservationMicros == nil || *s.MaxReservationMicros > 205200 {
		return errors.New("model proposal exceeds the approved validation budget or changes its contract")
	}
	if slot >= signedFailureSlot && (parent.budgetApproval != s.BudgetApprovalSHA256 ||
		parent.grant.Builder == nil || (s.FailedRetrySHA256 == "" && s.BuildRetrySHA256 == "" && *parent.grant.Builder != *g.Builder) ||
		parent.grant.Endpoint != g.Endpoint || parent.grant.Model != g.Model) {
		return errors.New("the final call must retry the same authorized model proposal")
	}
	return verifyBudgetRoute(directory, fmt.Sprintf("model-preflight-revision-%d-controls.evidence", slot), g, a.ResolvedModel)
}

type singleKeyDayEvidence struct {
	ExecutionID         string `json:"executionId"`
	PolicySHA256        string `json:"policySHA256"`
	CompletionIDSHA256  string `json:"completionIdSHA256"`
	UpstreamKeyIDSHA256 string `json:"upstreamApiKeyIdSHA256"`
	ResolvedModel       string `json:"resolvedModel"`
	UsageExportSHA256   string `json:"usageExportSHA256"`
	CostExportSHA256    string `json:"costExportSHA256"`
}

func verifySingleKeyDay(directory string, approval *probeApproval, call *probeCall, bill *gatewayBilling) error {
	a, err := loadProbeBudget(directory, bill.BudgetApprovalSHA256, approval)
	if err != nil {
		return err
	}
	conflict := errors.New("upstream key and UTC day do not uniquely reconcile the observed completion")
	o := call.Observation
	if !bill.matches(approval.grant, call, approval.digest) || o == nil || !o.Usable || !o.Determinate || o.Usage == nil || o.CompletionID == "" ||
		bill.Input == nil || bill.Output == nil || bill.WindowStart == nil || bill.WindowEnd == nil || bill.WindowEnd.After(time.Now()) {
		return conflict
	}
	raw, err := probeEvidenceBytes(directory, "model-preflight-bill-"+call.Execution+"-"+bill.EvidenceSHA256+".evidence", bill.EvidenceSHA256)
	if err != nil {
		return err
	}
	var proof singleKeyDayEvidence
	completion := sha256.Sum256([]byte(o.CompletionID))
	if decodeProbeJSON(raw, &proof) != nil || proof.ExecutionID != call.Execution || proof.PolicySHA256 != approval.digest ||
		proof.CompletionIDSHA256 != hex.EncodeToString(completion[:]) || proof.ResolvedModel != a.ResolvedModel || o.Model != approval.grant.expectedModel() ||
		!sha256Text.MatchString(proof.UpstreamKeyIDSHA256) || !sha256Text.MatchString(proof.UsageExportSHA256) || !sha256Text.MatchString(proof.CostExportSHA256) {
		return conflict
	}
	start := bill.WindowStart.UTC()
	if start != start.Truncate(24*time.Hour) || !bill.WindowEnd.Equal(start.Add(24*time.Hour)) {
		return conflict
	}
	usage, err := readKeyDayExport(directory, proof.UsageExportSHA256, proof.UpstreamKeyIDSHA256, start)
	if err != nil {
		return err
	}
	cost, err := readKeyDayExport(directory, proof.CostExportSHA256, proof.UpstreamKeyIDSHA256, start)
	if err != nil {
		return err
	}
	amount, ok := new(big.Rat).SetString(cost["amount_value"])
	if !ok || cost["amount_currency"] != "usd" || !amount.Mul(amount, big.NewRat(1000000, 1)).IsInt() ||
		amount.Num().Cmp(bill.AmountMicros) != 0 || usage["model"] != strings.TrimPrefix(proof.ResolvedModel, "openai/") ||
		!exportQuantity(usage["num_model_requests"], 1) || !exportQuantity(usage["input_tokens"], *bill.Input) || !exportQuantity(usage["output_tokens"], *bill.Output) {
		return conflict
	}
	return nil
}

func exportQuantity(value string, expected int) bool {
	got, ok := new(big.Rat).SetString(value)
	return ok && got.IsInt() && got.Num().Cmp(big.NewInt(int64(expected))) == 0
}

func readKeyDayExport(directory, digest, keyDigest string, start time.Time) (map[string]string, error) {
	const layout = "2006-01-02T15:04:05"
	raw, err := probeEvidenceBytes(directory, "model-preflight-keyday-"+digest+".csv", digest)
	if err != nil {
		return nil, err
	}
	rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil || len(rows) < 2 {
		return nil, errors.New("expected a key-filtered upstream CSV export")
	}
	startText, endText := start.Format(layout), start.Add(24*time.Hour).Format(layout)
	var selected map[string]string
	for _, row := range rows[1:] {
		entry := make(map[string]string, len(row))
		for i, name := range rows[0] {
			entry[name] = row[i]
		}
		key := sha256.Sum256([]byte(entry["api_key_id"]))
		if entry["api_key_id"] == "" || hex.EncodeToString(key[:]) != keyDigest ||
			strings.TrimSuffix(entry["start_time_iso"], "+00:00") != startText ||
			strings.TrimSuffix(entry["end_time_iso"], "+00:00") != endText {
			continue
		}
		if selected != nil {
			return nil, errors.New("multiple upstream rows match the credential and trial day")
		}
		selected = entry
	}
	if selected == nil {
		return nil, errors.New("no upstream row matches the credential and trial day")
	}
	return selected, nil
}
