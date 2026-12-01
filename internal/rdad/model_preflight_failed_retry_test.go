package rdad

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

func TestFinalRetryRequiresSamePlanAndSignedFailure(t *testing.T) {
	dir := rdadtest.PrivateTempDir(t)
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(value any) []byte {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	put := func(stem string, value any) string {
		raw := encode(value)
		digest := historyDigest(raw)
		writeHistoryFile(t, dir, stem+digest+".evidence", raw)
		return digest
	}
	condition := verify.Condition{ID: "display", Path: "review/result.json", VerifierSHA256: strings.Repeat("1", 64)}
	contract := verify.Contract{Version: "v1", TargetOS: "linux", Conditions: []verify.Condition{condition}}
	contractDigest, err := verify.ContractDigest(contract)
	if err != nil {
		t.Fatal(err)
	}
	base, candidate := strings.Repeat("a", 40), strings.Repeat("b", 40)
	until := time.Now().UTC().Truncate(time.Second)
	plan := Plan{Goal: finalValidationGoal, Phase: "final-wp03", Owner: "owner", Version: "v1", Expires: until, Budget: 2,
		Operations: []string{"build", "verify"}, Packages: []Package{{ID: builderWP, BaseSHA: base,
			Capabilities: []string{"verifier:" + hex.EncodeToString(pub)}, Contract: contract,
			Attempts: []Revision{{Meter: "files", Units: 2, ProposalPaths: []string{"web/src/ProjectsPage.tsx"}}}}}}
	planDigest, err := planHash(&plan)
	if err != nil {
		t.Fatal(err)
	}
	binding := modelProposalBinding{WP: builderWP, PlanOwner: plan.Owner, PlanSHA256: planDigest,
		BaseSHA: base, Revision: 1, ProjectID: "project", ContextSHA256: strings.Repeat("2", 64)}
	previous := gatewayGrant{preflightPolicy: preflightPolicy{Environment: "rancher-desktop", Goal: plan.Goal, Expires: until},
		ContractSHA256: contractDigest, Builder: &binding, BillingSource: "invoice"}
	parent := probeApproval{grant: &previous, digest: strings.Repeat("3", 64)}
	call := probeCall{Execution: "r4", Observation: &gatewayObservation{Usable: true, Determinate: true, ProposalSHA256: strings.Repeat("4", 64)}}
	call.Billing = &gatewayBilling{Attribution: "attributed_window", WindowEnd: &until}

	attemptID := (&Controller{planSHA: planDigest}).attemptID("", builderWP, 1)
	request := verify.Request{Commit: candidate, ExecutionID: attemptID, AttemptID: attemptID}
	jobID, err := verifylink.JobID(&verifylink.Job{Version: verifylink.Version, Request: request, Contract: contract})
	if err != nil {
		t.Fatal(err)
	}
	manifest := verify.Manifest{Request: request, ObservedAt: until, ContractVersion: contract.Version, ContractSHA256: contractDigest,
		TargetOS: "linux", ActualOS: "linux", Status: verify.Fail, ExitCode: 1,
		Conditions: []verify.ConditionResult{{ID: condition.ID, Path: condition.Path, VerifierSHA256: condition.VerifierSHA256, Status: verify.Fail}}}
	manifestDigest := historyDigest(encode(manifest))
	payload := encode(verifylink.Payload{Version: verifylink.Version, JobID: jobID,
		Result: verify.Result{Status: verify.Fail, Manifest: manifest, ManifestSHA256: manifestDigest}})
	signature := ed25519.Sign(key, payload)
	receipt := put("model-preflight-failed-receipt-", verifylink.Envelope{Payload: payload, Signature: signature})

	plan.Expires = until.Add(time.Hour)
	resumed, nextBinding := previous, binding
	resumed.Expires, resumed.Builder = plan.Expires, &nextBinding
	nextBinding.PlanSHA256, err = planHash(&plan)
	if err != nil {
		t.Fatal(err)
	}
	nextBinding.ContextSHA256 = strings.Repeat("5", 64)
	approval := probeFailedRetry{ApprovalRef: "owner-retry", PreviousExecutionID: call.Execution, PreviousPolicySHA256: parent.digest,
		SourceProposalSHA256: call.Observation.ProposalSHA256, CandidateSHA: candidate, ContextSHA256: nextBinding.ContextSHA256,
		ManifestSHA256: manifestDigest, ReceiptSHA256: receipt, PreviousWindowEnd: until, RenewedPlan: plan}
	check := func(approval probeFailedRetry, grant gatewayGrant) error {
		next := probeSuccession{ApprovalRef: "owner-retry", Grant: grant,
			FailedRetrySHA256: put("model-preflight-failed-retry-", approval)}
		return next.validateFailedCandidateRetry(dir, &parent, &call)
	}
	if err := check(approval, resumed); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*probeFailedRetry, *gatewayGrant){
		"other project":         func(_ *probeFailedRetry, g *gatewayGrant) { g.Builder.ProjectID = "other" },
		"other source proposal": func(a *probeFailedRetry, _ *gatewayGrant) { a.SourceProposalSHA256 = strings.Repeat("6", 64) },
		"other candidate":       func(a *probeFailedRetry, _ *gatewayGrant) { a.CandidateSHA = strings.Repeat("c", 40) },
		"other context":         func(_ *probeFailedRetry, g *gatewayGrant) { g.Builder.ContextSHA256 = strings.Repeat("7", 64) },
		"other deadline":        func(_ *probeFailedRetry, g *gatewayGrant) { g.Expires = g.Expires.Add(time.Hour) },
		"other billing window":  func(a *probeFailedRetry, _ *gatewayGrant) { a.PreviousWindowEnd = a.PreviousWindowEnd.Add(-time.Hour) },
		"invalid signature": func(a *probeFailedRetry, _ *gatewayGrant) {
			invalid := make([]byte, ed25519.SignatureSize)
			a.ReceiptSHA256 = put("model-preflight-failed-receipt-", verifylink.Envelope{Payload: payload, Signature: invalid})
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed, grant, builder := approval, resumed, nextBinding
			grant.Builder = &builder
			change(&changed, &grant)
			if err := check(changed, grant); err == nil {
				t.Fatal("admitted an unapproved retry")
			}
		})
	}
}
