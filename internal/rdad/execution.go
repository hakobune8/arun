package rdad

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// TryWorkerDelivery acquires the original transport's process-scoped lock.
// While its response is being drained, ordinary process exit can precede
// delivery of the validated stdout to the broker. A receiver crash releases it.
func TryWorkerDelivery(brokerDir string) (*os.File, error) {
	return lockWriter(filepath.Join(brokerDir, "delivery.lock"))
}

type WorkerObservation struct {
	WorkerEnd    string `json:"workerEnd,omitempty"`
	ExecutionID  string `json:"executionId"`
	Generation   int    `json:"generation"`
	Terminal     bool   `json:"terminal"`
	CandidateSHA string `json:"candidateSHA,omitempty"`
	Units        *int64 `json:"units,omitempty"`
}
type BudgetLedger struct {
	Limit     int64 `json:"limit"`
	Reserved  int64 `json:"reserved"`
	Spent     int64 `json:"spent"`
	Remaining int64 `json:"remaining"`
}

var ErrWorkerAbsent = errors.New("adapter confirmed that the execution did not start")

func (a *Attempt) revisionIndex() int {
	if a.Revision == 0 {
		return a.Number - 1
	}
	return a.Revision - 1
}
func nextRevision(w *Work) int {
	if len(w.Attempts) == 0 {
		return 0
	}
	return w.Attempts[len(w.Attempts)-1].revisionIndex() + 1
}
func (c *Controller) ledger(st *State) BudgetLedger {
	val := BudgetLedger{Limit: c.plan.Budget}
	for _, w := range st.Work {
		for i := range w.Attempts {
			a := &w.Attempts[i]
			if a.Spent == nil {
				val.Reserved += a.Reserved
			} else {
				val.Spent += *a.Spent
			}
		}
	}
	val.Remaining = val.Limit - val.Reserved - val.Spent
	return val
}
func unresolvedOtherWorker(st *State, wp string) bool {
	for id, work := range st.Work {
		if id == wp {
			continue
		}
		for i := range work.Attempts {
			a := &work.Attempts[i]
			if a.WorkerEnd != "" && a.Spent == nil || !a.Terminated && (a.State == "indeterminate" || a.State == "superseded" || a.State == "cancel_requested") {
				return true
			}
		}
	}
	return false
}
func latest(w *Work) *Attempt {
	if len(w.Attempts) == 0 {
		return nil
	}
	return &w.Attempts[len(w.Attempts)-1]
}
func (c *Controller) validateLease(st *State, wpID, exec string, generation int) (*Work, *Attempt, error) {
	w := st.Work[wpID]
	if w == nil || generation <= 0 || generation > len(w.Attempts) {
		return nil, nil, ErrConflict
	}
	a := &w.Attempts[generation-1]
	if a.ID != exec || a.Generation != generation {
		return nil, nil, ErrConflict
	}
	return w, a, nil
}

type writerTxn struct {
	c *Controller
	f *os.File
}

func (t *writerTxn) release() {
	if t.f != nil {
		t.f.Close()
		t.f = nil
	}
}
func (t *writerTxn) relock() error {
	f, err := t.c.gateWriter(context.Background())
	if err == nil {
		t.f = f
	}
	return err
}

// The driver lock stays held across a worker call, but the state writer does
// not. Cancellation, reassignment and accounting can therefore commit while
// the worker runs. Always reload the newest state before applying its response.
func (c *Controller) external(ctx context.Context, tx *writerTxn, st *State, wp, id string, gen int, invoke func(context.Context)) (*Work, *Attempt, error) {
	tx.release()
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	defer func() { cancel(); <-done }()
	go func() {
		defer close(done)
		tick := time.NewTicker(40 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-workerCtx.Done():
				return
			case <-tick.C:
				fresh, err := c.snapshot()
				if err != nil {
					cancel()
					return
				}
				w, a, err := c.validateLease(fresh, wp, id, gen)
				if err != nil || latest(w) != a || w.State == "cancel_requested" || w.State == "canceled" {
					cancel()
					return
				}
			}
		}
	}()
	invoke(workerCtx)
	cancel()
	if err := tx.relock(); err != nil {
		return nil, nil, err
	}
	newest, err := c.snapshot()
	if err != nil {
		return nil, nil, err
	}
	*st = *newest
	return c.validateLease(st, wp, id, gen)
}

func (c *Controller) requiresWorkerEnd(w *Work) bool {
	p := w.PlanRevision.packageSpec(c.spec(w.ID))
	if p == nil {
		return false
	}
	engine, _ := packageEngine(p)
	adapter, ok := c.Adapters[engine].(interface{ RequiresTerminalBeforeReassign() bool })
	return ok && adapter.RequiresTerminalBeforeReassign()
}

func (c *Controller) recordObservation(st *State, wp string, obs WorkerObservation) error {
	w, a, err := c.validateLease(st, wp, obs.ExecutionID, obs.Generation)
	if err != nil {
		return err
	}
	if obs.CandidateSHA != "" && a.CandidateSHA == "" && c.requiresWorkerEnd(w) &&
		(a != latest(w) || w.State == "cancel_requested" || w.State == "canceled" || a.WorkerEnd != "") {
		return fmt.Errorf("%w: success for a fenced worker", ErrConflict)
	}
	if obs.WorkerEnd != "" && (obs.WorkerEnd != "terminated" && obs.WorkerEnd != "lost" || !obs.Terminal || obs.CandidateSHA != "" || a.CandidateSHA != "" || a.ReportedSHA != "") {
		return ErrInvalid
	}
	if a.WorkerEnd != "" && (obs.CandidateSHA != "" || obs.WorkerEnd != "" && obs.WorkerEnd != a.WorkerEnd) {
		return ErrConflict
	}
	if obs.CandidateSHA != "" && (!obs.Terminal || !gitSHA.MatchString(obs.CandidateSHA)) ||
		obs.Units != nil && (!obs.Terminal || *obs.Units < 0 || *obs.Units > a.Reserved) {
		return fmt.Errorf("%w: invalid worker observation", ErrInvalid)
	}
	if a.ReportedSHA != "" && obs.CandidateSHA != "" && obs.CandidateSHA != a.ReportedSHA {
		return fmt.Errorf("%w: handle differs from build result", ErrConflict)
	}
	if obs.Units != nil && a.Spent != nil && *obs.Units != *a.Spent || obs.CandidateSHA != "" && a.CandidateSHA != "" && obs.CandidateSHA != a.CandidateSHA {
		return fmt.Errorf("%w: contradictory worker result", ErrConflict)
	}
	if !obs.Terminal {
		return nil
	}
	if obs.WorkerEnd != "" {
		a.WorkerEnd = obs.WorkerEnd
	}
	releaseBrowser(st, wp, a, "builder", a.ID)
	newTerminal := !a.Terminated
	a.Terminated = true
	if obs.Units != nil && a.Spent == nil {
		value := *obs.Units
		a.Spent = &value
		st.event("broker", wp, "settled", a.ID)
	}
	newCandidate := obs.CandidateSHA != "" && a.CandidateSHA == ""
	if newCandidate {
		a.CandidateSHA = obs.CandidateSHA
	}
	if newTerminal || newCandidate {
		st.event("broker", wp, "worker_terminal", a.ID)
	}
	if latest(w) != a {
		return nil
	} // stale evidence belongs only to its prior attempt
	if w.State == "building" || w.State == "reconciling" || w.BlockedKind == "unknown" {
		if why := c.authority("build", "verify"); why != "" {
			w.BlockedKind = "authority"
			block(st, w, why)
			return nil
		}
	}
	if w.State == "cancel_requested" {
		w.State = "canceled"
		a.State = "canceled"
		st.event("controller", wp, "canceled", a.ID)
	} else if (w.State == "building" || w.State == "reconciling" || w.BlockedKind == "unknown") && a.CandidateSHA != "" {
		w.State = "verifying"
		a.State = "verifying"
		w.Reason = ""
		w.BlockedKind = ""
	} else if a.WorkerEnd != "" && w.State != "canceled" {
		a.State = "stopped"
		w.BlockedKind = "worker_stopped"
		reason := "registered worker stopped; reconcile outstanding usage before reassignment"
		if a.Spent != nil {
			reason = "registered worker stopped; owner may reassign the approved revision"
		}
		if w.State != "blocked" || w.Reason != reason {
			block(st, w, reason)
		}
	} else if (w.State == "building" || w.State == "reconciling") && a.CandidateSHA == "" {
		a.State = "indeterminate"
		w.BlockedKind = "unknown"
		block(st, w, "worker stopped without confirmed candidate")
	}
	return nil
}

// Observe is a trusted adapter/broker entry point, never a candidate callback or
// an owner-supplied estimate. An unknown measurement retains its reservation.
func (c *Controller) Observe(ctx context.Context, key, wp string, obs WorkerObservation) (*State, error) {
	if !identifier.MatchString(key) {
		return nil, ErrInvalid
	}
	lock, err := c.gateWriter(ctx)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	st, err := c.snapshot()
	if err != nil {
		return nil, err
	}
	spec, _ := fingerprint([]any{c.planSHA, "observe", wp, obs})
	if old, ok := st.Operations[key]; ok {
		if old.SpecSHA256 != spec {
			return nil, ErrConflict
		}
		return st, nil
	}
	if err := c.recordObservation(st, wp, obs); err != nil {
		return nil, err
	}
	st.Operations[key] = Operation{SpecSHA256: spec, Handle: obs.ExecutionID}
	if err := c.save(st); err != nil {
		return nil, err
	}
	return st, nil
}

func (c *Controller) CancelExecution(ctx context.Context, key, wp, id string, generation int, reason string) (*State, error) {
	return c.controlExecution(ctx, "cancel", key, wp, id, generation, reason, false)
}
func (c *Controller) CancelActiveExecution(ctx context.Context, key, wp, id string, generation int, reason string) (*State, error) {
	return c.controlExecution(ctx, "cancel", key, wp, id, generation, reason, true)
}

func (c *Controller) Reassign(ctx context.Context, key, wp, id string, generation int, reason string) (*State, error) {
	return c.controlExecution(ctx, "reassign", key, wp, id, generation, reason, false)
}
func (c *Controller) Resume(ctx context.Context, key, wp, reason string) (*State, error) {
	return c.controlExecution(ctx, "resume", key, wp, "", 0, reason, false)
}

func (c *Controller) controlExecution(ctx context.Context, action, key, wp, id string, generation int, reason string, activeOnly bool) (*State, error) {
	reason = strings.TrimSpace(reason)
	if !identifier.MatchString(key) || !identifier.MatchString(wp) || reason == "" || len(reason) > 2048 {
		return nil, ErrInvalid
	}
	lock, err := c.gateWriter(ctx)
	if err != nil {
		return nil, err
	}
	st, err := c.controlLocked(action, key, wp, id, generation, reason, activeOnly)
	lock.Close()
	if err != nil || action == "cancel" {
		return st, err
	}
	// An existing driver will see the replacement upon return; otherwise this
	// call owns dispatch. No extra human start is necessary.
	latest, err := c.Pump(ctx)
	if errors.Is(err, ErrBusy) {
		return st, nil
	}
	return latest, err
}
func (c *Controller) controlLocked(action, key, wp, id string, gen int, reason string, activeOnly bool) (*State, error) {
	st, err := c.snapshot()
	if err != nil {
		return nil, err
	}
	fields := []any{c.planSHA, action, wp, id, gen, reason}
	if activeOnly {
		fields = append(fields, activeOnly)
	}
	spec, _ := fingerprint(fields)
	if old, ok := st.Operations[key]; ok {
		if old.SpecSHA256 != spec {
			return nil, ErrConflict
		}
		return st, nil
	}
	if why := c.authority(action); why != "" {
		return nil, fmt.Errorf("%w: %s", ErrForbidden, why)
	}
	w := st.Work[wp]
	if w == nil {
		return nil, ErrInvalid
	}
	a := latest(w)
	if a == nil {
		return nil, ErrConflict
	}
	if action != "resume" && (a.ID != id || a.Generation != gen) {
		return nil, ErrConflict
	}
	if activeOnly && (a.Terminated || (w.State != "building" && w.State != "verifying" && w.State != "reconciling")) {
		return nil, ErrConflict
	}
	handle := a.ID
	switch action {
	case "cancel":
		if w.State == "canceled" || w.State == "cancel_requested" {
			st.Operations[key] = Operation{SpecSHA256: spec, Handle: a.ID}
			if err := c.save(st); err != nil {
				return nil, err
			}
			return st, nil
		}
		if w.State == "rejected" {
			return nil, ErrConflict
		}
		supersede(st, w)
		w.State = "cancel_requested"
		w.Reason = reason
		w.BlockedKind = ""
		a.State = "cancel_requested"
		if a.Terminated {
			w.State = "canceled"
			a.State = "canceled"
		}
	case "reassign":
		if w.State != "building" && w.State != "reconciling" && w.BlockedKind != "unknown" && w.BlockedKind != "worker_stopped" {
			return nil, ErrConflict
		}
		p := c.spec(wp)
		if c.requiresWorkerEnd(w) && (!a.Terminated || a.Spent == nil) {
			return nil, fmt.Errorf("%w: prior registered worker termination and usage must be reconciled", ErrConflict)
		}
		ri := a.revisionIndex()
		rev := p.Attempts[ri]
		if why := c.preflight(p, w, len(w.Attempts), "reassign"); why != "" {
			return nil, fmt.Errorf("%w: %s", ErrForbidden, why)
		}
		if hold := c.publicationHold(st, wp); hold != "" {
			return nil, fmt.Errorf("%w: %s", ErrConflict, hold)
		}
		if why := c.browserConflict(st, p, nil, "", ""); why != "" {
			return nil, fmt.Errorf("%w: %s", ErrConflict, why)
		}
		if c.nativeBusy(st, w) {
			return nil, fmt.Errorf("%w: %s", ErrConflict, nativeCapacityWait)
		}
		if rev.Units > c.available(st) {
			return nil, fmt.Errorf("%w: reservation budget unavailable", ErrConflict)
		}
		n := len(w.Attempts) + 1
		newAttempt := Attempt{PlanSHA256: st.ActivePlanSHA256, ID: c.attemptID(st.ActivePlanSHA256, wp, n), Number: n, Generation: n, Revision: ri + 1, Operation: "reassign", State: "building", BaseSHA: a.BaseSHA, Reserved: rev.Units, ProposalSHA256: a.ProposalSHA256}
		acquireBrowser(st, p, &newAttempt, "builder", newAttempt.ID)
		a.State = "superseded"
		w.Attempts = append(w.Attempts, newAttempt)
		w.State = "building"
		w.Reason = ""
		w.BlockedKind = ""
		handle = newAttempt.ID
		st.event("controller", wp, "reserve_and_dispatch", handle)
	case "resume":
		if w.BlockedKind != "iteration" || nextRevision(w) >= len(c.spec(wp).Attempts) {
			return nil, ErrConflict
		}
		if why := c.authority("retry", "build", "verify"); why != "" {
			return nil, ErrForbidden
		}
		w.IterationOffset = len(w.Attempts)
		w.State = "pending"
		w.NextOperation = "retry"
		w.BlockedKind = ""
		w.Reason = ""
	}
	st.Operations[key] = Operation{SpecSHA256: spec, Handle: handle}
	st.event(c.plan.Owner, wp, action, reason)
	if err := c.save(st); err != nil {
		return nil, err
	}
	return st, nil
}

func failureKind(a *Attempt) string {
	if a == nil {
		return ""
	}
	result, _ := currentObservation(a)
	if result == nil || result.Status != "Fail" {
		return ""
	}
	parts := []string{result.Manifest.ContractSHA256}
	for _, r := range result.Manifest.Conditions {
		if r.Status == "Fail" {
			parts = append(parts, r.ID+"="+r.Reason)
		}
	}
	if len(parts) == 1 {
		return ""
	}
	sort.Strings(parts[1:])
	key, _ := fingerprint(parts)
	return key
}
func enforceIteration(st *State, w *Work) {
	if w.State != "failed" || w.IterationOffset < 0 || w.IterationOffset >= len(w.Attempts) {
		return
	}
	window := w.Attempts[w.IterationOffset:]
	count := 0
	previous, current := "", ""
	for i := range window {
		a := &window[i]
		if a.Operation == "retry" || a.Operation == "revise" {
			count++
		}
		result, _ := currentObservation(a)
		if result == nil {
			continue
		} // a disconnected intermediate lease did not run a check
		if result.Status == "Fail" {
			previous, current = current, failureKind(a)
		} else {
			previous, current = "", ""
		}
	}
	if (current != "" && current == previous) || count >= 3 {
		w.BlockedKind = "iteration"
		block(st, w, "bounded iteration reached; an authorized resume or replan is required")
	}
}

func (c *Controller) checkPublicationFenceLocked(ctx context.Context, st *State, wp, id string, gen int, sha string) error {
	if why := c.authority("publish"); why != "" {
		return fmt.Errorf("%w: %s", ErrForbidden, why)
	}
	w, a, err := c.validateLease(st, wp, id, gen)
	if err != nil {
		return err
	}
	if a != latest(w) || !gitSHA.MatchString(sha) || a.CandidateSHA != sha || !slices.Contains([]string{"accepted", "verified"}, w.State) ||
		(HumanGateRequired(&c.plan, wp) && w.State != "accepted") {
		return ErrConflict
	}
	if hold := c.publicationHold(st, wp); hold != "" {
		return fmt.Errorf("%w: %s", ErrConflict, hold)
	}
	for _, p := range w.Publications {
		if p.Status == "published" {
			continue
		}
		if p.ExecutionID == id && p.Generation == gen && p.CandidateSHA == sha && (p.Status == "prepared" || p.Status == "dispatching") {
			continue
		}
		return fmt.Errorf("%w: unresolved publication on %s (%s)", ErrConflict, wp, p.Status)
	}
	spec := c.spec(wp)
	contract := currentContract(spec, w)
	target, req, err := acceptanceTarget(contract, w)
	if err != nil || c.CheckEvidence == nil || c.CheckEvidence(ctx, contract, req, target.ManifestSHA256) != nil {
		return ErrConflict
	}
	if why := c.authority("publish"); why != "" {
		return fmt.Errorf("%w: %s", ErrForbidden, why)
	}
	return ctx.Err()
}
func (c *Controller) WithPublicationFence(ctx context.Context, wp, id string, gen int, sha string, fn func() error) error {
	if fn == nil {
		return ErrInvalid
	}
	lock, err := c.gateWriter(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	st, err := c.snapshot()
	if err != nil {
		return err
	}
	if err := c.checkPublicationFenceLocked(ctx, st, wp, id, gen, sha); err != nil {
		return err
	}
	return fn()
}
