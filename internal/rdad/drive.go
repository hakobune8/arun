package rdad

import (
	"context"
	"errors"
	"os"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

type evidenceWake struct {
	ExecutionID string
	Candidate   string
	ContractSHA string
	ReceiptSHA  string
}

func awaitingReceipt(result *verify.Result) bool {
	if result == nil || result.Status != verify.Blocked {
		return false
	}
	switch result.Reason {
	case "independent build receipt unavailable", "independent test report unavailable",
		"independent test report is incomplete or bound to a different subject",
		"build receipt does not bind the candidate and contract", "independent build output unavailable or corrupt":
		return true
	default:
		return false
	}
}

func (c *Controller) evidenceReady(st *State, wpID string) (*evidenceWake, error) {
	w := st.Work[wpID]
	wp := c.spec(wpID)
	if w == nil || wp == nil || w.State != "blocked" || c.WakeEvidence == nil || c.authority("reverify", "verify") != "" {
		return nil, nil
	}
	a := latest(w)
	if a == nil || !gitSHA.MatchString(a.CandidateSHA) || !a.Terminated {
		return nil, nil
	}
	result, req := currentObservation(a)
	if !awaitingReceipt(result) || req.ExecutionID != a.ID || req.Commit != a.CandidateSHA {
		return nil, nil
	}
	contract := currentContract(wp, w)
	binding, err := verify.ContractDigest(contract)
	if err != nil {
		return nil, err
	}
	digest, err := c.WakeEvidence(contract, req)
	if errors.Is(err, os.ErrNotExist) || err == nil && digest == "" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !sha256Text.MatchString(digest) {
		return nil, ErrInvalid
	}
	return &evidenceWake{a.ID, a.CandidateSHA, binding, digest}, nil
}

// DriveGranted is the opt-in backend tick. It never creates a phase or a
// human decision. Ordinary pending approvals do no work and emit no events.
func (c *Controller) DriveGranted(ctx context.Context) error {
	st, err := c.snapshot()
	if errors.Is(err, ErrNotStarted) {
		return nil
	}
	if err != nil {
		return err
	}
	needsPump := c.pendingObservations(st)
	if c.authority() != "" {
		if !needsPump {
			return nil
		}
		_, err = c.Pump(ctx)
		if errors.Is(err, ErrBusy) {
			return nil
		}
		return err
	}
	for i := range c.plan.Packages {
		spec := &c.plan.Packages[i]
		w := st.Work[spec.ID]
		switch w.State {
		case "pending", "awaiting_proposal", "building", "verifying", "reconciling", "cancel_requested":
			if c.authority("build", "verify") == "" && c.dependenciesPassed(spec, st) {
				needsPump = true
			}
		case "blocked":
			nativeReady := w.BlockedKind == "native_capacity" && !c.nativeBusy(st, w)
			seatFree := w.BlockedKind == "browser_seat" && c.browserConflict(st, spec, nil, "", "") == ""
			canWakeBudget := w.BlockedKind == "budget" && nextRevision(w) < len(spec.Attempts) && spec.Attempts[nextRevision(w)].Units <= c.available(st)
			waitResolved := w.BlockedKind == "unresolved_worker" && !unresolvedOtherWorker(st, w.ID)
			pubReady := (w.BlockedKind == "publication" || w.BlockedKind == "publication_intent") && c.publicationHold(st, w.ID) != w.Reason
			revisionReady := w.PlanRevision != nil && (w.BlockedKind == "revision_intent" && c.revisionIntentReady(spec, w) || w.BlockedKind == "preflight" && len(w.Attempts) == 0 && c.preflight(spec, w, 0, "") == "")
			if ((w.BlockedKind == "unknown" && c.Reconcile != nil) || revisionReady || nativeReady || seatFree || canWakeBudget || waitResolved || pubReady) && c.authority("build", "verify") == "" {
				needsPump = true
			}
		}
		for _, p := range w.Publications {
			if (p.Status == "prepared" || p.Status == "dispatching") && c.authority("publish") == "" {
				needsPump = true
			}
		}
	}
	if needsPump {
		st, err = c.Pump(ctx)
		if errors.Is(err, ErrBusy) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	for i := range c.plan.Packages {
		spec := &c.plan.Packages[i]
		// A pre-authorized proposal revision may wait in the inbox while the
		// independent verifier runs. Open its slot only after an actual failure
		// or a human return. A bounded-iteration hold is never eligible here.
		w := st.Work[spec.ID]
		n := nextRevision(w)
		// Recovery can defer another build. Independent evidence for the
		// existing candidate must still wake its originally authorized check.
		if !c.waitingForRecovery(st, spec, w) && c.Proposals != nil && n < len(spec.Attempts) && len(spec.Attempts[n].ProposalPaths) != 0 {
			op := ""
			switch w.State {
			case "failed":
				op = "retry"
			case "changes_requested":
				op = "revise"
			}
			if op != "" && c.authority(op, "build", "verify") == "" {
				id, _ := fingerprint([]any{c.planSHA, spec.ID, op, n})
				_, err := c.operate(ctx, op, "auto-proposal-"+id, spec.ID)
				if errors.Is(err, ErrBusy) || errors.Is(err, ErrConflict) {
					return nil
				}
				return err
			}
		}
		wake, e := c.evidenceReady(st, spec.ID)
		if e != nil {
			return e
		}
		if wake == nil {
			continue
		}
		id, _ := fingerprint([]any{c.planSHA, spec.ID, *wake})
		key := "auto-check-" + id
		if _, seen := st.Operations[key]; seen {
			continue
		}
		_, e = c.reverify(ctx, key, spec.ID, wake)
		if errors.Is(e, ErrBusy) {
			return nil
		}
		if e != nil {
			return e
		}
	}
	return nil
}
