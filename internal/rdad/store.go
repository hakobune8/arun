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
	"time"

	"github.com/hakobune8/arun/internal/rdad/native"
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

func fingerprint(value any) (string, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func planHash(p Plan) (string, error) {
	// A revoked grant still identifies the original plan and its existing records.
	p.Revoked = false
	p.Delegates = nil // allowing or revoking a decision-maker does not change execution inputs
	return fingerprint(p)
}

func validatePlan(p Plan) error {
	if !identifier.MatchString(p.Goal) || !identifier.MatchString(p.Phase) ||
		!identifier.MatchString(p.Version) || p.Owner == "" || p.Expires.IsZero() || p.Budget < 0 ||
		len(p.Packages) == 0 || len(p.Packages) > 256 {
		return fmt.Errorf("%w: goal, phase, owner, version, expiry, budget or packages", ErrInvalid)
	}
	known := make(map[string]bool, len(p.Packages))
	for _, wp := range p.Packages {
		if !identifier.MatchString(wp.ID) || known[wp.ID] ||
			len(wp.Attempts) == 0 || len(wp.Attempts) > 32 {
			return fmt.Errorf("%w: package %q has invalid identity, base or revisions", ErrInvalid, wp.ID)
		}
		known[wp.ID] = true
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
			if err := native.ValidateInput(wp.BaseSHA, rev.Edits); err != nil {
				return fmt.Errorf("%w: package %s revision: %v", ErrInvalid, wp.ID, err)
			}
		}
	}
	reached := make(map[string]bool, len(known))
	for len(reached) < len(known) {
		before := len(reached)
		for _, wp := range p.Packages {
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
	data, err := os.ReadFile(filepath.Join(c.dir, "phase.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotStarted
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err = json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	if st.Schema != 1 || st.PlanSHA256 != c.planSHA {
		return nil, fmt.Errorf("%w: phase was started under a different plan or schema", ErrConflict)
	}
	if st.Work == nil || st.Operations == nil || st.Goal != c.plan.Goal || st.Phase != c.plan.Phase ||
		st.PlanVersion != c.plan.Version || len(st.Work) != len(c.plan.Packages) {
		return nil, errors.New("inconsistent RDAD phase record")
	}
	for _, wp := range c.plan.Packages {
		work := st.Work[wp.ID]
		if work == nil || work.ID != wp.ID || len(work.Attempts) > len(wp.Attempts) {
			return nil, fmt.Errorf("inconsistent RDAD package %s", wp.ID)
		}
		if (work.State == "building" || work.State == "verifying") && len(work.Attempts) == 0 {
			return nil, fmt.Errorf("missing current attempt for %s", wp.ID)
		}
		if err := restoreContractPosition(&st, wp, work); err != nil {
			return nil, err
		}
		for i, a := range work.Attempts {
			if a.Number != i+1 || a.Reserved != wp.Attempts[i].Units || a.Reserved < 0 ||
				(a.Spent != nil && (*a.Spent < 0 || *a.Spent > a.Reserved)) || a.ID != c.attemptID(wp.ID, i+1) {
				return nil, fmt.Errorf("inconsistent RDAD ledger for %s", wp.ID)
			}
		}
	}
	return &st, nil
}

func (c *Controller) save(st *State) error {
	// Under the sole writer lease the pending path can be reused after a
	// crash. Readers only consume phase.json, and unrelated files are untouched.
	pending := filepath.Join(c.dir, "phase.pending")
	if err := os.Remove(pending); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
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
	if err = os.Rename(f.Name(), filepath.Join(c.dir, "phase.json")); err != nil {
		return err
	}
	return syncDirectory(c.dir)
}

func (c *Controller) newState() *State {
	st := &State{Schema: 1, PlanSHA256: c.planSHA, Goal: c.plan.Goal, Phase: c.plan.Phase,
		PlanVersion: c.plan.Version, Work: map[string]*Work{}, Operations: map[string]Operation{}}
	for _, wp := range c.plan.Packages {
		st.Work[wp.ID] = &Work{ContractIndex: new(int), ID: wp.ID, State: "pending", Attempts: []Attempt{}}
	}
	return st
}

func (st *State) event(actor, wp, action, reason string) {
	st.Events = append(st.Events, Event{Sequence: len(st.Events) + 1, At: time.Now().UTC(), WP: wp, Actor: actor, Action: action, Reason: reason})
}
