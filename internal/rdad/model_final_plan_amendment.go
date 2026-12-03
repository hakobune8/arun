package rdad

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

const (
	finalPlanAmendmentFile = "model-preflight-final-plan-amendment.json"
	finalPlanBeforeFile    = "model-preflight-final-plan-before.json"
	fenceAmendmentFile     = "amendment.json"
	fenceLedgerFile        = "ledger.json"
)

type finalPlanAmendment struct {
	Version            int    `json:"version"`
	RoundSHA256        string `json:"roundSHA256"`
	LedgerSHA256       string `json:"ledgerSHA256"`
	Execution          string `json:"executionId"`
	PreviousPlanSHA256 string `json:"previousPlanSHA256"`
	PlanSHA256         string `json:"planSHA256"`
	PhaseGrantSHA256   string `json:"phaseGrantSHA256"`
	Candidate          string `json:"candidate"`
	OwnerApproval      string `json:"ownerApprovalRef"`
	OperatorApproval   string `json:"operatorApprovalRef"`
}

type finalPlanAmendmentState struct {
	finalPlanAmendment
	slot   int
	raw    []byte
	digest string
	fenced bool
}

func finalAmendedClaim(slot int) string { return finalModelSlot(slot) + "-amended.claim" }

func (a *finalPlanAmendmentState) fencePath(dir string) string {
	// Use the original slot's claim directory as a fence. Older binaries
	// refuse an original claim without a reservation, even after ledger rollback.
	return filepath.Join(dir, finalModelSlot(a.slot)+".claim")
}

func (r *finalModelRound) resolvePlanAmendment(dir string, ledger *probeLedger, active []probeCall, history probeHistory, activating bool) (int, error) {
	raw, err := privateProbeBytes(filepath.Join(dir, finalPlanAmendmentFile), maxProbeFileBytes)
	if errors.Is(err, os.ErrNotExist) && ledger.FinalPlanSHA256 == "" {
		return -1, nil
	}
	if err != nil {
		return -1, errors.New("protected Final model plan amendment is unavailable")
	}
	a := &finalPlanAmendmentState{raw: raw, digest: modelStateDigest(raw)}
	if decodeProbeJSON(raw, &a.finalPlanAmendment) != nil || a.Version != 1 || a.RoundSHA256 != r.digest ||
		!sha256Text.MatchString(a.LedgerSHA256) || !sha256Text.MatchString(a.PlanSHA256) ||
		!sha256Text.MatchString(a.PhaseGrantSHA256) || !modelCandidateSHA.MatchString(a.Candidate) || a.Candidate == r.Candidate ||
		strings.TrimSpace(a.OwnerApproval) == "" || strings.TrimSpace(a.OperatorApproval) == "" {
		return -1, errors.New("invalid protected Final model plan amendment")
	}
	a.slot = slices.IndexFunc(r.Grants, func(g gatewayGrant) bool {
		return g.Executions[0] == a.Execution && g.Builder != nil
	})
	if a.slot < 1 || a.PreviousPlanSHA256 != r.Grants[a.slot].Builder.PlanSHA256 || a.PlanSHA256 == a.PreviousPlanSHA256 {
		return -1, errors.New("final model plan amendment does not match an original Builder slot")
	}
	r.amendment = a
	fence := a.fencePath(dir)
	info, err := os.Lstat(fence)
	if err == nil && (!info.IsDir() || !protectedfs.Private(fence, info)) {
		return -1, errors.New("final model plan amendment fence is not private")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return -1, err
	}
	fenced, err := privateProbeBytes(filepath.Join(fence, fenceAmendmentFile), maxProbeFileBytes)
	if errors.Is(err, os.ErrNotExist) && ledger.FinalPlanSHA256 == "" {
		return -1, nil
	}
	if err != nil || !bytes.Equal(fenced, raw) {
		return -1, errors.New("final model plan amendment does not match its durable fence")
	}
	a.fenced = true
	before, err := probeEvidenceLimited(fence, fenceLedgerFile, a.LedgerSHA256, maxProbeLedgerBytes)
	if err != nil || !a.preservesLedger(before, ledger, r) || len(active) < a.slot {
		return -1, errors.New("final model plan amendment does not preserve the prior reservations and billing")
	}
	if ledger.FinalPlanSHA256 == "" {
		if !activating || len(active) != a.slot {
			return -1, errors.New("final model plan amendment activation must be recovered before dispatch")
		}
		return a.slot, nil
	}
	if ledger.FinalPlanSHA256 != a.digest {
		return -1, errors.New("final model plan amendment changed after activation")
	}
	approval := history.forExecution(a.Execution)
	revised := a.revisedGrant(approval.grant)
	approval.grant = &revised
	approval.digest = modelStateDigest([]byte(approval.digest + ":" + a.digest))
	approval.claim, approval.candidate = finalAmendedClaim(a.slot), a.Candidate
	return a.slot, nil
}

func (a *finalPlanAmendmentState) preservesLedger(raw []byte, ledger *probeLedger, round *finalModelRound) bool {
	var before probeLedger
	if decodeProbeJSON(raw, &before) != nil || before.FinalPlanSHA256 != "" || before.FinalRoundSHA256 != round.digest ||
		before.Policy != ledger.Policy || before.SuccessorSHA256 != ledger.SuccessorSHA256 ||
		!slices.Equal(before.RevisionSHA256s, ledger.RevisionSHA256s) ||
		len(before.Calls) != round.priorCalls+a.slot || len(before.Calls) > len(ledger.Calls) {
		return false
	}
	for i := range before.Calls {
		if !preservesCall(&ledger.Calls[i], &before.Calls[i]) {
			return false
		}
	}
	return true
}

func (a *finalPlanAmendmentState) revisedGrant(grant *gatewayGrant) gatewayGrant {
	revised, binding := *grant, *grant.Builder
	binding.PlanSHA256, binding.phaseDigest = a.PlanSHA256, a.PhaseGrantSHA256
	revised.Builder = &binding
	return revised
}

// A plan amendment may only change the plan version and the worker selection
// for this WP. In particular, the original grant's plan digest attests the
// original editable paths, attempts, dependencies, and allowed operations.
func (a *finalPlanAmendmentState) validatePlan(dir, wpID string, current *Plan) error {
	var previous Plan
	if err := readProbeFile(filepath.Join(dir, finalPlanBeforeFile), 8<<20, &previous); err != nil {
		return err
	}
	if previous.Validate() != nil || !previous.MatchesDigest(a.PreviousPlanSHA256) {
		return errors.New("original Builder plan does not match its protected digest")
	}
	slot := slices.IndexFunc(previous.Packages, func(wp Package) bool { return wp.ID == wpID })
	if current.Version == previous.Version || slot < 0 || slot >= len(current.Packages) ||
		current.Packages[slot].ID != wpID || !registeredLinuxPlan(&previous.Packages[slot], &current.Packages[slot]) {
		return errors.New("amended Builder plan must use its approved registered Linux worker and independent verifier")
	}
	previous.Version = current.Version
	previous.Packages[slot].Capabilities = current.Packages[slot].Capabilities
	if !reflect.DeepEqual(&previous, current) {
		return errors.New("amended Builder plan changed inputs or authority beyond worker selection")
	}
	return nil
}

func registeredLinuxPlan(previous, current *Package) bool {
	if len(previous.Capabilities) != 3 || !slices.Contains(previous.Capabilities, "isolated") || !slices.Contains(previous.Capabilities, "build-os:darwin") {
		return false
	}
	var verifier string
	for _, capability := range previous.Capabilities {
		if id, ok := strings.CutPrefix(capability, "verifier:"); ok {
			if verifier != "" || !sha256Text.MatchString(id) {
				return false
			}
			verifier = capability
		}
	}
	required := map[string]bool{"engine:native": true, "os:linux": true, "build-os:linux": true, "isolated": true, "worker": true, "binary": true}
	if verifier == "" || current.Contract.TargetOS != "linux" {
		return false
	}
	required[verifier] = true
	for _, capability := range current.Capabilities {
		key := capability
		if id, ok := strings.CutPrefix(capability, "worker:"); ok && identifier.MatchString(id) {
			key = "worker"
		}
		if digest, ok := strings.CutPrefix(capability, "binary:"); ok && sha256Text.MatchString(digest) {
			key = "binary"
		}
		if !required[key] || capability == "worker" || capability == "binary" {
			return false
		}
		delete(required, key)
	}
	return len(required) == 0
}

// ActivateFinalModelPlanAmendment records operator authorization for an unused
// Builder slot without opening credentials or a model transport.
func ActivateFinalModelPlanAmendment(ctx context.Context, dir, execution string) error {
	lock, err := lockProbeState(dir, execution)
	if err != nil {
		return err
	}
	defer lock.Close()
	path := filepath.Join(dir, modelLedgerFile)
	raw, err := privateProbeBytes(path, maxProbeLedgerBytes)
	var ledger probeLedger
	if err != nil || decodeProbeJSON(raw, &ledger) != nil || ledger.Calls == nil {
		return errors.New("existing private goal ledger required")
	}
	history, round, err := loadModelGatewayHistory(dir, execution, &ledger, false, raw, true)
	if err != nil {
		return err
	}
	if round == nil || round.amendment == nil || round.amendment.Execution != execution {
		return errors.New("expected a protected Final model plan amendment for this execution")
	}
	a := round.amendment
	approval := history.forExecution(execution)
	if err := round.verifyTarget(approval.grant, a.Candidate); err != nil {
		return err
	}
	if ledger.FinalPlanSHA256 == a.digest {
		return nil
	}
	if ledger.FinalRoundSHA256 != round.digest || len(ledger.Calls) != round.priorCalls+a.slot || modelStateDigest(raw) != a.LedgerSHA256 {
		return errors.New("final model plan amendment requires the approved ledger and next unused Builder slot")
	}
	if err := round.checkPredecessors(&ledger, history); err != nil {
		return err
	}
	left, err := ledger.gatewayBalance(history)
	if err != nil || left.overrunExecution != "" || left.routeViolation != "" {
		return errors.New("final model plan amendment requires reconciled execution and route history")
	}
	grant := a.revisedGrant(approval.grant)
	deadline := time.Now().Add(time.Duration(grant.TimeoutSeconds) * time.Second)
	if !gatewayExecutionFits(&grant, history.latest().grant, left, len(ledger.Calls), approval.reserve, deadline) {
		return errors.New("final model plan amendment lacks remaining goal budget or an active model window")
	}
	if err := verifyProbeEvidence(dir, approval.controlsFile, grant.Controls.EvidenceSHA256); err != nil {
		return err
	}
	job, err := loadModelProposal(&grant, execution, approval.digest)
	if err != nil {
		return err
	}
	if err := a.validatePlan(dir, grant.Builder.WP, &job.phase.plan); err != nil {
		return err
	}
	if !deadline.Before(job.phase.plan.Expires) {
		return errors.New("amended model proposal plan cannot cover the model deadline")
	}
	if err := job.awaiting(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !a.fenced {
		if err := a.publishFence(dir, raw); err != nil {
			return err
		}
	} else if err := protectedfs.SyncParent(a.fencePath(dir)); err != nil {
		return err
	}
	ledger.FinalPlanSHA256 = a.digest
	return ledger.save(path)
}

// The caller holds the shared ledger lock. Publish a complete directory as the
// original slot's claim so a crash exposes either no fence or both sealed files.
func (a *finalPlanAmendmentState) publishFence(dir string, ledger []byte) error {
	fence := a.fencePath(dir)
	if _, err := os.Lstat(fence); !errors.Is(err, os.ErrNotExist) {
		return errors.New("original Final Builder slot already has a dispatch claim")
	}
	temp, err := os.MkdirTemp(dir, ".final-plan-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	if err := publishProposal(filepath.Join(temp, fenceAmendmentFile), a.raw); err != nil {
		return err
	}
	if err := publishFinalLedgerSnapshot(filepath.Join(temp, fenceLedgerFile), ledger); err != nil {
		return err
	}
	if err := os.Rename(temp, fence); err != nil {
		return err
	}
	return protectedfs.SyncParent(fence)
}

func publishFinalLedgerSnapshot(path string, ledger []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(ledger); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return protectedfs.SyncParent(path)
}
