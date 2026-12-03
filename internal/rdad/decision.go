package rdad

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

func (c *Controller) deny(st *State, r *GateRequest, actor string, in *Answer, reason string, err error) (*State, error) {
	key, _ := in.Target.key()
	// An identical denial is one incident, including duplicate browser delivery.
	for i := len(st.Events) - 1; i >= 0; i-- {
		e := st.Events[i]
		if e.Outcome == "denied" && e.RequestID == r.ID && strings.EqualFold(e.Actor, actor) &&
			e.Decision == in.Action && e.Reason == reason && e.TargetSHA256 == key {
			return nil, err
		}
	}
	gateEvent(st, r, actor, "gate_answer_denied", "denied", reason)
	e := &st.Events[len(st.Events)-1]
	e.Decision = in.Action
	e.TargetSHA256 = key
	if saveErr := c.save(st); saveErr != nil {
		return nil, saveErr
	}
	return nil, fmt.Errorf("%w: %s", err, reason)
}

// Serialize concurrent browser answers. Background execution may temporarily
// hold the lease; an HTTP request may cancel while waiting for it.
func (c *Controller) gateWriter(ctx context.Context) (*os.File, error) {
	for {
		lock, err := lockWriter(filepath.Join(c.dir, "writer.lock"))
		if !errors.Is(err, ErrBusy) {
			return lock, err
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *Controller) Decide(ctx context.Context, actor string, answer Answer) (*State, error) { //nolint:gocritic // Snapshot the submitted answer before waiting on the writer lease.
	return c.DecideBefore(ctx, actor, answer, time.Time{})
}

// DecideBefore applies a session deadline only to the human decision. Subsequent
// authorized work runs under the existing phase grant and server lifecycle.
func (c *Controller) DecideBefore(ctx context.Context, actor string, answer Answer, sessionExpires time.Time) (*State, error) { //nolint:gocritic // Snapshot the submitted answer before waiting on the writer lease.
	decisionCtx := ctx
	if !sessionExpires.IsZero() {
		if !time.Now().Before(sessionExpires) {
			return nil, ErrForbidden
		}
		capped, cancel := context.WithDeadline(ctx, sessionExpires)
		defer cancel()
		decisionCtx = capped
	}
	answer.Reason = strings.TrimSpace(answer.Reason)
	if answer.Reason == "" && (c.ProjectID == "" || answer.Action != "approve") {
		return nil, ErrInvalid
	}
	if actor == "" {
		return nil, ErrForbidden
	}
	if !identifier.MatchString(answer.RequestID) || len(answer.Reason) > 2048 || !slices.Contains(gateActions(), answer.Action) {
		return nil, ErrInvalid
	}
	lock, err := c.gateWriter(decisionCtx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, ErrForbidden
		}
		return nil, err
	}
	// The effect is committed before scheduling dependent work. A crash between
	// these steps is repaired by the ordinary startup Pump.
	st, advance, err := c.decideLocked(decisionCtx, actor, &answer)
	lock.Close()
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, ErrForbidden
	}
	if err != nil {
		return nil, err
	}
	if advance {
		_, driveErr := c.Pump(ctx)
		if driveErr != nil && !errors.Is(driveErr, ErrBusy) && !errors.Is(driveErr, context.Canceled) {
			return nil, driveErr
		}
		return c.View(context.WithoutCancel(ctx), actor)
	}
	return st, nil
}

func (c *Controller) decideLocked(ctx context.Context, actor string, in *Answer) (*State, bool, error) {
	st, err := c.snapshot()
	if err != nil {
		return nil, false, err
	}
	grant, err := c.currentGrant()
	if err != nil {
		return nil, false, err
	}
	now := time.Now().UTC()
	changed, err := c.materialize(st, &grant, now)
	if err != nil {
		return nil, false, err
	}
	if changed {
		if err := c.save(st); err != nil {
			return nil, false, err
		}
	}
	r := st.Requests[in.RequestID]
	if r == nil {
		return nil, false, ErrConflict
	}
	refuse := func(reason string, kind error) (*State, bool, error) {
		_, e := c.deny(st, r, actor, in, reason, kind)
		return nil, false, e
	}
	if !grant.actorAllowed(actor, r.WP, "view", now) {
		return refuse("actor cannot view this request", ErrForbidden)
	}
	actual, keyErr := in.Target.key()
	want, _ := r.Target.key()
	if keyErr != nil || actual != want {
		return refuse("answer target differs from the issued target", ErrConflict)
	}
	if d := r.Decision; d != nil {
		if strings.EqualFold(actor, d.Actor) && d.Action == in.Action && d.Reason == in.Reason {
			result, e := c.projected(ctx, st, &grant, actor, now)
			return result, false, e
		}
		return refuse("request already has a different decision", ErrConflict)
	}
	w := st.Work[r.WP]
	if r.State != "pending" || w == nil || w.RequestID != r.ID || w.State != "awaiting_acceptance" {
		return refuse("approval request is no longer current", ErrConflict)
	}
	permitted := func(p Plan, t time.Time) bool {
		return !p.Revoked && t.Before(r.Expires) && t.Before(p.Expires) &&
			slices.Contains(p.Operations, "decide") && p.actorAllowed(actor, r.WP, "decide", t)
	}
	if !permitted(grant, now) {
		return refuse("decision authority unavailable or expired", ErrForbidden)
	}
	spec := c.spec(r.WP)
	contract := currentContract(spec, w)
	target, source, err := acceptanceTarget(contract, w)
	if err != nil {
		return refuse("verified target is unavailable", ErrConflict)
	}
	key, _ := target.key()
	if key != want {
		return refuse("verified target has changed", ErrConflict)
	}
	if (c.IndependentVerifierKey != "" || in.Action == "approve") &&
		(c.CheckEvidence == nil || c.CheckEvidence(ctx, contract, source, target.ManifestSHA256) != nil) {
		if c.IndependentVerifierKey != "" {
			return refuse(signedEvidenceUnavailable, ErrConflict)
		}
		return refuse("independent evidence could not be restored", ErrConflict)
	}
	// Evidence rechecking can take time. Re-read the live grant and expiry at
	// the commit point while still holding the same writer lease.
	grant, err = c.currentGrant()
	now = time.Now().UTC()
	if err != nil || !permitted(grant, now) {
		return refuse("authority changed before decision commit", ErrForbidden)
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	r.Decision = &Decision{Action: in.Action, Actor: actor, Reason: in.Reason, At: now}
	switch in.Action {
	case "approve":
		r.State = "approved"
		w.State = "accepted"
	case "return":
		r.State = "returned"
		w.State = "changes_requested"
	case "reject":
		r.State = "rejected"
		w.State = "rejected"
	}
	w.Reason = in.Reason
	gateEvent(st, r, actor, "gate_decided", r.State, in.Reason)
	event := &st.Events[len(st.Events)-1]
	event.Decision = in.Action
	event.CandidateSHA = r.Target.CandidateSHA
	event.ManifestSHA256 = r.Target.ManifestSHA256
	if err := c.save(st); err != nil {
		return nil, false, err
	}
	out, err := c.projected(ctx, st, &grant, actor, now)
	return out, in.Action == "approve", err
}

// CancelGate closes an outstanding human request without converting it into a
// decision. An owner may cancel only when the current grant allows that operation.
func (c *Controller) CancelGate(ctx context.Context, actor, id string) (*State, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lock, err := lockWriter(filepath.Join(c.dir, "writer.lock"))
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	st, err := c.snapshot()
	if err != nil {
		return nil, err
	}
	grant, err := c.currentGrant()
	if err != nil {
		return nil, err
	}
	if actor == "" || !strings.EqualFold(actor, grant.Owner) || c.authority("cancel_gate") != "" {
		return nil, ErrForbidden
	}
	r := st.Requests[id]
	if r == nil {
		return nil, ErrInvalid
	}
	if r.State == "canceled" {
		return c.projected(ctx, st, &grant, actor, time.Now())
	}
	if r.State != "pending" || st.Work[r.WP].RequestID != r.ID {
		return nil, ErrConflict
	}
	r.State = "canceled"
	block(st, st.Work[r.WP], "owner canceled the gate")
	gateEvent(st, r, actor, "gate_canceled", "canceled", "owner canceled the gate")
	if err := c.save(st); err != nil {
		return nil, err
	}
	return c.projected(ctx, st, &grant, actor, time.Now())
}

// Reverify creates a new observation of the identical commit. Its operation ID
// deterministically names the verifier receipt even if the controller exits
// after the verifier writes it and before the state transaction commits.
func (c *Controller) Reverify(ctx context.Context, key, wpID string) (*State, error) {
	return c.reverify(ctx, key, wpID, nil)
}
func (c *Controller) reverify(ctx context.Context, key, wpID string, wake *evidenceWake) (*State, error) {
	if !identifier.MatchString(key) || !identifier.MatchString(wpID) {
		return nil, ErrInvalid
	}
	driver, err := lockWriter(filepath.Join(c.dir, "driver.lock"))
	if err != nil {
		return nil, err
	}
	defer driver.Close()
	lock, err := lockWriter(filepath.Join(c.dir, "writer.lock"))
	if err != nil {
		return nil, err
	}
	tx := &writerTxn{c, lock}
	defer tx.release()
	st, err := c.snapshot()
	if err != nil {
		return nil, err
	}
	w := st.Work[wpID]
	if w == nil {
		return nil, ErrInvalid
	}
	fprint, _ := fingerprint([]string{c.planSHA, "reverify", wpID})
	if old, ok := st.Operations[key]; ok {
		if old.SpecSHA256 != fprint {
			return nil, ErrConflict
		}
		return st, nil
	}
	if wake != nil {
		current, err := c.evidenceReady(st, wpID)
		if err != nil {
			return nil, err
		}
		if current == nil || *current != *wake {
			return st, nil
		}
	}
	if why := c.authority("reverify", "verify"); why != "" {
		return nil, fmt.Errorf("%w: %s", ErrForbidden, why)
	}
	if len(w.Attempts) == 0 {
		return nil, ErrConflict
	}
	a := &w.Attempts[len(w.Attempts)-1]
	previous, _ := currentObservation(a)
	recoverable := w.State == "blocked" && gitSHA.MatchString(a.CandidateSHA) && a.Terminated && previous != nil && (previous.Status == "Blocked" || w.Reason == staleContractReason)
	if !recoverable && w.State != "awaiting_acceptance" && w.State != "accepted" && w.State != "verified" {
		return nil, ErrConflict
	}
	subject, _ := fingerprint([]string{c.planSHA, wpID, a.ID, key})
	req := verify.Request{Commit: a.CandidateSHA, ExecutionID: a.ID, AttemptID: "check-" + subject[:32], Retry: true}
	wp := c.spec(wpID)
	nextIndex := *w.ContractIndex
	if !recoverable {
		nextIndex = min(nextIndex+1, len(wp.RecheckContracts))
	}
	contract := contractAt(wp, nextIndex)
	var result verify.Result
	var checkErr error
	if contract.TargetOS != c.hostOS && (c.IndependentVerifierKey == "" || contract.TargetOS != c.IndependentVerifierOS) {
		result.Status = verify.Blocked
		result.Reason = "no worker for required OS " + contract.TargetOS
		checkErr = errors.New(result.Reason)
	} else {
		originalState, requestID := w.State, w.RequestID
		w, a, result, checkErr, err = c.verifyWithSeat(ctx, tx, st, wp, w, a, contract, req)
		if err != nil {
			return nil, err
		}
		if wp.needsBrowser() && errors.Is(checkErr, ErrVerifierPending) {
			// The same operation key can collect the receipt; keep the seat.
			return st, checkErr
		}
		if a != latest(w) || w.RequestID != requestID || w.State != originalState {
			// An owner or generation fence won while the verifier was running.
			// The protected manifest remains available as a historical observation;
			// it must not replace the active receipt or reactivate a canceled gate.
			st.Operations[key] = Operation{SpecSHA256: fprint, Handle: req.AttemptID}
			st.event("verifier", wpID, "late_reverification", result.ManifestSHA256)
			if err := c.save(st); err != nil {
				return nil, err
			}
			return st, ErrConflict
		}
	}
	supersede(st, w)
	w.ContractIndex = &nextIndex
	a.Rechecks = append(a.Rechecks, result)
	st.Operations[key] = Operation{SpecSHA256: fprint, Handle: req.AttemptID}
	st.event("verifier", wpID, "reverified", result.ManifestSHA256)
	switch {
	case c.authority("reverify", "verify") != "":
		block(st, w, "verification authority ended")
	case checkErr != nil || !completeReceipt(contract, req, &result):
		block(st, w, "repeat verification evidence unavailable")
	case result.Status == "Fail":
		w.State = "failed"
		w.Reason = result.Reason
		enforceIteration(st, w)
	case HumanGateRequired(&c.plan, wpID):
		w.State = "awaiting_acceptance"
		w.Reason = ""
		target, _, e := acceptanceTarget(contract, w)
		if e != nil {
			return nil, e
		}
		if _, e = c.issueGate(st, w, &target); e != nil {
			return nil, e
		}
	default:
		w.State = "verified"
		w.Reason = ""
	}
	// This observation supersedes the original stop even when a recovery
	// agent is offline or has already proposed a plan change.
	if r := w.RecoveryRequest; r != nil && !r.Released && (r.Pending() || r.Status == "proposal") {
		st.stalePreparation(r)
		r.Status, r.Detail = "stale", "The original stop is no longer current"
		st.recoveryEvent(r, "controller", "stale", r.Detail)
	}
	if err := c.save(st); err != nil {
		return nil, err
	}
	return st, nil
}
