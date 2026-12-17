package rdad

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

var (
	ErrNotStarted = errors.New("RDAD phase has not started")
	ErrConflict   = errors.New("RDAD operation conflicts with existing state")
	ErrInvalid    = errors.New("invalid RDAD input")
	ErrBusy       = errors.New("RDAD controller is executing another operation")
	identifier    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	gitSHA        = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Text    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// TryCatalogWriter holds the serving process's writer lease for a protected
// project registry. Keep the lock file in place across shutdown and restart.
func TryCatalogWriter(registry string) (*os.File, error) {
	path := filepath.Join(registry, "catalog.lock")
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: catalog.lock must be a regular file in the registry", ErrInvalid)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return lockWriter(path)
}

func fingerprint(value any) (string, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func planHash(plan *Plan) (string, error) {
	p := *plan
	// A revoked grant still identifies the original plan and its existing records.
	p.Revoked = false
	p.Delegates = nil // allowing or revoking a decision-maker does not change execution inputs
	return fingerprint(p)
}

// MatchesDigest reports whether the grant still binds the approved execution inputs.
func (p *Plan) MatchesDigest(digest string) bool {
	hash, err := planHash(p)
	return err == nil && hash == digest
}

// Validate checks whether this plan has the inputs needed to open a controller.
func (p *Plan) Validate() error { return validatePlan(p) }

func validatePlan(p *Plan) error {
	if !identifier.MatchString(p.Goal) || !identifier.MatchString(p.Phase) ||
		!identifier.MatchString(p.Version) || p.Owner == "" || p.Expires.IsZero() || p.Budget < 0 ||
		len(p.Packages) == 0 || len(p.Packages) > 256 {
		return fmt.Errorf("%w: goal, phase, owner, version, expiry, budget or packages", ErrInvalid)
	}
	if p.ModelScope != nil && (!rfcProjectID.MatchString(p.ModelScope.Project) || p.ModelScope.Generation < 1) {
		return fmt.Errorf("%w: invalid project generation for model presets", ErrInvalid)
	}
	known := make(map[string]bool, len(p.Packages))
	for i := range p.Packages {
		wp := &p.Packages[i]
		if !identifier.MatchString(wp.ID) || known[wp.ID] ||
			len(wp.Attempts) == 0 || len(wp.Attempts) > 32 {
			return fmt.Errorf("%w: package %q has invalid identity, base or revisions", ErrInvalid, wp.ID)
		}
		known[wp.ID] = true
		if preset := wp.ModelPreset; preset != nil && (p.ModelScope == nil ||
			!identifier.MatchString(preset.ID) || !identifier.MatchString(preset.Version) ||
			preset.LimitMicros <= 0 || preset.Route == "" || preset.Deployment == "" || !preset.Profile.Valid() ||
			preset.Profile.HarnessVersion != ProposalResponsesHarnessVersion) {
			return fmt.Errorf("%w: package %s model preset", ErrInvalid, wp.ID)
		}
		if wp.Publication != nil {
			if err := wp.Publication.Validate(); err != nil {
				return fmt.Errorf("%w: package %s publication: %v", ErrInvalid, wp.ID, err)
			}
		}
		if _, err := verify.ContractDigest(wp.Contract); err != nil {
			return fmt.Errorf("%w: package %s contract: %v", ErrInvalid, wp.ID, err)
		}
		for _, contract := range wp.RecheckContracts {
			if _, err := verify.ContractDigest(contract); err != nil {
				return fmt.Errorf("%w: package %s recheck contract: %v", ErrInvalid, wp.ID, err)
			}
		}
		for _, rev := range wp.Attempts {
			if rev.Units < 0 {
				return fmt.Errorf("%w: package %s has negative units", ErrInvalid, wp.ID)
			}
			if err := validateRevision(wp.BaseSHA, rev); err != nil {
				return fmt.Errorf("%w: package %s revision: %v", ErrInvalid, wp.ID, err)
			}
		}
	}
	reached := make(map[string]bool, len(known))
	for len(reached) < len(known) {
		before := len(reached)
		for i := range p.Packages {
			wp := &p.Packages[i]
			ready := true
			for _, dep := range wp.DependsOn {
				if !known[dep] {
					return fmt.Errorf("%w: unknown dependency %q", ErrInvalid, dep)
				}
				if !reached[dep] {
					ready = false
				}
			}
			if ready {
				reached[wp.ID] = true
			}
		}
		if len(reached) == before {
			return fmt.Errorf("%w: cyclic dependency", ErrInvalid)
		}
	}
	return nil
}

func (c *Controller) snapshot() (*State, error) {
	var data []byte
	var err error
	var rev int64
	if c.shared != nil {
		data, rev, err = c.readShared()
	} else {
		data, err = os.ReadFile(filepath.Join(c.dir, "phase.json"))
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotStarted
	}
	if err != nil {
		return nil, err
	}
	return c.decodePhase(data, rev)
}
func (c *Controller) decodePhase(data []byte, rev int64) (*State, error) {
	var st State
	st.sharedRevision = rev
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	if c.ProjectID != "" && st.ProjectID != c.ProjectID {
		return nil, fmt.Errorf("%w: phase belongs to a different project", ErrConflict)
	}
	if st.Schema != 1 || st.BrowserLeaseVersion < 0 || st.BrowserLeaseVersion > 1 || st.PlanSHA256 != c.planSHA {
		return nil, fmt.Errorf("%w: phase was started under a different plan or schema", ErrConflict)
	}
	if st.Work == nil || st.Operations == nil || st.Goal != c.plan.Goal || st.Phase != c.plan.Phase ||
		st.PlanVersion != c.plan.Version || len(st.Work) != len(c.plan.Packages) {
		return nil, errors.New("inconsistent RDAD phase record")
	}
	for id, request := range st.Requests {
		if request == nil || request.ID != id || st.Work[request.WP] == nil {
			return nil, errors.New("inconsistent RDAD decision record")
		}
	}
	for i := range c.plan.Packages {
		wp := &c.plan.Packages[i]
		work := st.Work[wp.ID]
		if work == nil || work.ID != wp.ID {
			return nil, fmt.Errorf("inconsistent RDAD package %s", wp.ID)
		}
		if r := work.RecoveryRequest; r != nil && (!validStoredRecovery(&st, work, r) || !r.restoreProposal(&st)) {
			return nil, fmt.Errorf("%w: inconsistent recovery record for %s", ErrConflict, wp.ID)
		}
		for i := range work.RecoveryHistory {
			r := &work.RecoveryHistory[i]
			if !validStoredRecovery(&st, work, r) || !r.restoreProposal(&st) {
				return nil, fmt.Errorf("%w: inconsistent recovery history for %s", ErrConflict, wp.ID)
			}
		}
		// Earlier phases did not save a kind for a worker-capability refusal.
		// Only restore pre-dispatch holds; an in-flight execution needs reconciliation.
		if work.State == "blocked" && work.BlockedKind == "" && len(work.Attempts) == 0 &&
			(strings.HasPrefix(work.Reason, "no worker for required OS ") ||
				strings.HasPrefix(work.Reason, "missing capability ") ||
				strings.HasPrefix(work.Reason, "isolated Native worker unavailable on ")) {
			work.BlockedKind = "preflight"
			st.needsWrite = true
		}
		if (work.State == "building" || work.State == "verifying") && len(work.Attempts) == 0 {
			return nil, fmt.Errorf("missing current attempt for %s", wp.ID)
		}
		if err := restoreContractPosition(&st, wp, work); err != nil {
			return nil, err
		}
		base := wp.BaseSHA
		for i := range work.Attempts {
			a := &work.Attempts[i]
			if a.Revision == 0 && a.CandidateSHA != "" && a.Spent != nil && !a.Terminated {
				// Before explicit leases, only a returned synchronous build could
				// save both the candidate and its fixed-price settlement.
				work.Attempts[i].Terminated = true
				st.needsWrite = true
			}
			if st.BrowserLeaseVersion == 0 && wp.needsBrowser() && work.Attempts[i].BrowserLease == nil {
				// Adopt legacy GUI work before offering the seat to a new generation.
				if !work.Attempts[i].Terminated {
					work.Attempts[i].BrowserLease = &BrowserLease{Role: "builder", Operation: a.ID}
					st.needsWrite = true
				} else if i == len(work.Attempts)-1 && work.State == "verifying" {
					digest, err := verify.ContractDigest(currentContract(wp, work))
					if err != nil {
						return nil, err
					}
					work.Attempts[i].BrowserLease = &BrowserLease{Role: "verifier", Operation: a.ID, ContractSHA256: digest}
					st.needsWrite = true
				}
			}
			if l := work.Attempts[i].BrowserLease; l != nil {
				validBuilder := wp.needsBrowser() && !work.Attempts[i].Terminated && l.Role == "builder" && l.Operation == a.ID
				validVerifier := wp.needsBrowser() && work.Attempts[i].Terminated && l.Role == "verifier" && identifier.MatchString(l.Operation) && sha256Text.MatchString(l.ContractSHA256)
				if !validBuilder && !validVerifier {
					return nil, fmt.Errorf("invalid browser lease for %s", wp.ID)
				}
			} else if wp.needsBrowser() && !work.Attempts[i].Terminated {
				return nil, fmt.Errorf("missing browser lease for %s", wp.ID)
			}
			if i > 0 && a.revisionIndex() != work.Attempts[i-1].revisionIndex() {
				base = work.Attempts[i-1].CandidateSHA
			}
			if a.BaseSHA != base || !gitSHA.MatchString(base) {
				return nil, fmt.Errorf("%w: inconsistent execution base for %s", ErrConflict, wp.ID)
			}
			ri := a.revisionIndex()
			if ri < 0 || ri >= len(wp.Attempts) || a.Generation != i+1 || a.Number != i+1 || a.Reserved != wp.Attempts[ri].Units || a.Reserved < 0 ||
				(a.Spent != nil && (*a.Spent < 0 || *a.Spent > a.Reserved)) || a.ID != c.attemptID(a.PlanSHA256, wp.ID, i+1) || a.PlanSHA256 != "" && a.PlanSHA256 != st.ActivePlanSHA256 || work.PlanRevision != nil && a.PlanSHA256 != work.PlanRevision.NewPlanSHA256 {
				return nil, fmt.Errorf("inconsistent RDAD ledger for %s", wp.ID)
			}
		}
	}
	if !c.validActiveRevision(&st) {
		return nil, fmt.Errorf("%w: inconsistent active plan revision", ErrConflict)
	}
	if st.BrowserLeaseVersion == 0 {
		st.BrowserLeaseVersion = 1
		st.needsWrite = true
	}
	st.Ledger = c.ledger(&st)
	return &st, nil
}

func (c *Controller) save(st *State) error {
	st.Ledger = c.ledger(st)
	if c.shared != nil {
		return c.saveShared(st)
	}
	// Under the sole writer lease the pending path can be reused after a
	// crash. Readers only consume phase.json, and unrelated files are untouched.
	pending := filepath.Join(c.dir, "phase.pending")
	if err := os.Remove(pending); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(st); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(f.Name(), filepath.Join(c.dir, "phase.json")); err != nil {
		return err
	}
	return syncDirectory(c.dir)
}

func (c *Controller) newState() *State {
	st := &State{ProjectID: c.ProjectID, BrowserLeaseVersion: 1, Schema: 1, PlanSHA256: c.planSHA, Goal: c.plan.Goal, Phase: c.plan.Phase,
		PlanVersion: c.plan.Version, Work: map[string]*Work{}, Operations: map[string]Operation{}}
	for i := range c.plan.Packages {
		wp := &c.plan.Packages[i]
		st.Work[wp.ID] = &Work{ContractIndex: new(int), ID: wp.ID, State: "pending", Attempts: []Attempt{}}
	}
	return st
}

func (st *State) event(actor, wp, action, reason string) {
	st.Events = append(st.Events, Event{Sequence: len(st.Events) + 1, At: time.Now().UTC(), WP: wp, Actor: actor, Action: action, Reason: reason})
}
