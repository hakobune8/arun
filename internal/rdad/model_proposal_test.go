package rdad

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/admission"
	"github.com/hakobune8/arun/internal/rdad/gittool"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"github.com/hakobune8/arun/internal/rdad/rdadtest/signedfixture"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

func TestArchiveFixtureSigner(t *testing.T) { signedfixture.Serve(t) }

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == native.WorkerArg {
		if err := native.MainWorker(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestModelGatewayProposalFeedsNative(t *testing.T) {
	for _, scenario := range []string{"valid", "web assets", "model edits generated assets", "wrong path", "tool call", "unsettled predecessor", "over budget", "changed input", "revoked phase", "unstarted phase", "wrong project",
		"final operations", "final validation history", "final wrong phase", "scoped proposal", "scoped wrong version", "scoped missing reference"} {
		t.Run(scenario, func(t *testing.T) {
			webGrant := os.Getenv("ARUN_WP03_WEB_FIXTURE_GRANT")
			if webGrant != "" && scenario != "valid" {
				t.Skip("the Web fixture supplies only the admitted proposal")
			}
			var calls atomic.Int32
			final := strings.HasPrefix(scenario, "final ")
			scoped := strings.HasPrefix(scenario, "scoped ")
			historical := scenario == "final validation history"
			fresh := final && !historical
			expectedBuilderCalls := int32(2)
			if historical {
				expectedBuilderCalls++
			}
			var dir string
			const content = "content supplied by the fixture model\n"
			const asset = "internal/server/static/assets/main.js"
			const built = "export const built = true\n"
			webAssets := scenario == "web assets" || scenario == "model edits generated assets"
			const issue = `{"repository":"example/arun","number":7,"title":"Show next action"}`
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				execution := r.Header.Get("X-ARUN-Execution-ID")
				if execution == "one" || execution == "final-probe" {
					writeLiveProbeResponse(w, execution, 3, 1, "OK")
					return
				}
				if execution != "builder" || r.URL.Path != gatewayResponsesPath {
					t.Errorf("unexpected model execution %s / %s", execution, r.URL.Path)
				}
				var request struct {
					Input []struct{ Content []struct{ Text string } }
					Tools []json.RawMessage
				}
				var ledger probeLedger
				err := readPreflight(filepath.Join(dir, "model-preflight-ledger.json"), &ledger)
				if err != nil || len(ledger.Calls) != int(expectedBuilderCalls) {
					t.Errorf("missing durable model reservation: %v", err)
					return
				}
				last := ledger.Calls[len(ledger.Calls)-1]
				policy := ledger.SuccessorSHA256
				if final {
					policy = modelStateDigest([]byte(ledger.FinalRoundSHA256 + ":" + execution))
				}
				if last.Execution != execution || policy != r.Header.Get("X-ARUN-Policy-SHA256") || last.Observation != nil ||
					json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Input) != 1 || len(request.Input[0].Content) != 1 ||
					!strings.Contains(request.Input[0].Content[0].Text, issue) || len(request.Tools) != 0 {
					t.Error("the approved request was not bound to a durable model reservation")
				}
				path, input := "out.txt", 3
				if scenario == "wrong path" {
					path = "unapproved.txt"
				}
				if scenario == "model edits generated assets" {
					path = asset
				}
				if scenario == "over budget" {
					input = 5
				}
				edits, _ := json.Marshal(map[string][]native.Edit{"edits": {{Path: path, Content: content}}})
				output := []any{map[string]any{"type": "message", "role": "assistant", "status": "completed",
					"content": []map[string]string{{"type": "output_text", "text": string(edits)}}}}
				if scenario == "tool call" {
					output = append(output, map[string]string{"type": "function_call", "name": "write_file"})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"object": "response", "id": "completion-builder", "model": "backend/pinned",
					"status": "completed", "output": output, "usage": map[string]int{"input_tokens": input, "output_tokens": 1, "total_tokens": input + 1}})
			}))
			defer srv.Close()
			f := installLiveProbeTest(t, srv)
			dir = f.dir
			f.grant["executions"], f.grant["maxCalls"] = []string{"one"}, 1
			grantFile := writeProbeJSON(t, dir, "model-preflight-grant.json", f.grant)
			var old PreflightResult
			var audit string
			if !fresh {
				var err error
				old, err = f.run("one", "")
				if !errors.Is(err, errAwaitingBilling) {
					t.Fatal(err)
				}
				if !historical && scenario != "unsettled predecessor" {
					bill := f.bill(t, &old, "prior-bill", 3, 1, 5)
					audit = bill["evidenceSHA256"].(string)
					writeProbeJSON(t, dir, "bill.json", bill)
					if old, err = f.run("one", "bill.json"); err != nil {
						t.Fatal(err)
					}
				}
			}
			var grant gatewayGrant
			if err := readPreflight(grantFile, &grant); err != nil {
				t.Fatal(err)
			}
			inbox, err := filepath.EvalSymlinks(rdadtest.PrivateTempDir(t))
			if err != nil {
				t.Fatal(err)
			}
			stateDir := rdadtest.PrivateTempDir(t)
			plan := testPlan()
			plan.Packages = plan.Packages[:1]
			plan.Operations = append(plan.Operations, "decide")
			wp := &plan.Packages[0]
			wp.Attempts = []Revision{{Meter: "files", Units: 1, ProposalPaths: []string{"out.txt"}}}
			wp.Contract.Conditions = []verify.Condition{{ID: "output", Path: "out.txt", SHA256: historyDigest([]byte(content))}}
			if scoped {
				plan.ModelScope = &admission.Identity{Project: "github-10", Generation: 2}
				wp.ModelPreset = &admission.Preset{ID: "approved-builder", Version: "v2", Deployment: grant.ResolvedModel,
					Route: srv.URL + gatewayResponsesPath, LimitMicros: *grant.Pricing.MaxCostMicros,
					Profile: &admission.ModelProfile{GatewayID: "fixture-gateway", Model: grant.Model, ModelVersion: "backend-v1",
						HarnessVersion: ProposalResponsesHarnessVersion, DataClass: "synthetic", Currency: grant.Pricing.Currency,
						ContextTokens: 16, InputTokens: 4, OutputTokens: 4, TimeoutSeconds: 5, MaxSeconds: 30, MaxCalls: 2, MaxAttempts: 1}}
			}
			if webAssets {
				wp.Attempts[0].Units = 2
				wp.Attempts[0].ProposalPaths = append(wp.Attempts[0].ProposalPaths, asset)
				wp.Contract.Conditions = append(wp.Contract.Conditions, verify.Condition{ID: "built", Path: asset, SHA256: historyDigest([]byte(built))})
			}
			repo := ""
			var verifier *verifylink.Config
			if (scenario == "valid" || final && scenario != "final wrong phase") && webGrant == "" {
				verifier = modelProposalVerifier(t)
				if verifier != nil {
					wp.Contract.TargetOS = verifier.TargetOS
					wp.Capabilities = append(wp.Capabilities, "build-os:"+runtime.GOOS, "verifier:"+verifier.PublicKey)
				}
			}
			if (scenario == "valid" || scenario == "web assets" || final && scenario != "final wrong phase") && webGrant == "" && native.Supported() {
				repo = rdadtest.PrivateTempDir(t)
				wp.BaseSHA = modelFixtureBase(t, repo)
				if verifier == nil && runtime.GOOS != "linux" {
					verifier = signedfixture.Config(t)
					wp.Capabilities = append(wp.Capabilities, "build-os:"+runtime.GOOS, "verifier:"+verifier.PublicKey)
				}
			}
			if verifier != nil && repo == "" {
				t.Fatal("independent verification fixture requires isolated Native execution")
			}
			const projectID = "fixture-project"
			var controller *Controller
			var independent *verifylink.Client
			phaseGrant := webGrant
			if webGrant != "" {
				data, err := privateProbeBytes(webGrant, maxProbeFileBytes)
				if err != nil {
					t.Fatal(err)
				}
				var cfg struct {
					Plan              Plan
					ProposalDirectory string
				}
				if err := json.Unmarshal(data, &cfg); err != nil || len(cfg.Plan.Packages) != 1 ||
					cfg.Plan.Goal != "wp03-web-fixture" || cfg.Plan.Packages[0].ID != builderWP {
					t.Fatalf("invalid Web model proposal fixture: %v", err)
				}
				plan, inbox = cfg.Plan, cfg.ProposalDirectory
				wp = &plan.Packages[0]
			} else {
				controller, independent = modelProposalController(t, &plan, stateDir, inbox, repo, verifier)
				controller.ProjectID = projectID
				if scenario != "unstarted phase" {
					st, err := controller.Start(context.Background(), "builder-fixture")
					if err != nil || st.Work[wp.ID].State != "awaiting_proposal" {
						t.Fatalf("phase did not wait for an authorized proposal: %+v %v", st, err)
					}
				}
			}
			planID, _ := planHash(&plan)
			contract, _ := verify.ContractDigest(wp.Contract)
			const details = "Update the output in the synthetic repository."
			if scenario == "revoked phase" {
				plan.Revoked = true
			}
			environment := "rancher-desktop"
			if fresh {
				environment = "operations"
			}
			if phaseGrant == "" {
				phaseEnvironment := environment
				if scenario == "final wrong phase" {
					phaseEnvironment = "rancher-desktop"
				}
				phaseGrant = writeProbeJSON(t, stateDir, "phase-grant.json", map[string]any{"directory": stateDir, "plan": plan,
					"proposalDirectory": inbox, "executionEnvironment": phaseEnvironment})
			}
			grant.Builder = &modelProposalBinding{PhaseGrant: phaseGrant, ProjectID: projectID,
				PlanSHA256: planID, IssueSHA256: historyDigest([]byte(issue)),
				ContextSHA256: historyDigest([]byte(details)), Inbox: inbox, WP: wp.ID, Revision: 1, BaseSHA: wp.BaseSHA}
			grant.Builder.WebAssets = webAssets
			if scoped {
				preset := wp.ModelPreset
				grant.Controls.GatewayID, grant.Controls.ModelVersion = preset.Profile.GatewayID, preset.Profile.ModelVersion
				grant.Controls.HarnessVersion, grant.Controls.DataClass = preset.Profile.HarnessVersion, preset.Profile.DataClass
				grant.Controls.ContextTokens = preset.Profile.ContextTokens
				if scenario != "scoped missing reference" {
					grant.Builder.Preset = &admission.VersionRef{ID: preset.ID, Version: preset.Version}
					if scenario == "scoped wrong version" {
						grant.Builder.Preset.Version = "v1"
					}
				}
			}
			if scenario == "wrong project" {
				grant.Builder.ProjectID = "unrelated-project"
			}
			grant.WorkPackage, grant.ContractSHA256 = builderWP, contract
			grant.Executions, grant.MaxCalls, grant.Endpoint = []string{"builder"}, 2, srv.URL+gatewayResponsesPath
			writeHistoryFile(t, dir, "model-builder-builder-issue.json", []byte(issue))
			writeHistoryFile(t, dir, "model-builder-builder-context.txt", []byte(details))
			previous := readHistoryFile(t, dir, "model-preflight-ledger.json")
			previousDigest := historyDigest(previous)
			controls := []byte("approved Builder input, output and retry bounds")
			grant.Controls.EvidenceSHA256 = historyDigest(controls)
			if final {
				installFinalModelTest(t, f, grantFile, &grant, environment, old.Policy, previous, controls)
			} else {
				writeHistoryFile(t, dir, "model-preflight-ledger-"+previousDigest+".json", previous)
				writeHistoryFile(t, dir, "model-preflight-successor-controls.evidence", controls)
				maxReserve := int64(12)
				writeProbeJSON(t, dir, "model-preflight-successor.json", probeSuccession{
					PreviousPolicySHA256: old.Policy, PreviousLedgerSHA256: previousDigest, PreviousExecutionID: "one",
					ApprovalRef: "owner-approved-builder", AuditSHA256: audit, Grant: grant,
					Protocol: "responses", MaxReservationMicros: &maxReserve,
				})
			}
			if scenario == "changed input" {
				writeHistoryFile(t, dir, "model-builder-builder-issue.json", []byte(`{"number":999}`))
			}
			var authorize ModelProposalAuthorizer
			run := func(inspect bool) (PreflightResult, error) {
				return runGateway(context.Background(), dir, "builder", "", f.roots, inspect, true, nil, authorize)
			}
			preview, err := run(true)
			if scenario == "unsettled predecessor" || scenario == "changed input" || scenario == "revoked phase" || scenario == "unstarted phase" ||
				scenario == "wrong project" || scenario == "final wrong phase" || scoped && scenario != "scoped proposal" {
				if err == nil {
					t.Fatal("unsafe approval was ready")
				}
				if _, err := run(false); err == nil || calls.Load() != 1 {
					t.Fatal("unsafe approval sent a request")
				}
				return
			}
			if err != nil || preview.Status != "ready" || calls.Load() != expectedBuilderCalls-1 {
				t.Fatalf("unexpected inspection: %s %v", preview.Status, err)
			}
			if _, err := f.run("builder", ""); err == nil || calls.Load() != expectedBuilderCalls-1 {
				t.Fatal("probe entry point admitted a Builder execution")
			}
			if scoped {
				if _, err := run(false); !errors.Is(err, ErrForbidden) || calls.Load() != 1 {
					t.Fatal("scoped proposal could send without current authority")
				}
				authorize = func(context.Context, *ModelProposalAdmission) error { return ErrForbidden }
				if _, err := run(false); !errors.Is(err, ErrForbidden) || calls.Load() != 1 {
					t.Fatal("a revoked proposal was sent")
				}
				original := readHistoryFile(t, filepath.Dir(phaseGrant), filepath.Base(phaseGrant))
				authorize = func(context.Context, *ModelProposalAdmission) error {
					revoked := plan
					revoked.Revoked = true
					writeProbeJSON(t, stateDir, "phase-grant.json", map[string]any{"directory": stateDir, "plan": revoked,
						"proposalDirectory": inbox, "executionEnvironment": environment})
					return nil
				}
				if _, err := run(false); !errors.Is(err, ErrForbidden) || calls.Load() != 1 {
					t.Fatal("revocation during the current authority check reached the gateway")
				}
				writeHistoryFile(t, filepath.Dir(phaseGrant), filepath.Base(phaseGrant), original)
				if got := readHistoryFile(t, dir, "model-preflight-ledger.json"); !bytes.Equal(got, previous) {
					t.Fatal("a denied proposal reserved budget")
				}
				authorize = func(_ context.Context, req *ModelProposalAdmission) error {
					if req.Scope != *plan.ModelScope || req.PhaseID != projectID || req.PhaseGrant != phaseGrant || !req.Preset.Equal(wp.ModelPreset) {
						t.Fatal("approval check received a different project, plan or preset")
					}
					return nil
				}
			}
			first, err := run(false)
			if err == nil || calls.Load() != expectedBuilderCalls || first.Observation == nil {
				t.Fatalf("expected one model execution retaining its financial reservation: %+v %v", first, err)
			}
			name := wp.ID + "-r1.json"
			destination := filepath.Join(inbox, name)
			if scenario != "valid" && scenario != "web assets" && !final && !scoped {
				if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("ineligible result reached the inbox: %v", err)
				}
				return
			}
			sourceID := first.Observation.ProposalSHA256
			if sourceID == "" || scenario == "valid" && !errors.Is(err, errAwaitingBilling) {
				t.Fatal("missing eligible proposal while independent billing is pending")
			}
			if scenario == "web assets" {
				if !errors.Is(err, ErrProposalPending) || first.Status != "awaiting_web_assets" {
					t.Fatalf("expected a held source proposal: %+v %v", first, err)
				}
				if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("source proposal reached Native without Web assets")
				}
				receipt := map[string]any{"sourceProposalSHA256": strings.Repeat("e", 64), "baseSHA": wp.BaseSHA,
					"edits": []native.Edit{{Path: asset, Content: built}}}
				writeProbeJSON(t, dir, "model-builder-builder-web-assets.json", receipt)
				if _, err := run(false); err == nil || calls.Load() != 2 {
					t.Fatal("mismatched Web build receipt was accepted or resent")
				}
				receipt["sourceProposalSHA256"] = sourceID
				writeProbeJSON(t, dir, "model-builder-builder-web-assets.json", receipt)
				if _, err := run(false); !errors.Is(err, errAwaitingBilling) || calls.Load() != 2 {
					t.Fatalf("could not deliver the completed proposal: %v", err)
				}
			}
			proposal := readHistoryFile(t, inbox, name)
			proposalID := historyDigest(proposal)
			if !bytes.Contains(proposal, []byte("completion-builder")) || scenario == "valid" && proposalID != sourceID {
				t.Fatal("inbox proposal differs from the observed response")
			}
			if scenario == "web assets" {
				var completed Proposal
				if err := decodeProbeJSON(proposal, &completed); err != nil || completed.Model == nil ||
					completed.Model.SourceProposalSHA256 != sourceID || len(completed.Edits) != 2 || completed.Edits[1].Content != built {
					t.Fatal("completed proposal does not bind the source proposal and generated assets")
				}
			}
			if scoped {
				authorize = func(context.Context, *ModelProposalAdmission) error { return ErrForbidden }
			}
			if _, err := run(false); !errors.Is(err, errAwaitingBilling) || calls.Load() != expectedBuilderCalls {
				t.Fatal("retry sent the model request again")
			}
			if webGrant != "" {
				t.Logf("Web fixture proposal %s delivered from the loopback model", first.Observation.ProposalSHA256)
				return
			}
			if repo == "" {
				t.Log("proposal import verified; Native isolation is unavailable on this host")
				return
			}
			checkModelProposalNative(t, controller, independent, proposalID)
		})
	}
}

func installFinalModelTest(t *testing.T, f *liveProbeTest, grantFile string, approved *gatewayGrant, environment, previousPolicy string, previous, controls []byte) {
	t.Helper()
	builder := *approved
	const candidate = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	dir := f.dir
	t.Setenv("ARUN_MODEL_CANDIDATE", candidate)
	t.Setenv("ARUN_MODEL_BUDGET_DIRECTORY", dir)
	t.Setenv("ARUN_MODEL_KEY_FILE", builder.KeyFile)
	t.Setenv(modelEnvironmentSetting, environment)
	builder.Environment = environment
	builder.MaxCalls, builder.MaxTokens, builder.MaxSeconds = 2, 24, 30
	cost := int64(36)
	additional := modelRoundBudget{Calls: 2, Tokens: 24, Seconds: 30, CostMicros: 36}
	if previousPolicy != "" {
		builder.MaxCalls, builder.MaxTokens, builder.MaxSeconds = 3, 40, 40
		cost = 60
	} else if err := os.Remove(grantFile); err != nil {
		t.Fatal(err)
	}
	builder.Pricing.MaxCostMicros = &cost
	probe := builder
	probe.Builder, probe.WorkPackage, probe.Executions = nil, "WP-01", []string{"final-probe"}
	probe.Endpoint = strings.TrimSuffix(builder.Endpoint, gatewayResponsesPath) + "/v1/chat/completions"
	writeHistoryFile(t, dir, finalBaseFile, previous)
	for i := 0; i < 2; i++ {
		writeHistoryFile(t, dir, finalModelSlot(i)+"-controls.evidence", controls)
	}
	writeProbeJSON(t, dir, finalRoundFile, finalModelRound{
		Version: 1, Candidate: candidate, ApprovalRef: "owner-final-trial", PreviousLedger: historyDigest(previous),
		PreviousPolicy: previousPolicy, RetainUnbilled: true, Additional: additional, Grants: []gatewayGrant{probe, builder},
	})
	if _, err := runApprovedGateway(context.Background(), dir, "builder", "", f.roots, true, true); err == nil {
		t.Fatal("Builder was ready before the model preflight")
	}
	t.Setenv(modelEnvironmentSetting, "unrelated")
	if _, err := f.run("final-probe", ""); err == nil || !bytes.Equal(previous, readHistoryFile(t, dir, modelLedgerFile)) {
		t.Fatal("wrong environment admitted a reservation")
	}
	t.Setenv(modelEnvironmentSetting, environment)
	if result, err := f.run("final-probe", ""); !errors.Is(err, errAwaitingBilling) || result.Connectivity != "confirmed" {
		t.Fatalf("approved probe failed: %+v %v", result, err)
	}
}

func modelFixtureBase(t *testing.T, dir string) string {
	t.Helper()
	git := func(args ...string) string {
		t.Helper()
		// #nosec G204 -- fixed commands on a test-owned repository.
		cmd := exec.Command(gittool.Installed(), append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
			"-c", "commit.gpgsign=false", "-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git fixture: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--template=")
	git("commit", "--allow-empty", "-qm", "base")
	return git("rev-parse", "HEAD")
}

func modelProposalVerifier(t *testing.T) *verifylink.Config {
	t.Helper()
	executable, key := os.Getenv("ARUN_PROJECT_VERIFIER_TRANSPORT"), os.Getenv("ARUN_PROJECT_VERIFIER_PUBLIC_KEY")
	if executable == "" && key == "" {
		return nil
	}
	config := &verifylink.Config{Executable: executable, PublicKey: key, TargetOS: "linux"}
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
	return config
}

func modelProposalController(t *testing.T, p *Plan, stateDir, inbox, repo string, verifier *verifylink.Config) (*Controller, *verifylink.Client) {
	t.Helper()
	store := filepath.Join(stateDir, "controller")
	proposals := &ProposalStore{Inbox: inbox, Directory: rdadtest.PrivateTempDir(t)}
	if repo == "" {
		c := fixtureController(t, store, p, fixtureBuild, passVerify)
		c.Proposals = proposals
		return c, nil
	}
	adapter := native.Adapter{SourceRepo: repo, StoreDir: rdadtest.PrivateTempDir(t)}
	if err := adapter.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	evidence := rdadtest.PrivateTempDir(t)
	verifyCandidate := func(ctx context.Context, contract verify.Contract, request verify.Request) (verify.Result, error) {
		return verify.RunWithPolicy(ctx, adapter.GitDir(), evidence, contract, request, "", verify.StoragePolicy{})
	}
	var independent *verifylink.Client
	if verifier != nil {
		independent = &verifylink.Client{Config: *verifier, GitDir: adapter.GitDir(), Store: evidence}
		verifyCandidate = independent.Run
	}
	c, err := Open(store, p, func(ctx context.Context, req native.Request) (string, error) {
		sha, err := adapter.Build(ctx, req)
		if err != nil {
			t.Errorf("Native build: %v", err)
		}
		return sha, err
	}, verifyCandidate)
	if err != nil {
		t.Fatal(err)
	}
	c.Proposals = proposals
	c.Reconcile = func(ctx context.Context, _ string, a Attempt) (WorkerObservation, error) {
		h, err := adapter.ObserveHandle(ctx, a.ID)
		result := WorkerObservation{ExecutionID: a.ID, Generation: a.Generation, Terminal: h.Terminal, CandidateSHA: h.CandidateSHA}
		if h.Terminal && h.KnownUsage {
			result.Units = &h.ChangedFiles
		}
		return result, err
	}
	c.CheckEvidence = func(ctx context.Context, contract verify.Contract, request verify.Request, id string) error {
		return verify.CheckEvidence(ctx, evidence, contract, request, id)
	}
	if independent != nil {
		c.IndependentVerifierKey = independent.Config.PublicKey
		c.IndependentVerifierOS = independent.Config.TargetOS
		c.CheckEvidence = independent.Check
		c.ReadVerification = independent.Read
	}
	return c, independent
}

func checkModelProposalNative(t *testing.T, c *Controller, independent *verifylink.Client, proposalID string) {
	t.Helper()
	state, err := c.Pump(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	work := state.Work["first"]
	if len(work.Attempts) != 1 || work.State != "awaiting_acceptance" {
		t.Fatalf("Native did not produce a verified candidate: %+v", work)
	}
	a := work.Attempts[0]
	if a.ProposalSHA256 != proposalID || a.Verification == nil || a.Verification.Status != verify.Pass ||
		a.Verification.Manifest.Commit != a.CandidateSHA || a.Verification.ManifestSHA256 == "" {
		t.Fatalf("model receipt did not reach the verified Native candidate: %+v", a)
	}
	answer := gateAnswer(state, work.ID, "approve")
	if answer.Target.CandidateSHA != a.CandidateSHA || answer.Target.ManifestSHA256 != a.Verification.ManifestSHA256 {
		t.Fatal("decision request does not bind the model-derived candidate and its verification")
	}
	changed := answer
	changed.Target.ManifestSHA256 = strings.Repeat("f", 64)
	if _, err := c.Decide(context.Background(), c.plan.Owner, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("same candidate with different manifest could be decided: %v", err)
	}
	if independent != nil {
		rejectChangedModelArtifact(t, c, independent, work, &a.Verification.Manifest, &answer)
	}
	for range 2 {
		state, err = c.Decide(context.Background(), c.plan.Owner, answer)
		if err != nil || state.Work[work.ID].State != "accepted" || gateCount(state, "gate_decided") != 1 {
			t.Fatalf("decision or replay failed: %+v %v", state, err)
		}
	}
	if c.IndependentVerifierKey != "" {
		if a.Verification.Manifest.ActualOS != "linux" {
			t.Fatal("independent verification did not run on Linux")
		}
		t.Logf("verified signature for Linux target with key %s (%s/%s)", c.IndependentVerifierKey, a.Verification.Manifest.ActualOS, a.Verification.Manifest.Arch)
	}
	t.Logf("Native candidate %s, proposal %s and verifier manifest %s", a.CandidateSHA, proposalID, a.Verification.ManifestSHA256)
}

func rejectChangedModelArtifact(t *testing.T, c *Controller, independent *verifylink.Client, work *Work, manifest *verify.Manifest, answer *Answer) {
	t.Helper()
	contract := currentContract(c.spec(work.ID), work)
	job, err := verifylink.JobID(&verifylink.Job{Version: verifylink.Version, Contract: contract, Request: manifest.Request})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(independent.Store, independent.Config.PublicKey, job)
	blob := filepath.Join(root, "evidence", "blobs", manifest.Conditions[0].ArtifactSHA256)
	receipt := filepath.Join(root, "receipt.json")
	for _, name := range []string{blob, receipt} {
		original, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		changed := append(append([]byte(nil), original...), '!')
		if name == receipt {
			var envelope verifylink.Envelope
			var payload verifylink.Payload
			if json.Unmarshal(original, &envelope) != nil || json.Unmarshal(envelope.Payload, &payload) != nil {
				t.Fatal("saved verifier receipt is invalid")
			}
			payload.Result.Manifest.ObservedAt = payload.Result.Manifest.ObservedAt.Add(time.Second)
			envelope.Payload, err = json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			changed, err = json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(name, changed, 0o600); err != nil {
			t.Fatal(err)
		}
		evidenceErr := independent.Check(context.Background(), contract, manifest.Request, answer.Target.ManifestSHA256)
		_, decisionErr := c.Decide(context.Background(), c.plan.Owner, *answer)
		if err := os.WriteFile(name, original, 0o600); err != nil {
			t.Fatal(err)
		}
		if evidenceErr == nil || !errors.Is(decisionErr, ErrConflict) {
			t.Fatalf("modified verifier evidence was not refused: verifier=%v decision=%v", evidenceErr, decisionErr)
		}
		kind := "artifact"
		if name == receipt {
			kind = "signed manifest"
		}
		t.Logf("decision refused with same candidate and changed %s", kind)
	}
}
