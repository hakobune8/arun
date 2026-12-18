// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// The operator provisions one ledger per trust domain, with a shared slot
// limit. Phase records include their audit trail, decisions and reservations.
type controlData struct {
	GiteaOrigin       string `json:",omitempty"`
	RegistrationGap   bool   `json:",omitempty"`
	Auth              map[string]time.Time
	Schema            int
	Migration, Digest string
	Active            bool
	Slots             int
	Projects          map[string]*sharedProject
}

type sharedProject struct {
	Unlinked     bool
	History      []archivedGeneration
	Registration Registration
	Proofs       map[string]string
	Phase        []byte
	Revision     int64
	Jobs         map[string]assignment
	Effects      map[string]effect
	Held         bool
}

type assignment struct {
	Epoch, Generation int64
	Started           bool
}

type sharedPhase struct {
	writer     *Writer
	id         string
	generation int64
}

func (d *controlData) project(id string, generation int64) (*sharedProject, error) {
	p := d.Projects[id]
	if !d.Active || p == nil || p.Registration.Generation != generation {
		return nil, ErrFenced
	}
	if p.Held {
		return nil, ErrPending
	}
	return p, nil
}

// BindShared must precede the first controller operation. A bound controller
// never falls back to a local phase file, including during database outages.
func (c *Controller) BindShared(w *Writer, generation int64) error {
	if w == nil || generation < 1 || !identifier.MatchString(c.ProjectID) || c.shared != nil {
		return ErrInvalid
	}
	c.shared = &sharedPhase{w, c.ProjectID, generation}
	return nil
}

// BindRegistration keeps the stable remote key across local phase binding.
func (c *Controller) BindRegistration(w *Writer, r *Registration) error {
	if r == nil || !identifier.MatchString(r.ID) || r.ControllerID() != c.ProjectID || r.Plan != c.planSHA || r.EvidenceGeneration != c.EvidenceGeneration {
		return ErrConflict
	}
	if err := c.BindShared(w, r.Generation); err != nil {
		return err
	}
	c.shared.id = r.ID
	return nil
}

func (c *Controller) sharedProject(d *controlData) (*sharedProject, error) {
	b := c.shared
	p, err := d.project(b.id, b.generation)
	if err != nil {
		return nil, err
	}
	if p.Unlinked || c.ProjectID != p.Registration.ControllerID() || p.Registration.Plan != c.planSHA || p.Registration.EvidenceGeneration != c.EvidenceGeneration {
		return nil, ErrConflict
	}
	return p, nil
}

func (c *Controller) readShared() (data []byte, rev int64, err error) {
	err = c.shared.writer.update(context.Background(), func(d *controlData, _ time.Time) error {
		p, err := c.sharedProject(d)
		if err != nil {
			return err
		}
		data, rev = p.Phase, p.Revision
		if len(data) == 0 {
			return ErrNotStarted
		}
		return nil
	})
	return data, rev, err
}

func (c *Controller) saveShared(st *State) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	w := c.shared.writer
	err = w.update(context.Background(), func(d *controlData, _ time.Time) error {
		p, err := c.sharedProject(d)
		if err != nil {
			return err
		}
		if p.Revision != st.sharedRevision || st.ProjectID != c.ProjectID || st.PlanSHA256 != c.planSHA {
			return ErrConflict
		}
		next := make(map[string]assignment)
		for _, work := range st.Work {
			for i := range work.Attempts {
				a := &work.Attempts[i]
				if a.Terminated {
					continue
				}
				job, ok := p.Jobs[a.ID]
				if !ok {
					job = assignment{Epoch: w.epoch, Generation: c.shared.generation}
				}
				next[a.ID] = job
			}
		}
		used := len(next)
		for id, other := range d.Projects {
			if id != c.shared.id {
				used += len(other.Jobs)
			}
		}
		if used > d.Slots && len(next) > len(p.Jobs) {
			return fmt.Errorf("%w: shared worker capacity", ErrBusy)
		}
		p.Phase, p.Jobs = raw, next
		p.Revision++
		return nil
	})
	if err == nil {
		st.sharedRevision++
	}
	return err
}

// Consume before calling the adapter. A crash here leaves the assignment
// in doubt. A successor may adopt only a never-consumed assignment.
func (c *Controller) claimShared(ctx context.Context, id string, rev int64) error {
	w := c.shared.writer
	return w.update(ctx, func(d *controlData, _ time.Time) error {
		p, err := c.sharedProject(d)
		if err != nil {
			return err
		}
		job, ok := p.Jobs[id]
		if !ok || job.Generation != c.shared.generation || p.Revision != rev {
			return ErrFenced
		}
		if job.Started {
			return ErrPending
		}
		job.Epoch, job.Started = w.epoch, true
		p.Jobs[id] = job
		return nil
	})
}

// A successor must not deliver an unconfirmed job from an older writer.
// Recheck the revision after validating the job against the snapshot.
func (c *Controller) checkSharedDispatch(ctx context.Context, id string, rev int64) error {
	w := c.shared.writer
	return w.update(ctx, func(d *controlData, _ time.Time) error {
		p, err := c.sharedProject(d)
		if err != nil {
			return err
		}
		job := p.Jobs[id]
		if !job.Started || job.Epoch != w.epoch || job.Generation != c.shared.generation || p.Revision != rev {
			return ErrFenced
		}
		return nil
	})
}
