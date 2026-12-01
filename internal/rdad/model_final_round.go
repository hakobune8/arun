package rdad

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

const (
	maxFinalModelCalls      = 4
	modelLedgerFile         = "model-preflight-ledger.json"
	finalRoundFile          = "model-preflight-final.json"
	finalBaseFile           = "model-preflight-final-ledger.json"
	modelEnvironmentSetting = "ARUN_MODEL_ENVIRONMENT"
)

var modelCandidateSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

type modelRoundBudget struct {
	Calls      int   `json:"calls"`
	Tokens     int   `json:"tokens"`
	Seconds    int   `json:"seconds"`
	CostMicros int64 `json:"costMicros"`
	GPUMillis  int64 `json:"gpuMillis"`
}

func (limit *modelRoundBudget) consume(used modelRoundBudget) bool {
	if used.Calls < 0 || used.Tokens < 0 || used.Seconds < 0 || used.CostMicros < 0 || used.GPUMillis < 0 ||
		used.Calls > limit.Calls || used.Tokens > limit.Tokens || used.Seconds > limit.Seconds ||
		used.CostMicros > limit.CostMicros || used.GPUMillis > limit.GPUMillis {
		return false
	}
	limit.Calls -= used.Calls
	limit.Tokens -= used.Tokens
	limit.Seconds -= used.Seconds
	limit.CostMicros -= used.CostMicros
	limit.GPUMillis -= used.GPUMillis
	return true
}

func modelGrantBudget(g *gatewayGrant) modelRoundBudget {
	return modelRoundBudget{Calls: g.MaxCalls, Tokens: g.MaxTokens, Seconds: g.MaxSeconds,
		CostMicros: *g.Pricing.MaxCostMicros, GPUMillis: modelGPUMillis(g.Pricing.GPUGoalMillisCap)}
}

func modelGPUMillis(limit *int64) int64 {
	if limit == nil {
		return 0
	}
	return *limit
}

// The additional budget bounds all individual reservations in this approval.
// Every execution uses the same cumulative ceiling, including RFC preparation.
type finalModelRound struct {
	Version        int              `json:"version"`
	Candidate      string           `json:"candidate"`
	ApprovalRef    string           `json:"approvalRef"`
	PreviousPolicy string           `json:"previousPolicySHA256,omitempty"`
	PreviousLedger string           `json:"previousLedgerSHA256"`
	RetainUnbilled bool             `json:"retainUnbilled"`
	Additional     modelRoundBudget `json:"additional"`
	Grants         []gatewayGrant   `json:"grants"`

	digest     string
	priorCalls int
	amendment  *finalPlanAmendmentState
}

func modelStateDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func loadLegacyModelHistory(dir, execution string, ledger *probeLedger, rfc bool) (probeHistory, error) {
	var base gatewayGrant
	if err := readPreflight(filepath.Join(dir, "model-preflight-grant.json"), &base); err != nil {
		return nil, err
	}
	if base.Builder != nil || (base.RFC != nil) != rfc || (base.RFC == nil && len(base.Executions) == 0) {
		return nil, ErrInvalid
	}
	baseID := execution
	if base.RFC == nil {
		baseID = base.Executions[0]
	}
	if err := base.validate(dir, baseID, modelGateway{Provider: base.Provider, Endpoint: base.Endpoint, KeyFile: base.KeyFile}); err != nil {
		return nil, err
	}
	digest, err := fingerprint(&base)
	if err != nil {
		return nil, err
	}
	if ledger.Policy == "" && len(ledger.Calls) == 0 {
		ledger.Policy = digest
	}
	if ledger.Policy != digest {
		return nil, errors.New("goal ledger does not match the approved grant")
	}
	return loadProbeHistory(dir, &base, ledger)
}

// Legacy history remains byte-compatible. Only the prefix of the existing ledger
// belongs to it when an additional approval has been installed.
func loadModelGatewayHistory(dir, execution string, ledger *probeLedger, rfc bool, rawLedger []byte, activating bool) (probeHistory, *finalModelRound, error) {
	raw, err := privateProbeBytes(filepath.Join(dir, finalRoundFile), maxProbeFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		if ledger.FinalRoundSHA256 != "" || ledger.FinalPlanSHA256 != "" {
			return nil, nil, errors.New("protected Final model approval is missing")
		}
		if err := checkFinalModelClaims(dir, nil, 0, -1); err != nil {
			return nil, nil, err
		}
		history, err := loadLegacyModelHistory(dir, execution, ledger, rfc)
		return history, nil, err
	}
	if err != nil {
		return nil, nil, err
	}
	var round finalModelRound
	if err := decodeProbeJSON(raw, &round); err != nil {
		return nil, nil, errors.New("invalid protected Final model approval")
	}
	round.digest = modelStateDigest(raw)
	if ledger.FinalRoundSHA256 != "" && ledger.FinalRoundSHA256 != round.digest {
		return nil, nil, errors.New("protected Final model approval changed after reservation")
	}
	archive, err := probeEvidenceLimited(dir, finalBaseFile, round.PreviousLedger, maxProbeLedgerBytes)
	if err != nil {
		return nil, nil, err
	}
	var before probeLedger
	if err := decodeProbeJSON(archive, &before); err != nil || before.Calls == nil || before.FinalRoundSHA256 != "" || before.FinalPlanSHA256 != "" ||
		before.Policy != ledger.Policy || before.SuccessorSHA256 != ledger.SuccessorSHA256 ||
		!slices.Equal(before.RevisionSHA256s, ledger.RevisionSHA256s) || len(before.Calls) > len(ledger.Calls) ||
		len(ledger.Calls)-len(before.Calls) > len(round.Grants) {
		return nil, nil, errors.New("Final model approval does not match the prior ledger")
	}
	if ledger.FinalRoundSHA256 == "" && modelStateDigest(rawLedger) != round.PreviousLedger {
		return nil, nil, errors.New("current ledger differs from the approved Final model baseline")
	}
	for i := range before.Calls {
		if !preservesCall(&ledger.Calls[i], &before.Calls[i]) {
			return nil, nil, errors.New("Final model approval cannot replace prior reservations or billing")
		}
	}
	round.priorCalls = len(before.Calls)
	legacy := *ledger
	legacy.Calls = ledger.Calls[:round.priorCalls]
	var history probeHistory
	if before.Policy != "" {
		history, err = loadLegacyModelHistory(dir, execution, &legacy, false)
		if err != nil {
			return nil, nil, err
		}
		left, err := before.gatewayBalance(history)
		if err != nil || left.overrunExecution != "" || left.routeViolation != "" ||
			(len(history) > 1 && before.approvalDigest(len(history)) == "") {
			return nil, nil, errors.New("prior model ledger has unresolved authorization, overrun or route mismatch")
		}
	} else if round.priorCalls != 0 || before.SuccessorSHA256 != "" || len(before.RevisionSHA256s) != 0 {
		return nil, nil, ErrInvalid
	}
	history, err = round.addApprovals(dir, history)
	if err != nil {
		return nil, nil, err
	}
	active := ledger.Calls[round.priorCalls:]
	for i := range active {
		if active[i].Execution != round.Grants[i].Executions[0] || ledger.FinalRoundSHA256 == "" {
			return nil, nil, errors.New("saved Final model call does not match its approval")
		}
	}
	fenceSlot, err := round.resolvePlanAmendment(dir, ledger, active, history, activating)
	if err != nil {
		return nil, nil, err
	}
	if err := checkFinalModelClaims(dir, active, len(round.Grants), fenceSlot); err != nil {
		return nil, nil, err
	}
	return history, &round, nil
}

func (r *finalModelRound) addApprovals(dir string, history probeHistory) (probeHistory, error) {
	limit := r.Additional
	if r.Version != 1 || !modelCandidateSHA.MatchString(r.Candidate) || strings.TrimSpace(r.ApprovalRef) == "" ||
		len(r.Grants) < 2 || len(r.Grants) > maxFinalModelCalls || len(r.Grants) > limit.Calls ||
		limit.Calls > maxFinalModelCalls || limit.Tokens < 1 || limit.Tokens > 64000 || limit.Seconds < 1 ||
		limit.Seconds > 3600 || limit.CostMicros < 0 || limit.GPUMillis < 0 ||
		r.Grants[0].WorkPackage != "WP-01" {
		return nil, errors.New("invalid Final model approval or additional budget")
	}
	authority := &r.Grants[0]
	var prior modelRoundBudget
	if len(history) > 0 {
		last := history.latest()
		if last.digest != r.PreviousPolicy || !sameModelRoundAuthority(last.grant, authority) {
			return nil, errors.New("Final model approval does not match the previous authority")
		}
		prior = modelGrantBudget(last.grant)
	} else if r.PreviousPolicy != "" {
		return nil, ErrInvalid
	}
	var cumulative modelRoundBudget
	builderApproved, rfcApproved := false, false
	for i := range r.Grants {
		g := &r.Grants[i]
		if len(g.Executions) != 1 || !sameModelRoundAuthority(authority, g) || g.KeyFile != authority.KeyFile {
			return nil, errors.New("each Final model execution needs one identity in the same environment and goal")
		}
		id := g.Executions[0]
		if history.forExecution(id) != nil {
			return nil, errors.New("Final model approval reused an execution ID")
		}
		gateway := modelGateway{Provider: g.Provider, Endpoint: g.Endpoint, KeyFile: g.KeyFile}
		if err := g.validateForRound(dir, id, gateway, true); err != nil {
			return nil, err
		}
		total := modelGrantBudget(g)
		if i == 0 {
			cumulative = total
			increase := modelRoundBudget{Calls: total.Calls - prior.Calls, Tokens: total.Tokens - prior.Tokens,
				Seconds: total.Seconds - prior.Seconds, CostMicros: total.CostMicros - prior.CostMicros, GPUMillis: total.GPUMillis - prior.GPUMillis}
			headroom := limit
			if total.Calls < r.priorCalls+len(r.Grants) || !headroom.consume(increase) {
				return nil, errors.New("Final model cumulative ceiling exceeds the approved increase or lacks call slots")
			}
		} else if total != cumulative {
			return nil, errors.New("Final model executions disagree on the cumulative ceiling")
		}
		reserve, err := g.Pricing.reservation(g.InputTokenCap, g.OutputTokenCap)
		if err != nil || !limit.consume(modelRoundBudget{Calls: 1, Tokens: g.InputTokenCap + g.OutputTokenCap,
			Seconds: g.TimeoutSeconds, CostMicros: reserve, GPUMillis: modelGPUMillis(g.Pricing.GPUCallMillisCap)}) {
			return nil, errors.New("Final model execution reservations exceed the additional ceiling")
		}
		builderApproved = builderApproved || g.Builder != nil
		if g.RFC != nil {
			if rfcApproved {
				return nil, errors.New("Final model approval already has an RFC allocation")
			}
			rfcApproved = true
		}
		stem := finalModelSlot(i)
		digest := modelStateDigest([]byte(r.digest + ":" + id))
		history = append(history, probeApproval{grant: g, digest: digest, reserve: reserve,
			controlsFile: stem + "-controls.evidence", claim: stem + ".claim", final: true})
	}
	if !builderApproved {
		return nil, errors.New("Final model approval must include a representative work package")
	}
	return history, nil
}

func sameModelRoundAuthority(a, b *gatewayGrant) bool {
	return a.Environment == b.Environment && a.Goal == b.Goal && a.Provider == b.Provider &&
		a.Owner == b.Owner && a.Operator == b.Operator && a.Pricing.Currency == b.Pricing.Currency &&
		a.Pricing.GPUMode == b.Pricing.GPUMode
}

func finalModelSlot(i int) string { return fmt.Sprintf("model-preflight-final-%d", i+1) }

func checkFinalModelClaims(dir string, calls []probeCall, slots, fenceSlot int) error {
	for i := 0; i < maxFinalModelCalls; i++ {
		path := filepath.Join(dir, finalModelSlot(i)+".claim")
		amended := filepath.Join(dir, finalAmendedClaim(i))
		if i == fenceSlot {
			path = amended
		} else if _, err := os.Lstat(amended); !errors.Is(err, os.ErrNotExist) {
			return errors.New("amended Final dispatch claim lacks its activation fence")
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			if i < len(calls) && calls[i].Observation != nil {
				return errors.New("Final model observation is missing its dispatch claim")
			}
			continue
		}
		if err != nil || i >= slots || i >= len(calls) || !info.IsDir() || !protectedfs.Private(path, info) {
			return errors.New("Final model dispatch claim disagrees with the ledger")
		}
	}
	return nil
}

func (r *finalModelRound) verifyTarget(g *gatewayGrant, candidate string) error {
	if cmp.Or(candidate, r.Candidate) != os.Getenv("ARUN_MODEL_CANDIDATE") || g.Environment != os.Getenv(modelEnvironmentSetting) ||
		g.KeyFile != os.Getenv("ARUN_MODEL_KEY_FILE") || g.Directory != os.Getenv("ARUN_MODEL_BUDGET_DIRECTORY") {
		return errors.New("Final model approval does not match the installed environment, candidate, ledger or credential")
	}
	return nil
}

func (r *finalModelRound) checkNext(ledger *probeLedger, history probeHistory, approval *probeApproval) error {
	slot := len(ledger.Calls) - r.priorCalls
	if !approval.final || slot < 0 || slot >= len(r.Grants) || approval.grant.Executions[0] != r.Grants[slot].Executions[0] {
		return errors.New("Final model execution is not the next approved operation")
	}
	if r.amendment != nil && r.amendment.slot == slot && ledger.FinalPlanSHA256 == "" {
		return errors.New("Final model plan amendment needs activation before dispatch")
	}
	if err := r.checkPredecessors(ledger, history); err != nil {
		return err
	}
	return r.verifyTarget(approval.grant, approval.candidate)
}

func (r *finalModelRound) checkPredecessors(ledger *probeLedger, history probeHistory) error {
	for i := range ledger.Calls {
		call := &ledger.Calls[i]
		old := history.forExecution(call.Execution)
		observed := call.Observation
		// Legacy successions independently establish terminal gateway rejections.
		rejected := i+1 < r.priorCalls && len(history) > i+1 && !history[i+1].final &&
			observed != nil && (observed.HTTPStatus == http.StatusUnauthorized || observed.HTTPStatus == http.StatusForbidden)
		usage := old.grant.usage(call)
		reconciled := call.Billing != nil && usage.tariff != nil && usage.millis != nil
		if !reconciled && (!r.RetainUnbilled || (!rejected && (observed == nil || !observed.Determinate))) {
			return errors.New("preceding model execution has unconfirmed termination or billing")
		}
	}
	return nil
}
