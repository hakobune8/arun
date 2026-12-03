package rdad

import (
	"context"
	"errors"
	"sort"
)

func (c *Controller) publicationHold(st *State, wpID string) string {
	pending := append([]string(nil), c.spec(wpID).DependsOn...)
	seen := map[string]bool{}
	for len(pending) > 0 {
		id := pending[0]
		pending = pending[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		w := st.Work[id]
		var waiting []string
		for key, p := range w.Publications {
			if p.Status != "published" {
				waiting = append(waiting, key)
			}
		}
		if len(waiting) > 0 {
			sort.Strings(waiting)
			p := w.Publications[waiting[0]]
			why := "publication on " + id + " is " + p.Status
			if p.Reason != "" {
				why += ": " + p.Reason
			}
			return why
		}
		pending = append(pending, c.spec(id).DependsOn...)
	}
	return ""
}

// Recovery must consult the same engine that owns the saved execution.
func (c *Controller) observes(w *Work) bool {
	spec := w.PlanRevision.packageSpec(c.spec(w.ID))
	if spec == nil {
		return false
	}
	engine, err := packageEngine(spec)
	return err != nil || namedWorker(spec, engine) || c.Reconcile != nil
}

func (c *Controller) observeAttempt(ctx context.Context, w *Work, a *Attempt) (WorkerObservation, error) {
	wp := w.ID
	spec := w.PlanRevision.packageSpec(c.spec(wp))
	engine, err := packageEngine(spec)
	if err != nil {
		return WorkerObservation{}, err
	}
	if !namedWorker(spec, engine) {
		return c.Reconcile(ctx, wp, *a)
	}
	if adapter := c.Adapters[engine]; adapter != nil {
		return adapter.Observe(ctx, wp, *a)
	}
	return WorkerObservation{}, errors.New("recorded execution adapter unavailable")
}

func (c *Controller) pendingObservations(st *State) bool {
	for _, w := range st.Work {
		if c.ReadVerification != nil {
			for i := range w.Attempts {
				a := &w.Attempts[i]
				if l := a.BrowserLease; l != nil && l.Role == "verifier" {
					return true
				}
			}
		}
		if c.IndependentVerifierKey != "" && w.State == "verifying" {
			return true
		}
		if c.observes(w) {
			for i := range w.Attempts {
				a := &w.Attempts[i]
				if !a.Terminated || a.Spent == nil {
					return true
				}
			}
		}
		for _, p := range w.Publications {
			if p.Status == "unknown" || p.Status == "dispatching" {
				return true
			}
		}
	}
	return false
}

// The adapter is polled for every outstanding handle. A superseded lease may
// still own a reservation even after the current generation was accepted.
func (c *Controller) observeWorkers(ctx context.Context, st *State, mayDispatch bool) (bool, error) {
	dirty := c.reconcileBrowserReceipts(ctx, st)
	var problem error
	for i := range c.plan.Packages {
		wp := &c.plan.Packages[i]
		w := st.Work[wp.ID]
		if !c.observes(w) {
			continue
		}
		for i := range w.Attempts {
			a := &w.Attempts[i]
			if a.Terminated && a.Spent != nil {
				continue
			}
			current := a == latest(w)
			// Reassignment saves its new reservation before the next pump can publish the
			// immutable job. Let the registered adapter Start that generation. A crash
			// after publishing is safe because mailbox Start compares existing bytes.
			if current && mayDispatch && w.State == "building" && a.State == "building" && ((a.Operation == "reassign" && c.requiresWorkerEnd(w)) || (w.PlanRevision != nil && !a.Dispatched && !a.Terminated)) {
				continue
			}
			driving := current && (w.State == "building" || w.State == "reconciling" || w.BlockedKind == "unknown")
			obs, err := c.observeAttempt(ctx, w, a)
			absent := errors.Is(err, ErrWorkerAbsent)
			canDispatch := mayDispatch && c.authority("build", "verify") == ""
			if absent {
				if c.waitingForRecovery(st, wp, w) {
					continue
				}
				// Missing evidence is not evidence that an acknowledged candidate
				// never ran. Preserve that reservation until its meter reports.
				if a.Terminated || a.CandidateSHA != "" || a.ReportedSHA != "" {
					continue
				}
				if current && canDispatch && w.State != "cancel_requested" {
					if driving && w.State != "building" {
						w.State, w.Reason, w.BlockedKind, a.State = "building", "", "", "building"
						dirty = true
					}
					continue
				}
				zero := int64(0)
				obs = WorkerObservation{ExecutionID: a.ID, Generation: a.Generation, Terminal: true, Units: &zero}
			} else if err != nil || obs.ExecutionID != a.ID || obs.Generation != a.Generation || !obs.Terminal {
				if driving && w.State == "building" && canDispatch {
					w.State, w.Reason, a.State = "reconciling", "waiting for existing worker handle", "reconciling"
					dirty = true
				}
				continue
			}
			// The accepted handle and successful Build response must describe
			// the same object. A later, cost-only receipt may omit an already
			// independently confirmed candidate.
			if a.ReportedSHA != "" && obs.CandidateSHA != a.ReportedSHA && (obs.CandidateSHA != "" || a.CandidateSHA != a.ReportedSHA) {
				continue
			}
			prevState, prevKind, prevAttemptState, events := w.State, w.BlockedKind, a.State, len(st.Events)
			if driving && !canDispatch {
				why := c.authority("build", "verify")
				if why == "" {
					why = "execution grant unavailable"
				}
				w.BlockedKind = "authority"
				block(st, w, why)
			}
			// A receipt written under the original lease can be collected after
			// cancellation, even if no Pump saw it before the owner canceled.
			// The adapter has validated its candidate and meter. Collect only
			// terminality and cost; never advance the withdrawn candidate.
			if obs.Terminal && c.requiresWorkerEnd(w) && (w.State == "cancel_requested" || w.State == "canceled" || !current || a.WorkerEnd != "") {
				obs.CandidateSHA = ""
			}
			if err := c.recordObservation(st, wp.ID, obs); err != nil {
				problem = errors.Join(problem, err)
				continue
			}
			dirty = dirty || len(st.Events) != events || w.State != prevState || w.BlockedKind != prevKind || a.State != prevAttemptState
		}
	}
	return dirty, problem
}

// A withdrawn grant ends new side effects. Protected facts about work already
// issued, including spend and cancellation completion, remain collectible.
func (c *Controller) observeOnlyLocked(ctx context.Context, st *State) (*State, error) {
	pubErr := c.observePublicationsLocked(ctx, st)
	dirty, workerErr := c.observeWorkers(ctx, st, false)
	var saveErr error
	if dirty {
		saveErr = c.save(st)
	}
	return st, errors.Join(pubErr, workerErr, saveErr)
}
