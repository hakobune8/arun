package rdad

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

type BuildFunc func(context.Context, native.Request) (string, error)
type VerifyFunc func(context.Context, verify.Contract, verify.Request) (verify.Result, error)

type Controller struct {
	dir       string
	plan      Plan
	planSHA   string
	build     BuildFunc
	verify    VerifyFunc
	hostOS    string
	supported func() bool
	// CurrentPlan reads the operator-owned grant before each side effect. Set it
	// when the owner can revoke or replace the grant while the process is running.
	CurrentPlan func() (Plan, error)
	// CheckEvidence reopens the protected manifest and its artifacts. A
	// dependent dispatch requires the originals to remain verifiable.
	CheckEvidence func(context.Context, verify.Contract, verify.Request, string) error
}

// Open pins a private copy of the approved plan. Creation of a phase and
// reservations is deferred until the owner invokes Start.
func Open(dir string, plan Plan, build BuildFunc, verifyFn VerifyFunc) (*Controller, error) {
	if !filepath.IsAbs(dir) || build == nil || verifyFn == nil {
		return nil, fmt.Errorf("%w: missing absolute store path or trusted adapters", ErrInvalid)
	}
	if err := validatePlan(plan); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	var pinned Plan
	if err = json.Unmarshal(encoded, &pinned); err != nil {
		return nil, err
	}
	sha, err := planHash(pinned)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, fmt.Errorf("%w: RDAD store must be a private directory", ErrInvalid)
	}
	return &Controller{dir: dir, plan: pinned, planSHA: sha, build: build, verify: verifyFn, hostOS: runtime.GOOS, supported: sync.OnceValue(native.Supported)}, nil
}

// Snapshot only observes a committed transaction. A worker can be executing.
func (c *Controller) Snapshot() (*State, error) { return c.snapshot() }

func (c *Controller) Start(ctx context.Context, key string) (*State, error) {
	return c.operate(ctx, "start", key, "")
}

func (c *Controller) Revise(ctx context.Context, key, wp string) (*State, error) {
	return c.operate(ctx, "revise", key, wp)
}

func (c *Controller) Retry(ctx context.Context, key, wp string) (*State, error) {
	return c.operate(ctx, "retry", key, wp)
}

// Pump resumes saved intents and schedules eligible work. An unopened phase
// stays unopened after server restart.
func (c *Controller) Pump(ctx context.Context) (*State, error) {
	return c.operate(ctx, "pump", "", "")
}

func (c *Controller) attemptID(wp string, number int) string {
	sha, _ := fingerprint([]any{c.planSHA, wp, number})
	return "exec-" + sha[:32]
}

func (c *Controller) operate(ctx context.Context, action, key, wpID string) (*State, error) {
	if action != "pump" && !identifier.MatchString(key) {
		return nil, fmt.Errorf("%w: invalid operation key", ErrInvalid)
	}
	if (action == "retry" || action == "revise") && !identifier.MatchString(wpID) {
		return nil, fmt.Errorf("%w: invalid package", ErrInvalid)
	}
	lock, err := lockWriter(filepath.Join(c.dir, "writer.lock"))
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	st, err := c.snapshot()
	if errors.Is(err, ErrNotStarted) && action == "start" {
		st = c.newState()
	} else if err != nil {
		return nil, err
	}
	p, err := c.currentGrant()
	if err != nil {
		return nil, err
	}
	changed, err := c.materialize(st, p, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if action != "pump" {
		spec, _ := fingerprint([]string{c.planSHA, action, wpID})
		if existing, ok := st.Operations[key]; ok {
			if existing.SpecSHA256 != spec {
				return nil, fmt.Errorf("%w: operation key already names different work", ErrConflict)
			}
		} else {
			handle := st.Goal + "/" + st.Phase
			if action == "retry" || action == "revise" {
				work := st.Work[wpID]
				if work == nil {
					return nil, fmt.Errorf("%w: unknown WP", ErrInvalid)
				}
				if action == "retry" && work.State != "failed" {
					return nil, fmt.Errorf("%w: retry requires a failed verification window", ErrConflict)
				}
				if action == "revise" {
					if work.State != "awaiting_acceptance" && work.State != "accepted" && work.State != "changes_requested" && work.State != "verified" {
						return nil, fmt.Errorf("%w: revision requires a verified candidate", ErrConflict)
					}
					if why := c.authority("revise", "build", "verify"); why != "" {
						return nil, fmt.Errorf("%w: %s", ErrForbidden, why)
					}
				}
				specWP := c.spec(wpID)
				if len(work.Attempts) >= len(specWP.Attempts) {
					return nil, fmt.Errorf("%w: no further approved revision", ErrConflict)
				}
				handle = c.attemptID(wpID, len(work.Attempts)+1)
				if action == "revise" {
					supersede(st, work)
				}
				work.NextOperation = action
				work.State = "pending"
				work.Reason = ""
			}
			st.Operations[key] = Operation{SpecSHA256: spec, Handle: handle}
			st.event(c.plan.Owner, wpID, action, key)
			changed = true
		}
	}
	return c.run(ctx, st, changed)
}

func (c *Controller) spec(id string) *Package {
	for i := range c.plan.Packages {
		if c.plan.Packages[i].ID == id {
			return &c.plan.Packages[i]
		}
	}
	return nil
}

func (c *Controller) authority(operations ...string) string {
	p := c.plan
	if c.CurrentPlan != nil {
		observed, err := c.CurrentPlan()
		if err != nil {
			return "current grant unavailable"
		}
		sha, err := planHash(observed)
		if err != nil || sha != c.planSHA {
			return "approved plan has changed"
		}
		p = observed
	}
	if p.Revoked {
		return "grant revoked"
	}
	if !time.Now().Before(p.Expires) {
		return "grant expired"
	}
	for _, op := range operations {
		if !slices.Contains(p.Operations, op) {
			return "grant does not permit " + op
		}
	}
	return ""
}

func (c *Controller) preflight(wp Package, work *Work, n int, operation string) string {
	ops := []string{"build", "verify"}
	if n > 0 {
		if operation == "" {
			operation = "retry"
		}
		ops = append(ops, operation)
	}
	if why := c.authority(ops...); why != "" {
		return why
	}
	if !c.supported() {
		return "isolated Native worker unavailable on " + c.hostOS
	}
	if targetOS := currentContract(wp, work).TargetOS; targetOS != c.hostOS {
		return "no worker for required OS " + targetOS
	}
	for _, cap := range wp.Capabilities {
		switch cap {
		case "native", "isolated", "filesystem", "os:" + c.hostOS:
		default:
			return "missing capability " + cap
		}
	}
	return ""
}

func (c *Controller) available(st *State) int64 {
	left := c.plan.Budget
	for _, wp := range st.Work {
		for _, a := range wp.Attempts {
			units := a.Reserved
			if a.Spent != nil {
				units = *a.Spent
			}
			if units > left {
				return -1
			}
			left -= units
		}
	}
	return left
}

func (c *Controller) dependenciesPassed(wp Package, st *State) bool {
	for _, id := range wp.DependsOn {
		s := st.Work[id].State
		if s != "accepted" && (HumanGateRequired(c.plan, id) || (s != "verified" && s != "awaiting_acceptance")) {
			return false
		}
	}
	return true
}

// dependencyEvidence checks each ancestor once, including when the current
// package was reserved before a crash. Work.State is only a scheduler hint.
func (c *Controller) dependencyEvidence(ctx context.Context, wp Package, st *State) string {
	pending := append([]string(nil), wp.DependsOn...)
	seen := make(map[string]bool)
	for len(pending) > 0 {
		id := pending[0]
		pending = pending[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		source := st.Work[id]
		approved := c.spec(id)
		if approved == nil || source == nil || (source.State != "accepted" && (HumanGateRequired(c.plan, id) || (source.State != "verified" && source.State != "awaiting_acceptance"))) ||
			len(source.Attempts) == 0 || c.CheckEvidence == nil {
			return "required verification evidence unavailable for " + id
		}
		a := source.Attempts[len(source.Attempts)-1]
		contract := currentContract(*approved, source)
		obs, req := currentObservation(&a)
		if obs == nil || req.Commit != a.CandidateSHA || req.ExecutionID != a.ID || obs.Status != "Pass" || !completeReceipt(contract, req, *obs) ||
			c.CheckEvidence(ctx, contract, req, obs.ManifestSHA256) != nil {
			return "required verification evidence unavailable for " + id
		}
		pending = append(pending, approved.DependsOn...)
	}
	return ""
}

func block(st *State, w *Work, reason string) {
	if w.State == "blocked" && w.Reason == reason {
		return
	}
	w.State, w.Reason = "blocked", reason
	st.event("controller", w.ID, "blocked", reason)
}

func (c *Controller) run(ctx context.Context, st *State, dirty bool) (*State, error) {
	for {
		var selected *Package
		// Recover an already dispatched attempt before starting any further work.
		for i := range c.plan.Packages {
			candidate := &c.plan.Packages[i]
			status := st.Work[candidate.ID].State
			if status == "building" || status == "verifying" {
				selected = candidate
				break
			}
		}
		if selected == nil {
			for i := range c.plan.Packages {
				candidate := &c.plan.Packages[i]
				if st.Work[candidate.ID].State == "pending" && c.dependenciesPassed(*candidate, st) {
					selected = candidate
					break
				}
			}
		}
		if selected == nil || ctx.Err() != nil {
			if dirty {
				if err := c.save(st); err != nil {
					return nil, err
				}
			}
			return st, ctx.Err()
		}
		w := st.Work[selected.ID]
		if w.State == "pending" {
			n := len(w.Attempts)
			why := c.preflight(*selected, w, n, w.NextOperation)
			if why == "" {
				why = c.dependencyEvidence(ctx, *selected, st)
			}
			if why == "" && (n >= len(selected.Attempts) || selected.Attempts[n].Units > c.available(st)) {
				why = "approved revision or reservation budget unavailable"
			}
			if why != "" {
				block(st, w, why)
				dirty = true
				continue
			}
			a := Attempt{Operation: w.NextOperation, ID: c.attemptID(w.ID, n+1), Number: n + 1, Generation: n + 1, State: "building", BaseSHA: selected.BaseSHA, Reserved: selected.Attempts[n].Units}
			if n > 0 {
				a.BaseSHA = w.Attempts[n-1].CandidateSHA
			}
			w.Attempts = append(w.Attempts, a)
			w.NextOperation = ""
			w.State = "building"
			w.Reason = ""
			st.event("controller", w.ID, "reserve_and_dispatch", a.ID)
			dirty = true
		}
		if dirty {
			if err := c.save(st); err != nil {
				return nil, err
			}
			dirty = false
		}
		if err := c.advance(ctx, st, *selected, w); err != nil {
			return nil, err
		}
	}
}

func (c *Controller) advance(ctx context.Context, st *State, wp Package, w *Work) error {
	a := &w.Attempts[len(w.Attempts)-1]
	if why := c.preflight(wp, w, a.Number-1, a.Operation); why != "" {
		a.State = "blocked"
		block(st, w, why)
		return c.save(st)
	}
	if w.State == "building" {
		if why := c.dependencyEvidence(ctx, wp, st); why != "" {
			a.State = "blocked"
			block(st, w, why)
			return c.save(st)
		}
		req := native.Request{BaseSHA: a.BaseSHA, ExecutionID: a.ID, Attempt: a.Number, Edits: wp.Attempts[a.Number-1].Edits}
		sha, err := c.build(ctx, req)
		if err != nil || !gitSHA.MatchString(sha) {
			// The adapter could have completed after a lost response. Retain
			// this reservation for reconciliation; further attempts cannot spend it.
			reason := "Native result unknown; reservation retained"
			if errors.Is(err, native.ErrIsolation) {
				reason = "Native isolation could not be confirmed; reservation retained"
			}
			a.State = "indeterminate"
			block(st, w, reason)
			return c.save(st)
		}
		a.CandidateSHA = sha
		actual := a.Reserved // fixed-price local fixture units, zero external inference
		a.Spent = &actual
		a.State, w.State = "verifying", "verifying"
		st.event("native", w.ID, "candidate_and_settle", a.ID)
		return c.save(st)
	}
	req := verify.Request{Commit: a.CandidateSHA, ExecutionID: a.ID, AttemptID: a.ID, Retry: a.Number > 1}
	contract := currentContract(wp, w)
	result, err := c.verify(ctx, contract, req)
	a.Verification = &result
	if err != nil {
		block(st, w, "verification evidence unavailable")
	} else if why := c.authority("verify"); why != "" {
		block(st, w, why)
	} else {
		switch result.Status {
		case "Pass", "Fail":
			if !completeReceipt(contract, req, result) {
				block(st, w, "verification receipt does not match the candidate or contract")
			} else if result.Status == "Pass" {
				w.State = "awaiting_acceptance"
				w.Reason = ""
				st.event("verifier", w.ID, "verified", result.ManifestSHA256)
				if HumanGateRequired(c.plan, w.ID) {
					target, _, e := acceptanceTarget(contract, w)
					if e != nil {
						return e
					}
					if _, e = c.issueGate(st, w, target); e != nil {
						return e
					}
				} else {
					w.State = "verified"
				}
			} else {
				w.State = "failed"
				w.Reason = result.Reason
				st.event("verifier", w.ID, "failed", result.ManifestSHA256)
			}
		default:
			reason := strings.TrimSpace(result.Reason)
			if reason == "" {
				reason = "verification blocked"
			}
			block(st, w, reason)
		}
	}
	a.State = w.State
	return c.save(st)
}

func completeReceipt(approved verify.Contract, req verify.Request, result verify.Result) bool {
	m := result.Manifest
	contractSHA, err := verify.ContractDigest(approved)
	manifestSHA, hashErr := fingerprint(m)
	if hashErr != nil || manifestSHA != result.ManifestSHA256 || m.Verifier == "" || m.ObservedAt.IsZero() ||
		(result.Status == "Pass" && m.ExitCode != 0) || (result.Status == "Fail" && m.ExitCode != 1) ||
		err != nil || !sha256Text.MatchString(result.ManifestSHA256) || m.ContractSHA256 != contractSHA ||
		m.ContractVersion != approved.Version || m.Commit != req.Commit || m.ExecutionID != req.ExecutionID ||
		m.AttemptID != req.AttemptID || m.Retry != req.Retry || m.Status != result.Status ||
		m.TargetOS != approved.TargetOS || m.ActualOS != m.TargetOS || len(m.Conditions) != len(approved.Conditions) {
		return false
	}
	expected := make(map[string]verify.Condition, len(approved.Conditions))
	for _, cond := range approved.Conditions {
		expected[cond.ID] = cond
	}
	failed := false
	for _, item := range m.Conditions {
		cond, ok := expected[item.ID]
		if !ok || item.Path != cond.Path || item.ExpectedSHA256 != cond.SHA256 {
			return false
		}
		delete(expected, item.ID)
		if item.Status == "Pass" {
			if !sha256Text.MatchString(item.ArtifactSHA256) || item.ArtifactSHA256 != cond.SHA256 {
				return false
			}
		} else if item.Status == "Fail" {
			failed = true
		} else {
			return false
		}
	}
	return len(expected) == 0 && ((result.Status == "Pass" && !failed) || (result.Status == "Fail" && failed))
}
