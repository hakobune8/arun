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
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

type BuildFunc func(context.Context, native.Request) (string, error)
type VerifyFunc func(context.Context, verify.Contract, verify.Request) (verify.Result, error)

// ExecutionAdapter dispatches to a worker named by the approved package.
type ExecutionAdapter interface {
	Check(Package, verify.Contract) error
	Start(context.Context, Dispatch) error
	Observe(context.Context, string, Attempt) (WorkerObservation, error)
}

// Dispatch is the stable input of one execution. An adapter must accept a
// duplicate only when both the execution ID and the complete input agree.
type Dispatch struct {
	Protocol       int            `json:"protocol"`
	Engine         string         `json:"engine"`
	TargetOS       string         `json:"targetOS"`
	Meter          string         `json:"meter,omitempty"`
	Goal           string         `json:"goal"`
	Phase          string         `json:"phase"`
	WP             string         `json:"wp"`
	PlanSHA256     string         `json:"planSHA256"`
	ContractSHA256 string         `json:"contractSHA256"`
	Generation     int            `json:"generation"`
	Reserved       int64          `json:"reserved"`
	Expires        time.Time      `json:"expires"`
	Capabilities   []string       `json:"capabilities"`
	Request        native.Request `json:"request"`
}

// packageEngine preserves the local Native default used by existing plans.
func packageEngine(wp *Package) (string, error) {
	engine := ""
	for _, capability := range wp.Capabilities {
		if !strings.HasPrefix(capability, "engine:") {
			continue
		}
		name := strings.TrimPrefix(capability, "engine:")
		if name == "" || engine != "" {
			return "", errors.New("package requires exactly one execution engine")
		}
		engine = name
	}
	if engine == "" {
		engine = "native"
	}
	return engine, nil
}

// namedWorker selects an external worker only when the package names its identity.
// Unpinned Native packages retain their local execution and recovery protocol.
func namedWorker(wp *Package, engine string) bool {
	if engine != "native" {
		return true
	}
	for _, cap := range wp.Capabilities {
		if strings.HasPrefix(cap, "worker:") {
			return true
		}
	}
	return false
}

// ErrVerifierPending leaves the built candidate available for redelivery.
var ErrVerifierPending = errors.New("waiting for independent verification")

type Controller struct {
	shared *sharedPhase
	// ProjectID binds a registered project's HTTP and recovery controller to
	// its durable phase. Single-grant installations leave this empty.
	ProjectID string
	// NativeProjectCurrent checks the live registration before Native assignment.
	NativeProjectCurrent func() bool
	// EvidenceGeneration binds archive-enabled execution IDs to their registered project generation.
	EvidenceGeneration  int64
	RecoveryAgent       RecoveryAgent
	RevisionEnvironment func(projectID, wp, fromEngine, draftDigest, targetEnvironment string) (*RevisionEnvironment, error)
	// ReadVerification inspects a previous operation without starting one.
	ReadVerification       VerifyFunc
	IndependentVerifierKey string
	IndependentVerifierOS  string
	Adapters               map[string]ExecutionAdapter
	WakeEvidence           func(verify.Contract, verify.Request) (string, error)
	Proposals              *ProposalStore
	// Reconcile observes a saved execution without starting it. Only a proven
	// absence permits redispatch; uncertainty retains both the lease and budget.
	Reconcile func(context.Context, string, Attempt) (WorkerObservation, error)
	Publisher PublicationBroker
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
func Open(dir string, plan *Plan, build BuildFunc, verifyFn VerifyFunc) (*Controller, error) {
	if plan == nil || !filepath.IsAbs(dir) || build == nil || verifyFn == nil {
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
	if err := json.Unmarshal(encoded, &pinned); err != nil {
		return nil, err
	}
	sha, err := planHash(&pinned)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !protectedfs.Private(dir, info) {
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

func (c *Controller) attemptID(version, wp string, number int) string {
	if version == "" {
		version = c.planSHA
	}
	identity := []any{version, wp, number}
	if c.EvidenceGeneration > 0 {
		identity = []any{"evidence/v1", c.ProjectID, c.EvidenceGeneration, version, wp, number}
	}
	sha, _ := fingerprint(identity)
	return "exec-" + sha[:32]
}

func (c *Controller) operate(ctx context.Context, action, key, wpID string) (*State, error) {
	if action != "pump" && !identifier.MatchString(key) {
		return nil, fmt.Errorf("%w: invalid operation key", ErrInvalid)
	}
	if (action == "retry" || action == "revise") && !identifier.MatchString(wpID) {
		return nil, fmt.Errorf("%w: invalid package", ErrInvalid)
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
	if errors.Is(err, ErrNotStarted) && action == "start" {
		st = c.newState()
	} else if err != nil {
		return nil, err
	}
	if action == "pump" {
		if c.authority() != "" {
			return c.observeOnlyLocked(ctx, st)
		}
		if err := c.reconcilePublicationsLocked(ctx, st, tx.f); err != nil {
			return nil, err
		}
	}
	p, err := c.currentGrant()
	if err != nil {
		return nil, err
	}
	changed, err := c.materialize(st, &p, time.Now().UTC())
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
				if nextRevision(work) >= len(specWP.Attempts) {
					return nil, fmt.Errorf("%w: no further approved revision", ErrConflict)
				}
				handle = c.attemptID(st.ActivePlanSHA256, wpID, len(work.Attempts)+1)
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
	// In shared mode persist admission before attempting a capacity-limited
	// assignment. A successor can drive pending work with the original ID.
	if c.shared != nil && changed {
		if err := c.save(st); err != nil {
			return nil, err
		}
		changed = false
	}
	return c.run(ctx, st, changed, tx)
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
		sha, err := planHash(&observed)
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

func (c *Controller) preflight(wp *Package, work *Work, n int, operation string) string {
	if r := work.PlanRevision; r != nil {
		if !r.matchesDestination(c.destination(r)) {
			return revisionEnvironmentMissing
		}
		wp = r.packageSpec(c.spec(work.ID))
	}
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
	targetOS := currentContract(wp, work).TargetOS
	engine, err := packageEngine(wp)
	if err != nil {
		return err.Error()
	}
	if engine == "native" {
		if why := nativeTarget(wp, targetOS); why != "" {
			return why
		}
		if c.nativeProjectChanged(engine) {
			return nativeGenerationChanged
		}
	}
	independent := c.IndependentVerifierKey != "" && targetOS == c.IndependentVerifierOS
	acceptedPin := "verifier:" + c.IndependentVerifierKey
	pinCount := 0
	for _, cap := range wp.Capabilities {
		if strings.HasPrefix(cap, "verifier:") {
			if !independent || cap != acceptedPin {
				return "independent verifier pin mismatch"
			}
			pinCount++
		}
	}
	if c.IndependentVerifierKey != "" && pinCount != 1 {
		return "independent verifier not pinned for target OS"
	}
	if namedWorker(wp, engine) {
		adapter := c.Adapters[engine]
		if adapter == nil {
			return "execution adapter unavailable: " + engine
		}
		if err := adapter.Check(*wp, currentContract(wp, work)); err != nil {
			return err.Error()
		}
		return c.authority(ops...)
	}
	if !c.supported() {
		return "isolated Native worker unavailable on " + c.hostOS
	}
	if targetOS != c.hostOS && (!independent || !slices.Contains(wp.Capabilities, "build-os:"+c.hostOS)) {
		return "no worker for required OS " + targetOS
	}
	for _, cap := range wp.Capabilities {
		switch cap {
		case "native", "engine:native", "isolated", "filesystem", "os:" + c.hostOS:
		case acceptedPin, "build-os:" + c.hostOS:
			if !independent {
				return "independent verifier required for " + cap
			}
		default:
			return "missing capability " + cap
		}
	}
	return c.authority(ops...)
}

func (c *Controller) available(st *State) int64 { return c.ledger(st).Remaining }

func (c *Controller) dependenciesPassed(wp *Package, st *State) bool {
	for _, id := range wp.DependsOn {
		s := st.Work[id].State
		if s != "accepted" && (HumanGateRequired(&c.plan, id) || (s != "verified" && s != "awaiting_acceptance")) {
			return false
		}
	}
	return true
}

// dependencyEvidence checks each ancestor once, including when the current
// package was reserved before a crash. Work.State is only a scheduler hint.
func (c *Controller) dependencyEvidence(ctx context.Context, wp *Package, st *State) string {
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
		if approved == nil || source == nil || (source.State != "accepted" && (HumanGateRequired(&c.plan, id) || (source.State != "verified" && source.State != "awaiting_acceptance"))) ||
			len(source.Attempts) == 0 || c.CheckEvidence == nil {
			return "required verification evidence unavailable for " + id
		}
		a := source.Attempts[len(source.Attempts)-1]
		contract := currentContract(approved, source)
		obs, req := currentObservation(&a)
		if obs == nil || req.Commit != a.CandidateSHA || req.ExecutionID != a.ID || obs.Status != "Pass" || !completeReceipt(contract, req, obs) ||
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

func (c *Controller) run(ctx context.Context, st *State, dirty bool, tx *writerTxn) (*State, error) {
	recovered, err := c.observeWorkers(ctx, st, true)
	dirty = dirty || recovered
	if err != nil {
		if dirty {
			err = errors.Join(err, c.save(st))
		}
		return st, err
	}
	// Reconsider a proposal only once per pump; stalled submissions must not spin.
	probed := map[string]bool{}
	waiting := map[string]bool{}
	browserPhase := false
	for i := range c.plan.Packages {
		if c.plan.Packages[i].needsBrowser() {
			browserPhase = true
			break
		}
	}
	for {
		var selected *Package
		for i := range c.plan.Packages {
			wp := &c.plan.Packages[i]
			w := st.Work[wp.ID]
			if w.State == "reconciling" && browserPhase {
				continue // a browser holder can overlap a different, browser-free worker
			}
			if w.State == "reconciling" {
				dirty = c.holdNativePeers(st) || dirty
			}
			if w.State == "cancel_requested" || w.State == "reconciling" {
				if dirty {
					if err := c.save(st); err != nil {
						return nil, err
					}
				}
				return st, nil
			}
			if w.State == "building" && c.browserConflict(st, wp, latest(w), "builder", latest(w).ID) != "" {
				continue
			}
			if w.State == "verifying" && c.browserConflict(st, wp, latest(w), "verifier", latest(w).ID) != "" {
				continue
			}
			if w.State == "building" || w.State == "verifying" && !waiting[wp.ID] {
				selected = wp
				break
			}
		}
		if selected == nil {
			for i := range c.plan.Packages {
				wp := &c.plan.Packages[i]
				w := st.Work[wp.ID]
				// A startup pump must preserve a committed recovery until its result is applied.
				if c.waitingForRecovery(st, wp, w) {
					continue
				}
				if w.BlockedKind == "revision_intent" && c.revisionIntentReady(wp, w) {
					a := latest(w)
					w.State, w.Reason, w.BlockedKind, a.State = "building", "", "", "building"
					dirty = true
					selected = wp
					break
				}
				if w.BlockedKind == "preflight" && c.preflight(wp, w, len(w.Attempts), w.NextOperation) == "" {
					w.State, w.Reason, w.BlockedKind = "pending", "", ""
					dirty = true
				}
				if w.BlockedKind == "budget" && nextRevision(w) < len(wp.Attempts) && wp.Attempts[nextRevision(w)].Units <= c.available(st) {
					w.BlockedKind = ""
					w.State = "pending"
					w.Reason = ""
					dirty = true
				}
				if w.BlockedKind == "native_capacity" && !c.nativeBusy(st, w) {
					w.State, w.Reason, w.BlockedKind = "pending", "", ""
					dirty = true
				}
				if w.BlockedKind == "browser_seat" && c.browserConflict(st, wp, nil, "", "") == "" {
					w.State, w.Reason, w.BlockedKind = "pending", "", ""
					dirty = true
				}
				if w.BlockedKind == "publication" || w.BlockedKind == "publication_intent" {
					if hold := c.publicationHold(st, wp.ID); hold != "" {
						if hold != w.Reason {
							block(st, w, hold)
							dirty = true
						}
						continue
					}
					if w.BlockedKind == "publication_intent" {
						w.State = "building"
						w.BlockedKind = ""
						w.Reason = ""
						dirty = true
						selected = wp
						break
					}
					w.State = "pending"
					w.BlockedKind = ""
					w.Reason = ""
					dirty = true
				}
				if w.BlockedKind == "unresolved_worker" && !unresolvedOtherWorker(st, wp.ID) {
					w.BlockedKind = ""
					w.State = "pending"
					w.Reason = ""
					dirty = true
				}
				ready := w.State == "pending" || w.State == "awaiting_proposal" && !probed[wp.ID]
				if ready && c.dependenciesPassed(wp, st) && (!browserPhase || activeBrowserPhaseWork(st) < 2) {
					selected = wp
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
		if w.State == "pending" || w.State == "awaiting_proposal" {
			n := len(w.Attempts)
			ri := nextRevision(w)
			why := c.preflight(selected, w, n, w.NextOperation)
			if why != "" {
				w.BlockedKind = "preflight"
			}
			if why == "" {
				if hold := c.publicationHold(st, w.ID); hold != "" {
					why = hold
					w.BlockedKind = "publication"
				}
			}
			if why == "" {
				why = c.dependencyEvidence(ctx, selected, st)
			}
			if why == "" && ri >= len(selected.Attempts) {
				why = "approved revision unavailable"
			}
			base := selected.BaseSHA
			if n > 0 {
				base = w.Attempts[n-1].CandidateSHA
			}
			proposal := ""
			if why == "" && len(selected.Attempts[ri].ProposalPaths) > 0 {
				probed[w.ID] = true
				digest, err := c.proposed(st, selected, ri, base)
				if errors.Is(err, ErrProposalPending) {
					if w.State != "awaiting_proposal" {
						w.State = "awaiting_proposal"
						w.Reason = "waiting for approved-path proposal"
						st.event("controller", w.ID, "awaiting_proposal", w.Reason)
						dirty = true
					}
					continue
				}
				if err != nil {
					why = "proposal unavailable or invalid"
				} else {
					proposal = digest
				}
			}
			if why == "" {
				if why = c.browserConflict(st, selected, nil, "", ""); why != "" {
					w.BlockedKind = "browser_seat"
				}
			}
			if why == "" && selected.Attempts[ri].Units > c.available(st) {
				why = "reservation budget unavailable"
				w.BlockedKind = "budget"
			}
			if why == "" && unresolvedOtherWorker(st, w.ID) {
				why = "another worker has not confirmed termination"
				w.BlockedKind = "unresolved_worker"
			}
			if why == "" && c.nativeBusy(st, w) {
				why = nativeCapacityWait
				w.BlockedKind = "native_capacity"
			}
			if why != "" {
				block(st, w, why)
				dirty = true
				continue
			}
			a := Attempt{PlanSHA256: st.ActivePlanSHA256, Operation: w.NextOperation, ID: c.attemptID(st.ActivePlanSHA256, w.ID, n+1), Number: n + 1, Generation: n + 1, Revision: ri + 1, State: "building", BaseSHA: base, Reserved: selected.Attempts[ri].Units, ProposalSHA256: proposal}
			acquireBrowser(st, selected, &a, "builder", a.ID)
			w.Attempts = append(w.Attempts, a)
			w.NextOperation = ""
			w.State = "building"
			w.Reason = ""
			w.BlockedKind = ""
			st.event("controller", w.ID, "reserve_and_dispatch", a.ID)
			dirty = true
		}
		if dirty {
			if err := c.save(st); err != nil {
				return nil, err
			}
			dirty = false
		}
		if err := c.advance(ctx, st, selected, w, tx); err != nil {
			if errors.Is(err, ErrVerifierPending) {
				waiting[selected.ID] = true
				continue
			}
			return nil, err
		}
	}
}

func (c *Controller) dispatchSpec(engine string, wp *Package, w *Work, a *Attempt, req native.Request) (Dispatch, error) {
	approved := currentContract(wp, w)
	contractSHA, err := verify.ContractDigest(approved)
	if err != nil {
		return Dispatch{}, err
	}
	return Dispatch{
		Protocol: 1, Engine: engine, TargetOS: approved.TargetOS, Meter: wp.Attempts[a.revisionIndex()].Meter,
		Goal: c.plan.Goal, Phase: c.plan.Phase, WP: wp.ID, PlanSHA256: c.attemptPlanSHA(a), ContractSHA256: contractSHA,
		Generation: a.Generation, Reserved: a.Reserved, Expires: c.plan.Expires, Capabilities: wp.Capabilities, Request: req,
	}, nil
}

// WithDispatchFence serializes a registered-worker side effect with cancellation and recovery.
func (c *Controller) WithDispatchFence(ctx context.Context, job Dispatch, fn func() error) error { //nolint:gocritic // Receivers bind this value-typed dispatch callback.
	if fn == nil {
		return ErrInvalid
	}
	lock, err := c.gateWriter(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := c.CheckDispatch(ctx, job); err != nil {
		return err
	}
	return fn()
}

// CheckDispatch rechecks the queued execution against the current grant and saved reservation.
func (c *Controller) CheckDispatch(ctx context.Context, job Dispatch) error { //nolint:gocritic // Receivers bind this value-typed dispatch callback.
	if err := ctx.Err(); err != nil {
		return err
	}
	if why := c.authority("build", "verify"); why != "" {
		return fmt.Errorf("%w: %s", ErrForbidden, why)
	}
	state, err := c.Snapshot()
	if err != nil {
		return err
	}
	wp, w := c.spec(job.WP), state.Work[job.WP]
	if wp == nil || w == nil || len(w.Attempts) == 0 || w.State != "building" && w.State != "reconciling" {
		return fmt.Errorf("%w: no pending worker lease", ErrConflict)
	}
	wp = w.PlanRevision.packageSpec(wp)
	a := latest(w)
	if a.Terminated || a.ID != job.Request.ExecutionID || a.Generation != job.Generation {
		return fmt.Errorf("%w: execution lease has changed", ErrConflict)
	}
	if wp.needsBrowser() && (a.BrowserLease == nil || a.BrowserLease.Role != "builder" || a.BrowserLease.Operation != a.ID || c.browserConflict(state, wp, a, "builder", a.ID) != "") {
		return fmt.Errorf("%w: browser seat unavailable for execution", ErrConflict)
	}
	engine, err := packageEngine(wp)
	if err != nil {
		return err
	}
	if engine != job.Engine || !namedWorker(wp, engine) || c.Adapters[engine] == nil {
		return fmt.Errorf("%w: adapter binding has changed", ErrConflict)
	}
	if registered, ok := c.Adapters[engine].(interface{ CheckProcessFence(string) error }); ok {
		if err := registered.CheckProcessFence(a.ID); err != nil {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
	}
	edits, err := c.editsFor(wp, a)
	if err != nil {
		return err
	}
	expected, err := c.dispatchSpec(engine, wp, w, a, native.Request{BaseSHA: a.BaseSHA, ExecutionID: a.ID, Attempt: a.Number, Edits: edits})
	if err != nil {
		return err
	}
	want, err := fingerprint(expected)
	if err != nil {
		return err
	}
	got, err := fingerprint(job)
	if err != nil {
		return err
	}
	if want != got {
		return fmt.Errorf("%w: queued job differs from its approved inputs", ErrConflict)
	}
	if why := c.preflight(wp, w, a.Number-1, a.Operation); why != "" {
		return fmt.Errorf("%w: %s", ErrForbidden, why)
	}
	if why := c.dependencyEvidence(ctx, wp, state); why != "" {
		return fmt.Errorf("%w: %s", ErrForbidden, why)
	}
	if c.shared != nil && engine == "native" {
		return c.checkSharedDispatch(ctx, a.ID, state.sharedRevision)
	}
	return nil
}

func (c *Controller) advance(ctx context.Context, st *State, wp *Package, w *Work, tx *writerTxn) error {
	wp = w.PlanRevision.packageSpec(wp)
	a := latest(w)
	engine, selectionErr := packageEngine(wp)
	var why string
	if selectionErr != nil {
		why = selectionErr.Error()
	} else if w.State == "verifying" && c.nativeProjectChanged(engine) {
		why = nativeGenerationChanged
	} else if w.State == "verifying" && namedWorker(wp, engine) {
		why = c.authority("verify")
	} else {
		why = c.preflight(wp, w, a.Number-1, a.Operation)
	}
	if why != "" {
		if w.PlanRevision != nil && w.State == "building" && !a.Dispatched && !a.Terminated {
			w.BlockedKind = "revision_intent"
		}
		a.State = "blocked"
		block(st, w, why)
		return c.save(st)
	}
	if w.State == "building" {
		if why := c.publicationHold(st, w.ID); why != "" {
			w.BlockedKind = "publication_intent"
			block(st, w, why)
			return c.save(st)
		}
		if why := c.dependencyEvidence(ctx, wp, st); why != "" {
			a.State = "blocked"
			block(st, w, why)
			return c.save(st)
		}
		edits, err := c.editsFor(wp, a)
		if err != nil {
			block(st, w, "approved proposal could not be restored")
			return c.save(st)
		}
		req := native.Request{BaseSHA: a.BaseSHA, ExecutionID: a.ID, Attempt: a.Number, Edits: edits}
		var sha string
		var buildErr error
		var adapter ExecutionAdapter
		var job Dispatch
		if namedWorker(wp, engine) {
			adapter = c.Adapters[engine]
			job, err = c.dispatchSpec(engine, wp, w, a, req)
			if err != nil {
				return err
			}
		}
		if c.shared != nil {
			if err := c.claimShared(ctx, a.ID, st.sharedRevision); err != nil {
				return err
			}
		}
		w, a, err = c.external(ctx, tx, st, wp.ID, a.ID, a.Generation, func(child context.Context) {
			if why := c.authority("build", "verify"); why != "" {
				buildErr = errors.New(why)
				return
			}
			if c.nativeProjectChanged(engine) {
				buildErr = ErrForbidden
				return
			}
			if adapter != nil {
				if r := w.PlanRevision; r != nil && !r.matchesDestination(c.destination(r)) {
					buildErr = ErrForbidden
					return
				}
				buildErr = adapter.Start(child, job)
				return
			}
			sha, buildErr = c.build(child, req)
		})
		if err != nil {
			return err
		}
		if a.PlanSHA256 != "" && adapter != nil && buildErr == nil {
			a.Dispatched = true
		}
		valid := buildErr == nil && gitSHA.MatchString(sha)
		if valid {
			a.ReportedSHA = sha
		}
		if c.observes(w) {
			obs, readErr := c.observeAttempt(context.WithoutCancel(ctx), w, a)
			if readErr == nil && obs.Terminal && obs.ExecutionID == a.ID && obs.Generation == a.Generation && (!valid || obs.CandidateSHA == sha) {
				if err := c.recordObservation(st, wp.ID, obs); err != nil {
					return err
				}
				return c.save(st)
			}
			if a != latest(w) || w.State == "cancel_requested" || w.State == "canceled" || a.Terminated {
				return c.save(st)
			}
			if adapter != nil && buildErr == nil && readErr == nil && !obs.Terminal && obs.ExecutionID == a.ID && obs.Generation == a.Generation {
				a.State, w.State = "reconciling", "reconciling"
				w.Reason = "waiting for " + engine + " worker result"
				w.BlockedKind = ""
				return c.save(st)
			}
			a.State = "indeterminate"
			w.BlockedKind = "unknown"
			block(st, w, "worker handle or measurement could not be reconciled; reservation retained")
			return c.save(st)
		}
		if !valid {
			if a != latest(w) || w.State == "cancel_requested" || w.State == "canceled" || a.Terminated {
				return nil
			}
			reason := "Native result unknown; reservation retained"
			if errors.Is(buildErr, native.ErrIsolation) {
				reason = "Native isolation could not be confirmed; reservation retained"
			}
			a.State = "indeterminate"
			w.BlockedKind = "unknown"
			block(st, w, reason)
			return c.save(st)
		}
		var units *int64
		if wp.Attempts[a.revisionIndex()].Meter == "" {
			actual := a.Reserved // fixed-price compatibility for the synchronous native adapter
			if a.Spent != nil {
				actual = *a.Spent
			}
			units = &actual
		}
		obs := WorkerObservation{ExecutionID: a.ID, Generation: a.Generation, Terminal: true, CandidateSHA: sha, Units: units}
		if err := c.recordObservation(st, wp.ID, obs); err != nil {
			return err
		}
		return c.save(st)
	}
	req := verify.Request{Commit: a.CandidateSHA, ExecutionID: a.ID, AttemptID: a.ID, Retry: a.Number > 1}
	contract := currentContract(wp, w)
	w, a, result, checkErr, err := c.verifyWithSeat(ctx, tx, st, wp, w, a, contract, req)
	if err != nil {
		return err
	}
	pending := errors.Is(checkErr, ErrVerifierPending)
	if !pending {
		a.Verification = &result
	}
	if latest(w) != a || w.State != "verifying" {
		return c.save(st)
	}
	if pending {
		if w.Reason != checkErr.Error() {
			w.Reason = checkErr.Error()
			if err := c.save(st); err != nil {
				return err
			}
		}
		return checkErr
	}
	if checkErr != nil {
		block(st, w, "verification evidence unavailable")
	} else if c.nativeProjectChanged(engine) {
		block(st, w, nativeGenerationChanged)
	} else if why := c.authority("verify"); why != "" {
		block(st, w, why)
	} else {
		switch result.Status {
		case "Pass", "Fail":
			if !completeReceipt(contract, req, &result) {
				block(st, w, "verification receipt does not match the candidate or contract")
			} else if result.Status == "Pass" {
				w.State = "awaiting_acceptance"
				w.Reason = ""
				st.event("verifier", w.ID, "verified", result.ManifestSHA256)
				if HumanGateRequired(&c.plan, w.ID) {
					target, _, e := acceptanceTarget(contract, w)
					if e != nil {
						return e
					}
					if _, e = c.issueGate(st, w, &target); e != nil {
						return e
					}
				} else {
					w.State = "verified"
				}
			} else {
				w.State = "failed"
				w.Reason = result.Reason
				st.event("verifier", w.ID, "failed", result.ManifestSHA256)
				enforceIteration(st, w)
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

func completeReceipt(approved verify.Contract, req verify.Request, result *verify.Result) bool {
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
		if !ok || item.Path != cond.Path || item.ExpectedSHA256 != cond.SHA256 || item.VerifierSHA256 != cond.VerifierSHA256 {
			return false
		}
		delete(expected, item.ID)
		switch item.Status {
		case "Pass":
			if !verify.MatchesPassed(cond, &item) {
				return false
			}
		case "Fail":
			failed = true
		default:
			return false
		}
	}
	return len(expected) == 0 && ((result.Status == "Pass" && !failed) || (result.Status == "Fail" && failed))
}
