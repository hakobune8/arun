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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const finalFixtureCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func installFreshFinalRound(t *testing.T, srv *httptest.Server, optionalRFC string) (*liveProbeTest, finalModelRound, []byte) {
	t.Helper()
	f := installLiveProbeTest(t, srv)
	var probe gatewayGrant
	legacy := filepath.Join(f.dir, "model-preflight-grant.json")
	if err := readPreflight(legacy, &probe); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(legacy); err != nil {
		t.Fatal(err)
	}
	probe.Environment, probe.Executions = "operations", []string{"probe"}
	probe.MaxCalls, probe.MaxTokens, probe.MaxSeconds = 3, 1152, 30
	cost := int64(1536)
	probe.Pricing.MaxCostMicros = &cost
	builder := probe
	builder.Executions, builder.WorkPackage, builder.Endpoint = []string{"builder"}, builderWP, srv.URL+gatewayResponsesPath
	builder.Builder = &modelProposalBinding{PlanSHA256: strings.Repeat("a", 64), IssueSHA256: strings.Repeat("b", 64), ContextSHA256: strings.Repeat("c", 64),
		PhaseGrant: filepath.Join(f.dir, "unused-phase"), Inbox: f.dir, ProjectID: "fixture-project", WP: "WP-03", Revision: 1, BaseSHA: finalFixtureCommit}
	previous := readHistoryFile(t, f.dir, modelLedgerFile)
	round := finalModelRound{Version: 1, Candidate: finalFixtureCommit, ApprovalRef: "final-fixture", PreviousLedger: historyDigest(previous),
		RetainUnbilled: true, Additional: modelRoundBudget{Calls: 3, Tokens: 1152, Seconds: 30, CostMicros: 1536}, Grants: []gatewayGrant{probe, builder}}
	if optionalRFC != "" {
		rfc := probe
		rfc.Executions, rfc.WorkPackage, rfc.Endpoint = []string{optionalRFC}, "RFC", srv.URL+gatewayResponsesPath
		rfc.RFC = &rfcModelBinding{ProjectID: "github-10", Generation: 2}
		rfc.InputTokenCap, rfc.OutputTokenCap = 1024, 64
		rfc.Controls.InputTokenCap, rfc.Controls.OutputTokenCap = 1024, 64
		round.Grants = []gatewayGrant{probe, rfc, builder}
	}
	writeHistoryFile(t, f.dir, finalBaseFile, previous)
	for i := range round.Grants {
		writeHistoryFile(t, f.dir, finalModelSlot(i)+"-controls.evidence", []byte("synthetic upstream bound"))
	}
	writeProbeJSON(t, f.dir, finalRoundFile, round)
	t.Setenv(modelEnvironmentSetting, "operations")
	t.Setenv("ARUN_MODEL_CANDIDATE", finalFixtureCommit)
	t.Setenv("ARUN_MODEL_KEY_FILE", probe.KeyFile)
	t.Setenv("ARUN_MODEL_BUDGET_DIRECTORY", f.dir)
	return f, round, previous
}

func TestFinalModelRoundRejectsBeforeSending(t *testing.T) {
	for _, name := range []string{"candidate", "credential", "ledger directory", "expired", "budget", "old archive", "wrong authority"} {
		t.Run(name, func(t *testing.T) {
			var sent atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				writeLiveProbeResponse(w, "probe", 3, 1, "OK")
			}))
			defer srv.Close()
			f, round, before := installFreshFinalRound(t, srv, "")
			switch name {
			case "candidate":
				t.Setenv("ARUN_MODEL_CANDIDATE", strings.Repeat("b", 40))
			case "credential":
				t.Setenv("ARUN_MODEL_KEY_FILE", filepath.Join(f.dir, "unrelated"))
			case "ledger directory":
				t.Setenv("ARUN_MODEL_BUDGET_DIRECTORY", filepath.Join(f.dir, "unrelated"))
			case "expired":
				round.Grants[0].Expires = time.Now().Add(-time.Minute)
			case "budget":
				round.Additional.CostMicros = 1
			case "old archive":
				writeHistoryFile(t, f.dir, finalBaseFile, []byte("different protected ledger"))
			case "wrong authority":
				round.Grants[1].Environment = "rancher-desktop"
			}
			writeProbeJSON(t, f.dir, finalRoundFile, round)
			if _, err := f.run("probe", ""); err == nil || sent.Load() != 0 || !bytes.Equal(before, readHistoryFile(t, f.dir, modelLedgerFile)) {
				t.Fatalf("a rejected grant changed the ledger or sent a request: %v", err)
			}
		})
	}
}

func TestFinalModelRoundRetainsUnknownResultAndFencesRollback(t *testing.T) {
	var sent atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sent.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	f, round, before := installFreshFinalRound(t, srv, "")
	for range 2 {
		result, err := f.run("probe", "")
		if !errors.Is(err, errAwaitingBilling) || result.ReservedCostMicros == nil || *result.ReservedCostMicros != 12 || sent.Load() != 1 {
			t.Fatalf("unknown response was retried or not retained: %+v %v", result, err)
		}
	}
	if result, err := runApprovedGateway(context.Background(), f.dir, "builder", "", f.roots, false, true); err == nil || result.Status != "blocked" || sent.Load() != 1 {
		t.Fatalf("unconfirmed predecessor allowed the next dispatch: %+v %v", result, err)
	}
	round.ApprovalRef = "different approval"
	writeProbeJSON(t, f.dir, finalRoundFile, round)
	if _, err := f.run("probe", ""); err == nil || sent.Load() != 1 {
		t.Fatal("an issued approval could be replaced")
	}
	if err := os.WriteFile(filepath.Join(f.dir, modelLedgerFile), before, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run("probe", ""); err == nil || sent.Load() != 1 {
		t.Fatal("a dispatch claim was ignored after rolling back the ledger")
	}
}

func TestFinalModelRoundDebitsRFCOnceAndAccountsOnce(t *testing.T) {
	execution := "rfc-" + strings.Repeat("5", 64) + "-1"
	var requests atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("X-ARUN-Execution-ID") == "probe" {
			writeLiveProbeResponse(w, "probe", 3, 1, "OK")
			return
		}
		if r.Header.Get("X-ARUN-Execution-ID") != execution || r.URL.Path != gatewayResponsesPath {
			t.Error("unapproved request")
		}
		output := map[string]any{"type": "message", "role": "assistant", "status": "completed",
			"content": []any{map[string]string{"type": "output_text", "text": `{"goal":"Test two projects","scope":["Web"],"acceptance":["One result"]}`}}}
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "response", "status": "completed", "id": "rfc-round-result",
			"model": "backend/pinned", "usage": map[string]int{"input_tokens": 80, "output_tokens": 32}, "output": []any{output}})
	}))
	defer srv.Close()
	f, round, _ := installFreshFinalRound(t, srv, execution)
	// Preserve the budget approver's recorded identity independently from the
	// login the Controller verified when the project was registered.
	const budgetOwner = "ARUN owner (chat approval)"
	for i := range round.Grants {
		round.Grants[i].Owner = budgetOwner
	}
	round.Grants[1].RFC.ProjectOwner = "owner"
	// The RFC sub-allocation must fit together with both other requests.
	limit := round.Additional.CostMicros
	round.Additional.CostMicros = 1152
	writeProbeJSON(t, f.dir, finalRoundFile, round)
	if _, err := f.run("probe", ""); err == nil || requests.Load() != 0 {
		t.Fatal("the distinct RFC allocation escaped the combined ceiling")
	}
	round.Additional.CostMicros = limit
	writeProbeJSON(t, f.dir, finalRoundFile, round)
	probe, err := f.run("probe", "")
	if !errors.Is(err, errAwaitingBilling) || probe.GoalBalance.RemainingCalls != 2 {
		t.Fatalf("first reservation: %+v %v", probe, err)
	}
	input := RFCModelInput{ProjectID: "github-10", Generation: 2, Owner: "owner", SourceSHA256: strings.Repeat("c", 64), Title: "Exercise both projects"}
	ctx := context.Background()
	allow := func() error { return nil }
	for _, login := range []string{budgetOwner, "other-owner"} {
		mismatch := input
		mismatch.Owner = login
		outcome, err := modelGatewayRFC(ctx, f.dir, execution, &mismatch, allow, f.roots)
		if err == nil || outcome.Reserved || requests.Load() != 1 {
			t.Fatalf("RFC accepted unrelated project owner %q: %+v %v", login, outcome, err)
		}
	}
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			outcome, err := modelGatewayRFC(ctx, f.dir, execution, &input, allow, f.roots)
			if errors.Is(err, ErrBusy) {
				return
			}
			if !errors.Is(err, errAwaitingBilling) || outcome.Draft == nil || !outcome.Reserved {
				t.Errorf("RFC observation: %+v %v", outcome, err)
			}
		}()
	}
	workers.Wait()
	if requests.Load() != 2 {
		t.Fatal("concurrent repeat sent the RFC twice")
	}
	if outcome, err := modelGatewayRFC(ctx, f.dir, execution, &input, allow, f.roots); !errors.Is(err, errAwaitingBilling) ||
		outcome.Draft == nil || requests.Load() != 2 {
		t.Fatalf("replay did not recover the saved RFC: %+v %v", outcome, err)
	}
	financial, err := ModelGatewayRFCAccounting(ctx, f.dir, execution, "")
	if err != nil || financial.ReservedCostMicros == nil || *financial.ReservedCostMicros != 1152 || financial.GoalBalance.RemainingCostMicros != 372 {
		t.Fatalf("RFC reservation not charged to the shared ledger: %+v %v", financial, err)
	}
	bill := f.bill(t, &financial, "final-rfc-line", 80, 32, 144)
	bill["completionId"] = "rfc-round-result"
	writeProbeJSON(t, f.dir, "round-bill.json", bill)
	for range 2 {
		got, err := ModelGatewayRFCAccounting(ctx, f.dir, execution, "round-bill.json")
		if err != nil || got.Status != "settled" || got.GoalBalance.RemainingCostMicros != 1380 || requests.Load() != 2 {
			t.Fatalf("RFC accounting was not idempotent: %+v %v", got, err)
		}
	}
}
