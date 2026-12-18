// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"bytes"
	"context"
	"encoding/json"
	"time"
)

type registryView struct {
	Version     int
	Generations []struct {
		ID, LegacyProjectID, State string
		RepositoryID, Generation   int64
	}
}

func validRegistry(raw []byte, r *Registration) bool {
	var record registryView
	if json.Unmarshal(raw, &record) != nil || record.Version != 1 || int64(len(record.Generations)) != r.Generation || r.Generation < 1 {
		return false
	}
	for i, g := range record.Generations {
		if i < len(record.Generations)-1 && g.State != "unlinked" || g.RepositoryID != r.Repository || g.Generation != int64(i)+1 || g.ID == "" {
			return false
		}
	}
	last := record.Generations[len(record.Generations)-1]
	if r.PhaseID != "" {
		return last.State == "active" && last.ID == r.ID && last.LegacyProjectID == r.PhaseID
	}
	return last.State == "active" && (last.LegacyProjectID == r.ID || last.LegacyProjectID == "" && last.ID == r.ID)
}

// Registrations returns copies for the trusted registry, never for the UI.
func (w *Writer) Registrations(ctx context.Context) (map[int64]Registration, error) {
	out := map[int64]Registration{}
	err := w.update(ctx, func(d *controlData, _ time.Time) error {
		if !d.Active {
			return ErrFenced
		}
		for _, p := range d.Projects {
			r := p.Registration
			if p.Held {
				continue
			}
			r.Registry = append(json.RawMessage(nil), r.Registry...)
			r.Outbox = append([]byte(nil), r.Outbox...)
			out[r.Repository] = r
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type archivedGeneration struct {
	Registration Registration
	Phase        []byte
	Proofs       map[string]string
	Effects      map[string]effect
}

// Registry distinguishes an unused repository from a held registration.
// A restore gap must never be interpreted as permission to relink.
func (w *Writer) Registry(ctx context.Context, repo int64) (Registration, bool, error) {
	var r Registration
	err := w.update(ctx, func(d *controlData, _ time.Time) error {
		if !d.Active {
			return ErrFenced
		}
		if d.RegistrationGap {
			return ErrPending
		}
		for _, p := range d.Projects {
			if p.Registration.Repository == repo {
				if p.Held {
					return ErrPending
				}
				r = p.Registration
				break
			}
		}
		return nil
	})
	return r, r.ID != "", err
}

// LinkRegistry inserts only generation one after the host and operator grant
// checks. A link cannot grant execution, an approved plan or a model budget.
func (w *Writer) LinkRegistry(ctx context.Context, id string, repo, installation int64, raw []byte, expires time.Time) error {
	r := Registration{ID: id, Repository: repo, Installation: installation, Generation: 1, Registry: append(json.RawMessage(nil), raw...)}
	if repo < 1 || installation < 0 || !identifier.MatchString(id) || !validRegistry(raw, &r) {
		return ErrInvalid
	}
	return w.update(ctx, func(d *controlData, now time.Time) error {
		if !d.Active || !now.Before(expires) {
			return ErrForbidden
		}
		if d.RegistrationGap {
			return ErrPending
		}
		if d.Projects == nil || d.Projects[id] != nil {
			return ErrConflict
		}
		for _, p := range d.Projects {
			if p.Registration.Repository == repo {
				return ErrConflict
			}
		}
		d.Projects[id] = &sharedProject{Registration: r, Jobs: map[string]assignment{}, Effects: map[string]effect{}}
		return nil
	})
}

// ControllerID is the local phase identity, not the repository routing key.
func (r *Registration) ControllerID() string {
	if r.PhaseID != "" {
		return r.PhaseID
	}
	return r.ID
}

// InitialGrant is supplied only by the authenticated start decision.
type InitialGrant struct {
	Phase              string
	Plan               *Plan
	EvidenceGeneration int64
	Expires            time.Time
}

// SaveRegistry keeps the original history, and fences the previous phase
// on unlink. A new registration needs its own approved plan before dispatch.
func (w *Writer) SaveRegistry(ctx context.Context, id string, gen int64, before, after []byte) error {
	return w.SaveStart(ctx, id, gen, before, after, nil)
}

// SaveStart commits the approved plan and the corresponding registry CAS together.
func (w *Writer) SaveStart(ctx context.Context, id string, gen int64, before, after []byte, grant *InitialGrant) error {
	return w.update(ctx, func(d *controlData, now time.Time) error {
		p, err := d.project(id, gen)
		if err != nil {
			return err
		}
		r := &p.Registration
		var record registryView
		if !bytes.Equal(r.Registry, before) || json.Unmarshal(after, &record) != nil || record.Version != 1 || len(record.Generations) == 0 {
			return ErrConflict
		}
		last := record.Generations[len(record.Generations)-1]
		if grant != nil {
			if p.Unlinked || last.State != "active" || !identifier.MatchString(grant.Phase) || grant.Phase != last.LegacyProjectID || grant.Plan == nil || grant.Plan.Revoked || grant.Plan.Validate() != nil || !now.Before(grant.Expires) || !now.Before(grant.Plan.Expires) || (grant.EvidenceGeneration != 0 && grant.EvidenceGeneration != gen) {
				return ErrForbidden
			}
			digest, err := planHash(grant.Plan)
			if err != nil {
				return err
			}
			if r.Plan != "" && (r.Plan != digest || r.ControllerID() != grant.Phase || r.EvidenceGeneration != grant.EvidenceGeneration) {
				return ErrConflict
			}
			for key, other := range d.Projects {
				if key != id && (other.Registration.ControllerID() == grant.Phase || key == grant.Phase) {
					return ErrConflict
				}
			}
			r.PhaseID, r.Plan, r.EvidenceGeneration = grant.Phase, digest, grant.EvidenceGeneration
		}
		switch {
		case p.Unlinked:
			if last.Generation != gen+1 || last.LegacyProjectID != "" || last.ID != id {
				return ErrConflict
			}
			next := Registration{ID: id, Repository: r.Repository, Installation: r.Installation, Generation: gen + 1}
			if !validRegistry(after, &next) {
				return ErrConflict
			}
			p.History = append(p.History, archivedGeneration{*r, p.Phase, p.Proofs, p.Effects})
			*r = next
			p.Unlinked = false
			p.Phase, p.Proofs, p.Effects, p.Revision = nil, nil, map[string]effect{}, 0
		case last.State == "unlinked":
			if last.Generation != gen || last.RepositoryID != r.Repository || int64(len(record.Generations)) != gen || len(p.Jobs) > 0 {
				return ErrConflict
			}
			for k := range p.Effects {
				if p.Effects[k].Result == "" {
					return ErrPending
				}
			}
			p.Unlinked = true
		case !validRegistry(after, r):
			return ErrConflict
		}
		r.Registry = append(json.RawMessage(nil), after...)
		return nil
	})
}

// SaveOutbox makes the checking marker durable before the notification POST.
// A successor only looks up checking deliveries by the original marker.
func (w *Writer) SaveOutbox(ctx context.Context, id string, gen int64, before, after []byte) error {
	return w.update(ctx, func(d *controlData, _ time.Time) error {
		p, err := d.project(id, gen)
		if err != nil {
			return err
		}
		if !bytes.Equal(p.Registration.Outbox, before) || !json.Valid(after) {
			return ErrConflict
		}
		p.Registration.Outbox = append([]byte(nil), after...)
		return nil
	})
}

// PlanDigest identifies the immutable inputs pinned at Open.
func (c *Controller) PlanDigest() string { return c.planSHA }
