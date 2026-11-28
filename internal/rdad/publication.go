package rdad

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"

	"github.com/hakobune8/arun/internal/rdad/publish"
)

type PublicationGrant = publish.Grant

type PublicationBroker interface {
	Observe(context.Context, publish.Grant) (publish.Observation, error)
	Push(context.Context, publish.Grant, string, string, *os.File, func() error) error
}

// PublicationRecovery describes the new authorization required after a terminal publication conflict.
type PublicationRecovery struct {
	Owner           string `json:"owner"`
	ResumeCondition string `json:"resumeCondition"`
}

func conflictRecovery(owner string) *PublicationRecovery {
	return &PublicationRecovery{
		Owner:           owner,
		ResumeCondition: "Review the remote ref and reconcile the competing change. Authorize a new publication grant with the reviewed ref and expected old commit before publishing again.",
	}
}

// The intent binds one execution generation and one expected ref value before a
// transport can be launched. Observations describe the actual remote, including
// when a controller was restarted without receiving the previous command result.
type Publication struct {
	PublicationGrant
	ExecutionID    string               `json:"executionId"`
	Generation     int                  `json:"generation"`
	CandidateSHA   string               `json:"candidateSHA"`
	ManifestSHA256 string               `json:"manifestSHA256"`
	RemoteID       string               `json:"remoteId"`
	Status         string               `json:"status"`
	ObservedSHA    string               `json:"observedSHA,omitempty"`
	Reason         string               `json:"reason,omitempty"`
	Recovery       *PublicationRecovery `json:"recovery,omitempty"`
}

// Older ledgers already contain the broker's observation. Add the grant owner's
// recovery instructions to the authorized view without changing that observation.
func publicationView(records map[string]*Publication, owner string) map[string]*Publication {
	view := maps.Clone(records)
	for key, record := range records {
		if record != nil && record.Status == "conflict" && record.Recovery == nil {
			projected := *record
			projected.Recovery = conflictRecovery(owner)
			view[key] = &projected
		}
	}
	return view
}

func (c *Controller) Publish(ctx context.Context, key, wpID string) (*State, error) {
	if !identifier.MatchString(key) || !identifier.MatchString(wpID) {
		return nil, ErrInvalid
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
	w, spec := st.Work[wpID], c.spec(wpID)
	if w == nil || spec == nil {
		return nil, ErrInvalid
	}
	if c.Publisher == nil || spec.Publication == nil {
		return nil, fmt.Errorf("%w: no dedicated publication target", ErrForbidden)
	}
	binding, err := fingerprint([]string{c.planSHA, "publish", wpID})
	if err != nil {
		return nil, err
	}
	if existing, ok := st.Operations[key]; ok {
		if existing.SpecSHA256 != binding || w.Publications[key] == nil {
			return nil, ErrConflict
		}
		return st, c.finishPublication(ctx, st, w, key, lock)
	}
	if len(w.Attempts) == 0 {
		return nil, fmt.Errorf("%w: no verified execution", ErrConflict)
	}
	a := &w.Attempts[len(w.Attempts)-1]
	if err := c.checkPublicationFenceLocked(ctx, st, w.ID, a.ID, a.Generation, a.CandidateSHA); err != nil {
		return nil, err
	}
	res, _ := currentObservation(a)
	if res == nil || res.ManifestSHA256 == "" {
		return nil, fmt.Errorf("%w: missing verification", ErrConflict)
	}
	for _, other := range w.Publications {
		if other.ExecutionID == a.ID && other.Generation == a.Generation {
			return nil, fmt.Errorf("%w: publication already bound to an operation", ErrConflict)
		}
	}
	ref, err := c.Publisher.Observe(ctx, *spec.Publication)
	if err != nil {
		return nil, err
	}
	if w.Publications == nil {
		w.Publications = map[string]*Publication{}
	}
	p := &Publication{PublicationGrant: *spec.Publication, ExecutionID: a.ID, Generation: a.Generation, CandidateSHA: a.CandidateSHA, ManifestSHA256: res.ManifestSHA256, RemoteID: ref.RemoteID, ObservedSHA: ref.SHA, Status: "prepared"}
	w.Publications[key] = p
	st.Operations[key] = Operation{SpecSHA256: binding, Handle: key}
	st.event(c.plan.Owner, w.ID, "publication_intent", key)
	if ref.SHA != p.ExpectedOld || p.ExpectedOld == p.CandidateSHA {
		return st, c.publicationResult(st, w, key, "conflict", ref.SHA, "remote does not match a distinct expected starting point", ErrConflict)
	}
	if err := c.save(st); err != nil {
		return nil, err
	}
	return st, c.finishPublication(ctx, st, w, key, lock)
}

func (c *Controller) publicationResult(st *State, w *Work, key, status, observed, reason string, kind error) error {
	p := w.Publications[key]
	if p.Status != status || p.ObservedSHA != observed || p.Reason != reason {
		p.Status, p.ObservedSHA, p.Reason = status, observed, reason
		if status == "conflict" {
			p.Recovery = conflictRecovery(c.plan.Owner)
		}
		st.event("publication-broker", w.ID, "publication_"+status, key+" "+reason)
		if err := c.save(st); err != nil {
			return err
		}
	}
	if kind != nil {
		return fmt.Errorf("%w: %s", kind, reason)
	}
	return nil
}

func (c *Controller) finishPublication(ctx context.Context, st *State, w *Work, key string, lock *os.File) error {
	p := w.Publications[key]
	switch p.Status {
	case "published":
		return nil
	case "conflict":
		return fmt.Errorf("%w: %s", ErrConflict, p.Reason)
	case "blocked":
		return fmt.Errorf("%w: %s", ErrForbidden, p.Reason)
	case "prepared", "dispatching", "unknown":
	default:
		return errors.New("invalid publication ledger")
	}
	if c.Publisher == nil {
		return errors.New("publication broker unavailable")
	}
	ref, err := c.Publisher.Observe(ctx, p.PublicationGrant)
	if err != nil {
		return err
	}
	if ref.RemoteID != p.RemoteID {
		return c.publicationResult(st, w, key, "conflict", ref.SHA, "dedicated remote identity changed", ErrConflict)
	}
	if p.Status == "dispatching" || p.Status == "unknown" {
		if ref.SHA == p.CandidateSHA {
			return c.publicationResult(st, w, key, "published", ref.SHA, "remote ref confirmed after dispatch", nil)
		}
		if ref.SHA != p.ExpectedOld {
			return c.publicationResult(st, w, key, "conflict", ref.SHA, "remote ref changed after dispatch", ErrConflict)
		}
		// A completed push followed by someone restoring the old SHA is indistinguishable
		// from a push that never took effect. Never republish over that uncertainty.
		if p.Status == "unknown" {
			return fmt.Errorf("%w: %s", ErrConflict, p.Reason)
		}
		return c.publicationResult(st, w, key, "unknown", ref.SHA, "prior dispatch outcome unresolved; no automatic retry", ErrConflict)
	}
	if ref.SHA != p.ExpectedOld {
		return c.publicationResult(st, w, key, "conflict", ref.SHA, "remote changed before dispatch", ErrConflict)
	}
	if why := c.publicationHold(st, w.ID); why != "" {
		return fmt.Errorf("%w: %s", ErrConflict, why)
	}
	if spec := c.spec(w.ID); spec == nil || spec.Publication == nil || *spec.Publication != p.PublicationGrant {
		return c.publicationResult(st, w, key, "blocked", ref.SHA, "publication grant no longer matches", ErrForbidden)
	}
	if len(w.Attempts) == 0 {
		return c.publicationResult(st, w, key, "blocked", ref.SHA, "no current execution", ErrConflict)
	}
	a := &w.Attempts[len(w.Attempts)-1]
	verified, _ := currentObservation(a)
	if verified == nil || verified.ManifestSHA256 != p.ManifestSHA256 {
		return c.publicationResult(st, w, key, "blocked", ref.SHA, "verification window changed", ErrConflict)
	}
	if err := c.checkPublicationFenceLocked(ctx, st, w.ID, p.ExecutionID, p.Generation, p.CandidateSHA); err != nil {
		return c.publicationResult(st, w, key, "blocked", ref.SHA, err.Error(), err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.Status = "dispatching"
	st.event("publication-broker", w.ID, "publication_dispatch", key)
	if err := c.save(st); err != nil {
		return err
	}
	// The private writer lease remains held across the Git CAS and final observation.
	// After a crash dispatching records are only observed, never dispatched again.
	pushErr := c.Publisher.Push(ctx, p.PublicationGrant, p.RemoteID, p.CandidateSHA, lock, func() error {
		if err := c.checkPublicationFenceLocked(ctx, st, w.ID, p.ExecutionID, p.Generation, p.CandidateSHA); err != nil {
			return err
		}
		if why := c.authority("publish"); why != "" {
			return fmt.Errorf("%w: %s", ErrForbidden, why)
		}
		return ctx.Err()
	})
	after, err := c.Publisher.Observe(ctx, p.PublicationGrant)
	if err != nil {
		return err
	}
	if after.RemoteID != p.RemoteID {
		return c.publicationResult(st, w, key, "conflict", after.SHA, "dedicated remote changed during dispatch", ErrConflict)
	}
	if after.SHA == p.CandidateSHA {
		return c.publicationResult(st, w, key, "published", after.SHA, "remote ref confirmed", nil)
	}
	if after.SHA != p.ExpectedOld {
		return c.publicationResult(st, w, key, "conflict", after.SHA, "remote ref differs from expected and candidate", ErrConflict)
	}
	if errors.Is(pushErr, publish.ErrNotDispatched) {
		return c.publicationResult(st, w, key, "blocked", after.SHA, "publication fence refused dispatch", ErrForbidden)
	}
	why := "completed command did not produce the intended remote ref"
	if pushErr != nil {
		why = "push did not confirm its effect: " + pushErr.Error()
	}
	return c.publicationResult(st, w, key, "unknown", after.SHA, why, ErrConflict)
}

// Pump owns lock. One unresolved publication cannot grant authority to another.
func (c *Controller) observePublicationsLocked(ctx context.Context, st *State) error {
	return c.reconcilePublicationsLocked(ctx, st, nil)
}

func (c *Controller) reconcilePublicationsLocked(ctx context.Context, st *State, lock *os.File) error {
	for i := range c.plan.Packages {
		spec := &c.plan.Packages[i]
		w := st.Work[spec.ID]
		var keys []string
		for k, p := range w.Publications {
			if (lock != nil && p.Status == "prepared") || p.Status == "dispatching" || p.Status == "unknown" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			if err := c.finishPublication(ctx, st, w, key, lock); err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrForbidden) {
				return err
			}
		}
	}
	return nil
}
