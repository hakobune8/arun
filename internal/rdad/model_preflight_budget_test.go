package rdad

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestFinalValidationBudgetAndKeyDay(t *testing.T) {
	dir := rdadtest.PrivateTempDir(t)
	tariff := int64(50000)
	inputRate, outputRate, maxReserve, newLimit := int64(4600000), int64(10000000), int64(205200), int64(500000)
	controls := []byte(`{"currentRoute":{"modelName":"test-alias","providerModel":"openai/gpt-6.2-sol"}}`)
	contract := strings.Repeat("b", 64)
	third := &gatewayGrant{
		preflightPolicy: preflightPolicy{Environment: "rancher-desktop", Goal: finalValidationGoal, Model: "test-alias"},
		WorkPackage:     "WP-01", Provider: "stapis-k3s", Owner: "owner", Operator: "operator", Executions: []string{"r3"},
		BillingSource: "upstream", BillingCorrelation: "period_only", Controls: gatewayControls{EvidenceSHA256: historyDigest(controls)},
		Pricing: probePricing{Currency: "USD", Version: "pricing", GPUMode: "not_applicable", MaxCostMicros: &tariff},
	}
	history := probeHistory{{}, {}, {grant: third, digest: strings.Repeat("a", 64), controlsFile: "third.evidence"}}
	writeHistoryFile(t, dir, "third.evidence", controls)
	writeHistoryFile(t, dir, "model-preflight-revision-4-controls.evidence", controls)
	writeHistoryFile(t, dir, "model-preflight-revision-5-controls.evidence", controls)
	expires := time.Now().Add(30 * time.Minute)
	amendment := probeBudgetAmendment{
		ApprovalRef: "validation-owner-approval", Environment: third.Environment, Goal: third.Goal, Provider: third.Provider,
		Owner: third.Owner, Operator: third.Operator, PriorExecution: third.Executions[0], PriorPolicySHA256: history[2].digest,
		ContractSHA256: contract, ResolvedModel: "openai/gpt-6.2-sol", MaxCalls: 5, MaxCostMicrosUSD: newLimit, Expires: expires,
	}
	writeEvidence := func(stem string, value any) string {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		digest := historyDigest(raw)
		writeHistoryFile(t, dir, stem+digest+".evidence", raw)
		return digest
	}
	amendmentSHA := writeEvidence("model-preflight-budget-", amendment)
	fourth := *third
	fourth.Builder = &modelProposalBinding{WebAssets: true, PlanOwner: "test-user", ProjectID: "test-project"}
	fourth.WorkPackage, fourth.ContractSHA256, fourth.Expires = builderWP, contract, expires
	fourth.InputTokenCap, fourth.OutputTokenCap, fourth.TimeoutSeconds = 12000, 15000, 300
	fourth.Pricing.MaxCostMicros = &newLimit
	fourth.Pricing.InputMicrosPerMillion, fourth.Pricing.OutputMicrosPerMillion = &inputRate, &outputRate
	s := probeSuccession{Grant: fourth, ApprovalRef: amendment.ApprovalRef, MaxReservationMicros: &maxReserve}
	if err := s.validateBudget(dir, history, 4); err == nil {
		t.Fatal("raised budget without an amendment")
	}
	s.BudgetApprovalSHA256 = amendmentSHA
	if err := s.validateBudget(dir, history, 4); err != nil {
		t.Fatal(err)
	}
	history = append(history, probeApproval{grant: &fourth, budgetApproval: amendmentSHA})
	if err := s.validateBudget(dir, history, 5); err != nil {
		t.Fatal(err)
	}
	revised := *s.Grant.Builder
	revised.ProjectID = "unrelated-project"
	s.Grant.Builder = &revised
	if err := s.validateBudget(dir, history, 5); err == nil {
		t.Fatal("permitted a fifth call on another project")
	}
	revised.ProjectID, revised.PlanOwner = fourth.Builder.ProjectID, "other-user"
	if err := s.validateBudget(dir, history, 5); err == nil {
		t.Fatal("permitted a fifth call under another phase owner")
	}

	start := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	end, reserved := start.Add(24*time.Hour), start.Add(time.Hour)
	input, output := 10, 5
	call := &probeCall{Execution: "r3", ReservedAt: &reserved, Observation: &gatewayObservation{
		Usable: true, Determinate: true, Model: third.Model, CompletionID: "response-r3", ElapsedMillis: 1000,
		Usage: &gatewayTokens{Input: &input, Output: &output},
	}}
	key := "api-key-identifier"
	day := start.Format("2006-01-02T15:04:05")
	dayEnd := end.Format("2006-01-02T15:04:05")
	putCSV := func(content string) string {
		hash := historyDigest([]byte(content))
		writeHistoryFile(t, dir, "model-preflight-keyday-"+hash+".csv", []byte(content))
		return hash
	}
	prefix := key + "," + day + "," + dayEnd + ","
	usageHeader := "api_key_id,start_time_iso,end_time_iso,model,num_model_requests,input_tokens,output_tokens\n"
	proof := singleKeyDayEvidence{
		ExecutionID: call.Execution, PolicySHA256: history[2].digest, CompletionIDSHA256: historyDigest([]byte(call.Observation.CompletionID)),
		ResolvedModel: amendment.ResolvedModel, UpstreamKeyIDSHA256: historyDigest([]byte(key)),
		UsageExportSHA256: putCSV(usageHeader + prefix + "gpt-6.2-sol,1.0,10.0,5.0\n"),
		CostExportSHA256:  putCSV("api_key_id,start_time_iso,end_time_iso,amount_currency,amount_value\n" + prefix + "usd,0.0000700\n"),
	}
	bill := gatewayBilling{
		ExecutionID: call.Execution, PolicySHA256: history[2].digest, Attribution: "single_key_day", LineID: "cost-r3", Source: third.BillingSource,
		BudgetApprovalSHA256: amendmentSHA, TariffVersion: third.Pricing.Version, Input: &input, Output: &output, AmountMicros: big.NewInt(70),
		WindowStart: &start, WindowEnd: &end, Currency: "USD",
	}
	bill.EvidenceSHA256 = writeEvidence("model-preflight-bill-r3-", proof)
	if err := verifySingleKeyDay(dir, &history[2], call, &bill); err != nil {
		t.Fatal(err)
	}
	ambiguous := proof
	ambiguous.UsageExportSHA256 = putCSV(usageHeader + prefix + "gpt-6.2-sol,2.0,10.0,5.0\n")
	wrongKey := proof
	wrongKey.UpstreamKeyIDSHA256 = historyDigest([]byte("other-key"))
	wrongResponse := proof
	wrongResponse.CompletionIDSHA256 = historyDigest([]byte("response-not-r3"))
	for _, invalid := range []singleKeyDayEvidence{ambiguous, wrongKey, wrongResponse} {
		bill.EvidenceSHA256 = writeEvidence("model-preflight-bill-r3-", invalid)
		if err := verifySingleKeyDay(dir, &history[2], call, &bill); err == nil {
			t.Fatal("accepted unaffiliated or ambiguous independent billing")
		}
	}
}
