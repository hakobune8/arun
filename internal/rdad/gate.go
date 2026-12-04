package rdad

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

var ErrForbidden = errors.New("RDAD gate permission denied")

type Delegation struct {
	Actor      string    `json:"actor"`
	WP         string    `json:"wp"`
	Operations []string  `json:"operations"`
	Expires    time.Time `json:"expires"`
	Revoked    bool      `json:"revoked,omitempty"`
}
type Artifact struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}
type GateTarget struct {
	ContractVersion string     `json:"contractVersion"`
	ContractSHA256  string     `json:"contractSHA256"`
	CandidateSHA    string     `json:"candidateSHA"`
	Artifacts       []Artifact `json:"artifacts"`
	ManifestSHA256  string     `json:"manifestSHA256"`
}
type Answer struct {
	RequestID string     `json:"requestId"`
	Target    GateTarget `json:"target"`
	Action    string     `json:"action"`
	Reason    string     `json:"reason"`
}
type Decision struct {
	Action string    `json:"action"`
	Actor  string    `json:"actor"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}
type GateRequest struct {
	ID               string     `json:"id"`
	WP               string     `json:"wp"`
	Target           GateTarget `json:"target"`
	State            string     `json:"state"`
	Expires          time.Time  `json:"expires"`
	Owner            string     `json:"owner"`
	AllowedDecisions []string   `json:"allowedDecisions"`
	Decision         *Decision  `json:"decision,omitempty"`
}
type GateForecast struct {
	WP             string    `json:"wp"`
	Condition      string    `json:"condition"`
	Owner          string    `json:"owner"`
	Delegates      []string  `json:"delegates"`
	Expires        time.Time `json:"expires"`
	Operations     []string  `json:"operations"`
	RemainingUnits int64     `json:"remainingUnits"`
	Active         bool      `json:"active"`
	RequestID      string    `json:"requestId,omitempty"`
}

// HumanGateRequired returns the explicitly requested policy, with one default
// gate per terminal work package when loading a plan predating this field.
func HumanGateRequired(p *Plan, id string) bool {
	found := false
	required := true
	for i := range p.Packages {
		wp := &p.Packages[i]
		if wp.ID == id {
			found = true
			if wp.HumanGate != nil {
				return *wp.HumanGate
			}
		}
		if slices.Contains(wp.DependsOn, id) {
			required = false
		}
	}
	return found && required
}

func gateActions() []string { return []string{"approve", "return", "reject"} }

func (c *Controller) currentGrant() (Plan, error) {
	if c.CurrentPlan == nil {
		return c.plan, nil
	}
	p, err := c.CurrentPlan()
	if err != nil {
		return Plan{}, err
	}
	sha, err := planHash(&p)
	if err != nil || sha != c.planSHA {
		return Plan{}, fmt.Errorf("%w: current grant changed", ErrConflict)
	}
	return p, nil
}

// CanViewWP checks the reader's grant for a work package from this plan.
func (p *Plan) CanViewWP(actor, wp string) bool {
	return p.actorAllowed(actor, wp, "view", time.Now().UTC())
}

func (p *Plan) actorAllowed(actor, wp, op string, now time.Time) bool {
	if actor == "" {
		return false
	}
	if strings.EqualFold(actor, p.Owner) {
		return true
	}
	if p.Revoked || !now.Before(p.Expires) {
		return false
	}
	for _, d := range p.Delegates {
		if strings.EqualFold(actor, d.Actor) && d.WP == wp && !d.Revoked && now.Before(d.Expires) &&
			(slices.Contains(d.Operations, op) || (op == "view" && slices.Contains(d.Operations, "decide"))) {
			return true
		}
	}
	return false
}

// key treats artifacts as a set while preserving both the path and its
// content identity. The canonical copy never mutates the browser's input.
func (target *GateTarget) key() (string, error) {
	t := *target
	if t.ContractVersion == "" || !sha256Text.MatchString(t.ContractSHA256) || !sha256Text.MatchString(t.ManifestSHA256) ||
		!gitSHA.MatchString(t.CandidateSHA) || len(t.Artifacts) == 0 || len(t.Artifacts) > 256 {
		return "", ErrInvalid
	}
	t.Artifacts = slices.Clone(t.Artifacts)
	sort.Slice(t.Artifacts, func(i, j int) bool { return t.Artifacts[i].Path < t.Artifacts[j].Path })
	for i, a := range t.Artifacts {
		if a.Path == "" || len(a.Path) > 1024 || !sha256Text.MatchString(a.SHA256) || (i > 0 && a.Path == t.Artifacts[i-1].Path) {
			return "", ErrInvalid
		}
	}
	return fingerprint(t)
}

func currentObservation(a *Attempt) (*verify.Result, verify.Request) {
	if n := len(a.Rechecks); n > 0 {
		return &a.Rechecks[n-1], a.Rechecks[n-1].Manifest.Request
	}
	return a.Verification, verify.Request{Commit: a.CandidateSHA, ExecutionID: a.ID, AttemptID: a.ID, Retry: a.Number > 1}
}

// contractAt chooses only from contracts already bound into the owner's plan.
func contractAt(wp *Package, rechecks int) verify.Contract {
	if rechecks == 0 || len(wp.RecheckContracts) == 0 {
		return wp.Contract
	}
	return wp.RecheckContracts[min(rechecks, len(wp.RecheckContracts))-1]
}

const staleContractReason = "new verification under the current approved contract is required"

func currentContract(wp *Package, w *Work) verify.Contract {
	return contractAt(wp, *w.ContractIndex)
}

// CurrentVerification identifies the latest observation under the package's
// current approved contract, including independent rechecks.
func CurrentVerification(wp *Package, w *Work) (verify.Contract, *verify.Result, verify.Request, bool) {
	if len(w.Attempts) == 0 {
		return verify.Contract{}, nil, verify.Request{}, false
	}
	idx := 0
	if w.ContractIndex != nil {
		idx = *w.ContractIndex
	}
	if idx < 0 || idx > len(wp.RecheckContracts) {
		return verify.Contract{}, nil, verify.Request{}, false
	}
	res, req := currentObservation(&w.Attempts[len(w.Attempts)-1])
	return contractAt(wp, idx), res, req, res != nil
}

// Records preceding the WP-level cursor counted observations within each
// attempt. Recover the furthest authorized contract actually reached, even
// when a later build began under the earlier implementation's fallback.
func restoreContractPosition(st *State, wp *Package, w *Work) error {
	if w.ContractIndex != nil {
		if *w.ContractIndex < 0 || *w.ContractIndex > len(wp.RecheckContracts) {
			return errors.New("invalid persisted revision contract position")
		}
		return nil
	}
	index := 0
	for i := range w.Attempts {
		a := &w.Attempts[i]
		index = max(index, min(len(wp.RecheckContracts), len(a.Rechecks)))
	}
	w.ContractIndex = &index
	st.needsWrite = true
	if index == 0 || (w.State != "awaiting_acceptance" && w.State != "verified" && w.State != "accepted") {
		return nil
	}
	if _, _, err := acceptanceTarget(currentContract(wp, w), w); err != nil {
		// Keep previous decisions and observations in their original form.
		// Supersede only a live request and require a fresh current-contract proof.
		supersede(st, w)
		block(st, w, staleContractReason)
	}
	return nil
}

func acceptanceTarget(contract verify.Contract, w *Work) (GateTarget, verify.Request, error) {
	if len(w.Attempts) == 0 {
		return GateTarget{}, verify.Request{}, ErrConflict
	}
	a := &w.Attempts[len(w.Attempts)-1]
	res, req := currentObservation(a)
	if res == nil || req.Commit != a.CandidateSHA || req.ExecutionID != a.ID || res.Status != "Pass" || !completeReceipt(contract, req, res) {
		return GateTarget{}, req, ErrConflict
	}
	m := res.Manifest
	t := GateTarget{ContractVersion: m.ContractVersion, ContractSHA256: m.ContractSHA256, CandidateSHA: m.Commit, ManifestSHA256: res.ManifestSHA256}
	byPath := make(map[string]string)
	for _, r := range m.Conditions {
		byPath[r.Path] = r.ArtifactSHA256
	}
	for _, output := range m.Outputs {
		if prior, ok := byPath[output.Path]; ok && prior != output.SHA256 {
			return GateTarget{}, req, ErrConflict
		}
		byPath[output.Path] = output.SHA256
	}
	for path, sha := range byPath {
		t.Artifacts = append(t.Artifacts, Artifact{path, sha})
	}
	sort.Slice(t.Artifacts, func(i, j int) bool { return t.Artifacts[i].Path < t.Artifacts[j].Path })
	_, err := t.key()
	return t, req, err
}

func gateEvent(st *State, r *GateRequest, actor, action, outcome, reason string) {
	st.event(actor, r.WP, action, reason)
	e := &st.Events[len(st.Events)-1]
	e.RequestID = r.ID
	e.TargetSHA256, _ = r.Target.key()
	e.Outcome = outcome
}

func supersede(st *State, w *Work) {
	if old := st.Requests[w.RequestID]; old != nil && old.State == "pending" {
		old.State = "superseded"
		gateEvent(st, old, "controller", "gate_superseded", "superseded", "candidate replaced")
	}
	w.RequestID = ""
}

// issueGate consumes only a target derived from a trusted verification result.
func (c *Controller) issueGate(st *State, w *Work, t *GateTarget) (bool, error) {
	key, err := t.key()
	if err != nil {
		return false, err
	}
	if prior := st.Requests[w.RequestID]; prior != nil {
		old, _ := prior.Target.key()
		if old == key {
			return false, nil
		}
		supersede(st, w)
	}
	if st.Requests == nil {
		st.Requests = make(map[string]*GateRequest)
	}
	identity := []any{st.PlanSHA256, w.ID, key, len(st.Events) + 1}
	if st.ProjectID != "" {
		identity = append(identity, st.ProjectID)
	}
	nonce, _ := fingerprint(identity)
	r := &GateRequest{ID: "gate-" + nonce[:32], WP: w.ID, Target: *t, State: "pending", Expires: c.plan.Expires, Owner: c.plan.Owner, AllowedDecisions: gateActions()}
	st.Requests[r.ID] = r
	w.RequestID = r.ID
	gateEvent(st, r, "controller", "gate_requested", "pending", "independent verification passed")
	return true, nil
}

// materialize upgrades previously verified WP-01 records once, within the same
// exclusive writer transaction as any new approval request or status change.
func (c *Controller) materialize(st *State, p *Plan, now time.Time) (bool, error) {
	changed := st.needsWrite
	for i := range c.plan.Packages {
		wp := &c.plan.Packages[i]
		w := st.Work[wp.ID]
		if w.State != "awaiting_acceptance" {
			continue
		}
		if !HumanGateRequired(&c.plan, wp.ID) {
			w.State = "verified"
			changed = true
			continue
		}
		r := st.Requests[w.RequestID]
		if r == nil {
			if p.Revoked || !now.Before(p.Expires) {
				if w.Reason != "approval authority ended" {
					w.Reason = "approval authority ended"
					changed = true
				}
				continue
			}
			target, _, err := acceptanceTarget(currentContract(wp, w), w)
			if err != nil {
				return false, err
			}
			created, err := c.issueGate(st, w, &target)
			if err != nil {
				return false, err
			}
			changed = changed || created
			r = st.Requests[w.RequestID]
		}
		if r.State == "pending" && (p.Revoked || !now.Before(r.Expires)) {
			if p.Revoked {
				r.State = "revoked"
			} else {
				r.State = "expired"
			}
			gateEvent(st, r, "controller", "gate_closed", r.State, "approval authority ended")
			changed = true
		}
	}
	return changed, nil
}

// SignedEvidenceHold is a read-time stop. Restoring the protected receipt and
// its files reopens the same request without an execution or a state transition.
const SignedEvidenceHold = "signed_evidence"
const signedEvidenceUnavailable = "signed verification evidence unavailable"

func (c *Controller) signedGateHeld(ctx context.Context, wp *Package, w *Work, r *GateRequest, p *Plan, now time.Time) bool {
	if c.IndependentVerifierKey == "" || r == nil || p.Revoked || !now.Before(p.Expires) ||
		!now.Before(r.Expires) || !slices.Contains(p.Operations, "decide") || !r.MatchesCurrentWork(wp, w) {
		return false
	}
	// The revision view already checked this same terminal candidate locally.
	if rev := w.PlanRevision; rev != nil && rev.ApprovedAt != nil {
		if rev.Status == "resumed" {
			return false
		}
		if rev.Status == "blocked" && rev.Reason == revisedEvidenceUnavailable {
			return true
		}
	}
	contract, _, req, ok := CurrentVerification(wp, w)
	return !ok || c.CheckEvidence == nil || c.CheckEvidence(ctx, contract, req, r.Target.ManifestSHA256) != nil
}

func (c *Controller) projected(ctx context.Context, st *State, p *Plan, actor string, now time.Time) (*State, error) {
	visible := map[string]*Work{}
	requests := map[string]*GateRequest{}
	events := []Event{}
	forecasts := []GateForecast{}
	grantActive := !p.Revoked && now.Before(p.Expires)
	owner := strings.EqualFold(actor, p.Owner)
	agent, agentKey := c.recoveryAgentIdentity()
	for i := range p.Packages {
		wp := &p.Packages[i]
		if !p.actorAllowed(actor, wp.ID, "view", now) {
			continue
		}
		work := *st.Work[wp.ID]
		work.PlanRevision = c.projectRevision(ctx, st, &work, p, actor, now)
		work.StopID = recoveryStopID(st, &work, wp, p, now)
		recovery := work.RecoveryRequest
		currentRecovery := recovery != nil && work.StopID != "" && recovery.StopID == work.StopID
		if work.State == "awaiting_proposal" && (!currentRecovery || !recovery.Pending() && recovery.Status != "proposal") {
			work.StopID = ""
			if !grantActive {
				work.State, work.BlockedKind, work.Reason = "blocked", "preflight", revisionAuthorityEnded
			} else {
				work.Reason = ""
			}
		}
		if work.StopID != "" && grantActive {
			if currentRecovery && recovery.Status != "undelivered" {
				work.CanRequestRecovery = owner
			} else {
				available := agent != "" && (!currentRecovery || recovery.Agent == "" ||
					(recovery.Agent == agent && recovery.AgentKey == agentKey))
				work.CanRequestRecovery, work.RecoverySetupRequired = owner && available, !available
			}
		}
		work.Publications = publicationView(work.Publications, p.Owner)
		if work.State == "blocked" {
			work.Recovery = &RecoveryAssignment{Owner: p.Owner, TargetOS: currentContract(wp, &work).TargetOS}
		}
		held := c.signedGateHeld(ctx, wp, &work, st.Requests[work.RequestID], p, now)
		if held {
			work.State, work.BlockedKind, work.Reason = "blocked", SignedEvidenceHold, signedEvidenceUnavailable
			work.CanRequestRecovery, work.RecoverySetupRequired = false, false
			if work.PlanRevision != nil && work.PlanRevision.ApprovedAt != nil {
				work.PlanRevision.Status, work.PlanRevision.Reason = "blocked", signedEvidenceUnavailable
			}
		}
		visible[wp.ID] = &work
		if !HumanGateRequired(p, wp.ID) {
			continue
		}
		forecast := GateForecast{WP: wp.ID, Owner: p.Owner, Condition: "independent verification passes for the current candidate",
			Expires: p.Expires, Operations: slices.Clone(p.Operations), RemainingUnits: c.available(st), Active: !held && !p.Revoked && now.Before(p.Expires) && slices.Contains(p.Operations, "decide"),
			RequestID: st.Work[wp.ID].RequestID, Delegates: []string{}}
		for _, d := range p.Delegates {
			if d.WP == wp.ID && p.actorAllowed(d.Actor, wp.ID, "decide", now) && !slices.Contains(forecast.Delegates, d.Actor) {
				forecast.Delegates = append(forecast.Delegates, d.Actor)
			}
		}
		forecasts = append(forecasts, forecast)
	}
	if len(visible) == 0 {
		return nil, ErrForbidden
	}
	for k, r := range st.Requests {
		if visible[r.WP] != nil {
			record := *r
			if !r.MatchesCurrentWork(c.spec(r.WP), visible[r.WP]) || p.Revoked || !now.Before(r.Expires) ||
				!now.Before(p.Expires) || !slices.Contains(p.Operations, "decide") || !p.actorAllowed(actor, r.WP, "decide", now) {
				record.AllowedDecisions = []string{}
			}
			requests[k] = &record
		}
	}
	for i := range st.Events {
		e := &st.Events[i]
		if visible[e.WP] != nil || strings.EqualFold(actor, p.Owner) {
			events = append(events, *e)
		}
	}
	projected := *st
	projected.Work = visible
	projected.Requests = requests
	projected.Events = events
	projected.GatePlan = forecasts
	if !strings.EqualFold(actor, p.Owner) {
		projected.Operations = map[string]Operation{}
	}
	return &projected, nil
}

// MatchesCurrentWork reports whether a pending decision still targets this
// work package's verified candidate under its current contract.
func (r *GateRequest) MatchesCurrentWork(spec *Package, work *Work) bool {
	if r == nil || spec == nil || work == nil || work.ContractIndex == nil || r.WP != spec.ID || work.ID != spec.ID {
		return false
	}
	if r.State != "pending" || r.Decision != nil || work.State != "awaiting_acceptance" || work.RequestID != r.ID {
		return false
	}
	current, _, err := acceptanceTarget(currentContract(spec, work), work)
	if err != nil {
		return false
	}
	targetKey, targetErr := r.Target.key()
	currentKey, currentErr := current.key()
	return targetErr == nil && currentErr == nil && currentKey == targetKey
}

func (c *Controller) View(ctx context.Context, actor string) (*State, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := c.currentGrant()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	// Reject anonymous/unauthorized reads before migrating any legacy records.
	canView := false
	for i := range p.Packages {
		if p.actorAllowed(actor, p.Packages[i].ID, "view", now) {
			canView = true
			break
		}
	}
	if !canView {
		return nil, ErrForbidden
	}
	lock, err := lockWriter(filepath.Join(c.dir, "writer.lock"))
	if err != nil {
		if errors.Is(err, ErrBusy) {
			st, e := c.snapshot()
			if e != nil {
				return nil, e
			}
			return c.projected(ctx, st, &p, actor, now)
		}
		return nil, err
	}
	defer lock.Close()
	st, err := c.snapshot()
	if err != nil {
		return nil, err
	}
	changed, err := c.materialize(st, &p, now)
	if err != nil {
		return nil, err
	}
	// A saved approval authorizes preparation even if it predates this format.
	// Materialize the intent under the writer; only the background driver delivers it.
	for id, w := range st.Work {
		r := w.RecoveryRequest
		if r.PreparationPending() && r.Preparation == nil && p.actorAllowed(actor, id, "view", now) {
			c.restorePreparation(st, r, c.preparationTarget(st, w, r, &p, now))
			changed = true
		}
	}
	if changed {
		if err := c.save(st); err != nil {
			return nil, err
		}
	}
	return c.projected(ctx, st, &p, actor, now)
}

// EvidenceHistory checks that each decision about an archived manifest still
// has its matching audit event and that no event has lost its decision.
func (st *State) EvidenceHistory(wp string, result *verify.Result) ([]Event, error) {
	m := result.Manifest
	seen := map[string]bool{}
	var history []Event
	for i := range st.Events {
		e := &st.Events[i]
		if e.Action != "gate_decided" || e.ManifestSHA256 != result.ManifestSHA256 || e.WP != wp {
			continue
		}
		r := st.Requests[e.RequestID]
		if r == nil || r.Decision == nil || seen[r.ID] || r.WP != wp || r.Target.CandidateSHA != m.Commit || r.Target.ManifestSHA256 != result.ManifestSHA256 || r.Target.ContractSHA256 != m.ContractSHA256 || e.CandidateSHA != m.Commit ||
			r.Decision.Actor != e.Actor || r.Decision.Action != e.Decision || r.Decision.Reason != e.Reason || r.State != e.Outcome {
			return nil, ErrConflict
		}
		key, err := r.Target.key()
		if err != nil || key != e.TargetSHA256 {
			return nil, ErrConflict
		}
		seen[r.ID] = true
		history = append(history, *e)
	}
	for _, r := range st.Requests {
		if r.WP == wp && r.Target.ManifestSHA256 == result.ManifestSHA256 && r.Decision != nil && !seen[r.ID] {
			return nil, ErrConflict
		}
	}
	return history, nil
}
