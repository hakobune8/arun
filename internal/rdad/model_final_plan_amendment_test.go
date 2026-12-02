package rdad

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func TestFinalModelPlanAmendment(t *testing.T) {
	const builder = "builder"
	ctx := context.Background()
	rfcID := "rfc-" + strings.Repeat("5", 64) + "-1"
	candidate := strings.Repeat("e", 40)
	var sent atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		id := r.Header.Get("X-ARUN-Execution-ID")
		switch id {
		case "probe":
			writeLiveProbeResponse(w, id, 3, 1, "OK")
			return
		case rfcID:
			writeFinalPlanTestResponse(w, "rfc-completion", `{"goal":"Test recovery","scope":["Web"],"acceptance":["One result"]}`, 80, 32)
		case builder:
			writeFinalPlanTestResponse(w, "completion-builder", `{"edits":[{"path":"out.txt","content":"amended result"}]}`, 3, 1)
		default:
			t.Errorf("unexpected model execution %q", id)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	f, round, _ := installFreshFinalRound(t, srv, rfcID)
	inbox, err := filepath.EvalSymlinks(rdadtest.PrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	stateDir := rdadtest.PrivateTempDir(t)
	original := testPlan()
	original.Packages = original.Packages[:1]
	wp := &original.Packages[0]
	wp.Contract.TargetOS = "linux"
	wp.Contract.Conditions = []verify.Condition{{ID: "output", Path: "out.txt", SHA256: historyDigest([]byte("amended result"))}}
	wp.Attempts = []Revision{{Meter: "files", Units: 1, ProposalPaths: []string{"out.txt"}}}
	wp.Capabilities = []string{"isolated", "build-os:darwin", "verifier:" + strings.Repeat("a", 64)}
	oldPlanSHA, err := planHash(&original)
	if err != nil {
		t.Fatal(err)
	}
	writeProbeJSON(t, f.dir, finalPlanBeforeFile, original)
	revised := original
	revised.Version = "ip-linux-revision"
	revised.Packages = append([]Package(nil), original.Packages...)
	revised.Packages[0].Capabilities = []string{"engine:native", "os:linux", "build-os:linux", "isolated", "worker:linux-worker",
		"binary:" + strings.Repeat("b", 64), wp.Capabilities[2]}
	phaseSHA := func(plan Plan) (string, string) {
		path := writeProbeJSON(t, stateDir, "phase-grant.json", map[string]any{
			"directory": stateDir, "plan": plan, "proposalDirectory": inbox, "executionEnvironment": "operations",
		})
		return path, historyDigest(readHistoryFile(t, stateDir, "phase-grant.json"))
	}
	phaseGrant, phaseGrantSHA := phaseSHA(revised)
	planSHA, err := planHash(&revised)
	if err != nil {
		t.Fatal(err)
	}
	binding := round.Grants[2].Builder
	binding.PhaseGrant, binding.Inbox, binding.PlanOwner = phaseGrant, inbox, original.Owner
	binding.PlanSHA256, binding.WP, binding.BaseSHA = oldPlanSHA, wp.ID, wp.BaseSHA
	issue, details := []byte(`{"number":7}`), []byte("Write the local fixture result.")
	binding.IssueSHA256, binding.ContextSHA256 = historyDigest(issue), historyDigest(details)
	round.Grants[2].ContractSHA256, err = verify.ContractDigest(wp.Contract)
	if err != nil {
		t.Fatal(err)
	}
	writeHistoryFile(t, f.dir, "model-builder-builder-issue.json", issue)
	writeHistoryFile(t, f.dir, "model-builder-builder-context.txt", details)
	writeProbeJSON(t, f.dir, finalRoundFile, round)
	controller, _ := modelProposalController(t, &revised, stateDir, inbox, "", nil)
	controller.ProjectID = binding.ProjectID
	state := controller.newState()
	state.Work[wp.ID].State = "awaiting_proposal"
	if err := controller.save(state); err != nil {
		t.Fatal(err)
	}
	probe, err := f.run("probe", "")
	if !errors.Is(err, errAwaitingBilling) {
		t.Fatal(err)
	}
	rfc := RFCModelInput{ProjectID: "github-10", Generation: 2, Owner: round.Grants[1].Owner, SourceSHA256: strings.Repeat("c", 64), Title: "Exercise amendment"}
	if result, err := modelGatewayRFC(ctx, f.dir, rfcID, &rfc, func() error { return nil }, f.roots); !errors.Is(err, errAwaitingBilling) || result.Draft == nil {
		t.Fatalf("expected a saved RFC draft and retained reservation: %+v, %v", result, err)
	}
	before := readHistoryFile(t, f.dir, modelLedgerFile)
	originalApproval := readHistoryFile(t, f.dir, finalRoundFile)
	amend := finalPlanAmendment{Version: 1, RoundSHA256: historyDigest(originalApproval), LedgerSHA256: historyDigest(before), Execution: builder,
		PreviousPlanSHA256: oldPlanSHA, PlanSHA256: planSHA, PhaseGrantSHA256: phaseGrantSHA, Candidate: candidate,
		OwnerApproval: "owner-approved-plan", OperatorApproval: "operator-approved-amendment"}
	run := func(inspect bool, bill string) (PreflightResult, error) {
		return runApprovedGateway(ctx, f.dir, builder, bill, f.roots, inspect, true)
	}
	activate := func() error { return ActivateFinalModelPlanAmendment(ctx, f.dir, builder) }
	requireUnspent := func() {
		t.Helper()
		if sent.Load() != 2 || !bytes.Equal(before, readHistoryFile(t, f.dir, modelLedgerFile)) {
			t.Fatal("activation or its rejection spent or rewrote the prior reservations")
		}
	}
	writeProbeJSON(t, f.dir, finalPlanAmendmentFile, amend)
	if err := activate(); err == nil {
		t.Fatal("original candidate could activate the amendment")
	}
	t.Setenv("ARUN_MODEL_CANDIDATE", candidate)
	if _, err := run(false, ""); err == nil {
		t.Fatal("staging allowed dispatch")
	}
	t.Run("rejects changed ledger, source, authority or phase", func(t *testing.T) {
		wrong := amend
		wrong.LedgerSHA256 = strings.Repeat("f", 64)
		writeProbeJSON(t, f.dir, finalPlanAmendmentFile, wrong)
		if err := activate(); err == nil {
			t.Fatal("accepted unrelated ledger")
		}
		wrong = amend
		wrong.OperatorApproval = ""
		writeProbeJSON(t, f.dir, finalPlanAmendmentFile, wrong)
		if err := activate(); err == nil {
			t.Fatal("accepted missing operator authority")
		}
		writeProbeJSON(t, f.dir, finalPlanAmendmentFile, amend)
		writeHistoryFile(t, f.dir, "model-builder-builder-context.txt", []byte("Different context."))
		if err := activate(); err == nil {
			t.Fatal("accepted changed context")
		}
		writeHistoryFile(t, f.dir, "model-builder-builder-context.txt", details)
		altered := revised
		altered.Budget++
		_, wrong.PhaseGrantSHA256 = phaseSHA(altered)
		wrong.PlanSHA256, err = planHash(&altered)
		wrong.OperatorApproval = amend.OperatorApproval
		if err != nil {
			t.Fatal(err)
		}
		writeProbeJSON(t, f.dir, finalPlanAmendmentFile, wrong)
		if err := activate(); err == nil || !strings.Contains(err.Error(), "changed inputs or authority") {
			t.Fatalf("accepted expanded Builder authority: %v", err)
		}
		phaseSHA(revised)
		writeProbeJSON(t, f.dir, finalPlanAmendmentFile, amend)
		claimPath := filepath.Join(f.dir, finalModelSlot(2)+".claim")
		if err := os.Mkdir(claimPath, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := activate(); err == nil {
			t.Fatal("accepted a previously claimed slot")
		}
		if err := os.Remove(claimPath); err != nil {
			t.Fatal(err)
		}
		requireUnspent()
	})
	t.Run("rejects a predecessor with unconfirmed termination", func(t *testing.T) {
		var ledger probeLedger
		if err := decodeProbeJSON(before, &ledger); err != nil {
			t.Fatal(err)
		}
		ledger.Calls[1].Observation = nil
		if err := ledger.save(filepath.Join(f.dir, modelLedgerFile)); err != nil {
			t.Fatal(err)
		}
		pending := amend
		pending.LedgerSHA256 = historyDigest(readHistoryFile(t, f.dir, modelLedgerFile))
		writeProbeJSON(t, f.dir, finalPlanAmendmentFile, pending)
		if err := activate(); err == nil || !strings.Contains(err.Error(), "unconfirmed termination") {
			t.Fatalf("accepted a pending predecessor: %v", err)
		}
		writeHistoryFile(t, f.dir, modelLedgerFile, before)
		writeProbeJSON(t, f.dir, finalPlanAmendmentFile, amend)
		requireUnspent()
	})
	amendBytes := readHistoryFile(t, f.dir, finalPlanAmendmentFile)
	fence := finalPlanAmendmentState{raw: amendBytes, slot: 2}
	// Reproduce an interruption after publishing the fence and before saving the ledger.
	if err := fence.publishFence(f.dir, before); err != nil {
		t.Fatal(err)
	}
	if _, err := run(true, ""); err == nil || !strings.Contains(err.Error(), "must be recovered") {
		t.Fatalf("interrupted activation became ready: %v", err)
	}
	requireUnspent()
	for range 2 {
		if err := activate(); err != nil || sent.Load() != 2 {
			t.Fatalf("activation did not recover idempotently without sending: %v", err)
		}
	}
	preDispatch := readHistoryFile(t, f.dir, modelLedgerFile)
	var previous, after probeLedger
	if decodeProbeJSON(before, &previous) != nil || decodeProbeJSON(preDispatch, &after) != nil ||
		after.FinalPlanSHA256 != historyDigest(amendBytes) || !reflect.DeepEqual(after.Calls, previous.Calls) ||
		!bytes.Equal(originalApproval, readHistoryFile(t, f.dir, finalRoundFile)) {
		t.Fatal("activation did not preserve the original approval and both earlier executions")
	}
	for _, wrongCandidate := range []string{finalFixtureCommit, strings.Repeat("f", 40)} {
		t.Setenv("ARUN_MODEL_CANDIDATE", wrongCandidate)
		if _, err := run(false, ""); err == nil || sent.Load() != 2 {
			t.Fatal("a different candidate could dispatch")
		}
	}
	t.Setenv("ARUN_MODEL_CANDIDATE", candidate)
	if preview, err := run(true, ""); err != nil || preview.Status != "ready" || sent.Load() != 2 {
		t.Fatalf("amended Builder did not become ready without sending: %+v %v", preview, err)
	}
	var contenders sync.WaitGroup
	for range 2 {
		contenders.Add(1)
		go func() {
			defer contenders.Done()
			result, err := run(false, "")
			if errors.Is(err, ErrBusy) {
				return
			}
			policy := modelStateDigest([]byte(modelStateDigest([]byte(amend.RoundSHA256+":"+builder)) + ":" + historyDigest(amendBytes)))
			if !errors.Is(err, errAwaitingBilling) || result.Observation == nil || result.Observation.ProposalSHA256 == "" || result.Policy != policy {
				t.Errorf("unexpected amended dispatch: %+v %v", result, err)
			}
		}()
	}
	contenders.Wait()
	if replay, err := run(false, ""); !errors.Is(err, errAwaitingBilling) || replay.Observation == nil || sent.Load() != 3 {
		t.Fatalf("saved proposal did not replay exactly once: %+v %v", replay, err)
	}
	var published Proposal
	if err := decodeProbeJSON(readHistoryFile(t, inbox, wp.ID+"-r1.json"), &published); err != nil ||
		published.PlanVersion != revised.Version || published.Model == nil || published.Model.PlanSHA256 != amend.PlanSHA256 {
		t.Fatalf("published proposal did not bind the amended plan: %v", err)
	}
	bill := f.bill(t, &probe, "late-probe-bill", 3, 1, 5)
	writeProbeJSON(t, f.dir, "late-bill.json", bill)
	if settled, err := f.run("probe", "late-bill.json"); err != nil || settled.Status != "settled" || settled.Policy != probe.Policy || sent.Load() != 3 {
		t.Fatalf("earlier billing no longer accepts its original policy: %+v %v", settled, err)
	}
	result, err := run(true, "")
	if err != nil {
		t.Fatal(err)
	}
	bill = f.bill(t, &result, "amended-builder-bill", 3, 1, 5)
	writeProbeJSON(t, f.dir, "amended-bill.json", bill)
	if settled, err := run(false, "amended-bill.json"); err != nil || settled.Status != "settled" || settled.Policy != result.Policy || sent.Load() != 3 {
		t.Fatalf("late billing for the amended execution: %+v %v", settled, err)
	}
	afterDispatch := readHistoryFile(t, f.dir, modelLedgerFile)
	for _, old := range [][]byte{before, preDispatch} {
		writeHistoryFile(t, f.dir, modelLedgerFile, old)
		if _, err := run(false, ""); err == nil || sent.Load() != 3 {
			t.Fatal("rewinding only the ledger permitted a new dispatch")
		}
	}
	writeHistoryFile(t, f.dir, modelLedgerFile, afterDispatch)
	if err := os.Remove(filepath.Join(f.dir, finalPlanAmendmentFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := run(false, ""); err == nil || sent.Load() != 3 {
		t.Fatal("missing amendment allowed dispatch")
	}
}

func writeFinalPlanTestResponse(w http.ResponseWriter, id, content string, input, output int) {
	message := map[string]any{"type": "message", "role": "assistant", "status": "completed",
		"content": []map[string]string{{"type": "output_text", "text": content}}}
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "response", "id": id, "model": "backend/pinned", "status": "completed",
		"output": []any{message}, "usage": map[string]int{"input_tokens": input, "output_tokens": output}})
}
