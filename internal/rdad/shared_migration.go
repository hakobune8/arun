// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"time"

	"github.com/hakobune8/arun/internal/rdad/evidence"
)

// Registration carries stable IDs, never credentials. The protected registry
// export includes the original source, policy and outstanding remote intents.
type Registration struct {
	PhaseID                             string `json:",omitempty"` // approved planning-only phase; ID remains the remote ledger key
	Outbox                              []byte
	ID, Plan                            string
	Generation, EvidenceGeneration      int64
	Repository, Installation, SendLimit int64
	Registry                            json.RawMessage
}

// Migration is prepared offline from a stopped 2.0.0 copy. Approval is a
// detached signature over the exact bytes with a key pinned outside the copy.
type Migration struct {
	ID, Source string
	Slots      int
	Projects   []ImportProject
}

type ImportProject struct {
	Registration Registration
	Phase        []byte
	Proofs       map[string]string // manifest SHA-256 -> immutable object version
	Pending      []Send
}

type ImportPolicy struct {
	Key         ed25519.PublicKey
	Controllers map[string]*Controller
	// Verify must read the specified object version and check the protected
	// signature, execution, contract, candidate and manifest. No DB lock held.
	Verify func(context.Context, string, int64, string, string) error
}

func (p *ImportPolicy) prepare(ctx context.Context, in *ImportProject) (*sharedProject, error) {
	r := in.Registration
	c := p.Controllers[r.ID]
	if r.PhaseID != "" || !identifier.MatchString(r.ID) || r.Generation < 1 || r.Repository < 1 || r.Installation < 0 || r.SendLimit < 0 || c == nil || c.ProjectID != r.ID || c.planSHA != r.Plan || r.EvidenceGeneration != c.EvidenceGeneration || r.EvidenceGeneration != 0 && r.EvidenceGeneration != r.Generation {
		return nil, ErrInvalid
	}
	if !validRegistry(r.Registry, &r) || len(r.Outbox) > 0 && !json.Valid(r.Outbox) {
		return nil, ErrConflict
	}
	out := &sharedProject{Registration: r, Phase: in.Phase, Jobs: map[string]assignment{}, Effects: map[string]effect{}, Proofs: in.Proofs}
	remaining := r.SendLimit
	for i := range in.Pending {
		op := in.Pending[i]
		if op.Reserve > remaining {
			return nil, ErrConflict
		}
		remaining -= op.Reserve
		if !op.valid() || op.Project != r.ID || op.Generation != r.Generation || out.Effects[op.ID].Input.ID != "" {
			return nil, ErrConflict
		}
		out.Effects[op.ID] = effect{Input: op, Owner: "migration"}
	}
	if len(in.Phase) == 0 && len(in.Proofs) == 0 {
		return out, nil
	}
	var original State
	if json.Unmarshal(in.Phase, &original) != nil {
		return nil, ErrInvalid
	}
	st, err := c.decodePhase(in.Phase, 1)
	if err != nil {
		return nil, err
	}
	if st.Ledger != original.Ledger || st.Ledger.Remaining < 0 {
		return nil, ErrConflict
	}
	for i := range st.Events {
		if st.Events[i].Sequence != i+1 {
			return nil, ErrConflict
		}
	}
	out.Revision = 1
	needed := map[string]bool{}
	for _, work := range st.Work {
		for i := range work.Attempts {
			a := &work.Attempts[i]
			if !a.Terminated {
				out.Jobs[a.ID] = assignment{Generation: r.Generation, Started: true}
			}
			if a.Verification != nil {
				if a.Verification.Manifest.ExecutionID != a.ID || a.Verification.Manifest.Commit != a.CandidateSHA {
					return nil, ErrConflict
				}
				needed[a.Verification.ManifestSHA256] = true
			}
			for j := range a.Rechecks {
				needed[a.Rechecks[j].ManifestSHA256] = true
			}
		}
	}
	for i := range st.Events {
		if hash := st.Events[i].ManifestSHA256; hash != "" {
			needed[hash] = true
		}
	}
	for hash := range needed {
		if in.Proofs[hash] == "" {
			return nil, ErrConflict
		}
	}
	for hash, version := range in.Proofs {
		if !sha256Text.MatchString(hash) || version == "" || p.Verify == nil {
			return nil, ErrConflict
		}
		if err := p.Verify(ctx, r.ID, r.Generation, hash, version); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Stage imports all projects atomically into an empty target. Same bytes
// replay safely, including after activation. Never replace an active ledger.
func (w *Writer) Stage(ctx context.Context, raw, signature []byte, p *ImportPolicy) (string, error) {
	if p == nil || len(p.Key) != ed25519.PublicKeySize || !ed25519.Verify(p.Key, raw, signature) {
		return "", ErrForbidden
	}
	var in Migration
	if json.Unmarshal(raw, &in) != nil || !identifier.MatchString(in.ID) || in.Source != "2.0.0" || in.Slots < 1 || len(in.Projects) == 0 || len(in.Projects) != len(p.Controllers) {
		return "", ErrInvalid
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	projects := map[string]*sharedProject{}
	for i := range in.Projects {
		project, err := p.prepare(ctx, &in.Projects[i])
		if err != nil {
			return "", err
		}
		id := project.Registration.ID
		for _, old := range projects {
			if old.Registration.Repository == project.Registration.Repository {
				return "", ErrConflict
			}
		}
		if projects[id] != nil {
			return "", ErrConflict
		}
		projects[id] = project
	}
	err := w.update(ctx, func(d *controlData, _ time.Time) error {
		if d.Migration != "" {
			if d.Migration != in.ID || d.Digest != digest {
				return ErrConflict
			}
			return nil
		}
		*d = controlData{Schema: 1, Migration: in.ID, Digest: digest, Slots: in.Slots, Projects: projects}
		return nil
	})
	if err != nil {
		return "", err
	}
	return digest, nil
}

// StageGitea prepares an empty, explicitly signed installation. It cannot
// import 2.0 data or replace a migration. Activation remains a separate step.
func (w *Writer) StageGitea(ctx context.Context, raw, signature []byte, key ed25519.PublicKey) (string, error) {
	if len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, raw, signature) {
		return "", ErrForbidden
	}
	var in struct {
		Kind, ID, Origin string
		Slots            int
	}
	if json.Unmarshal(raw, &in) != nil || in.Kind != "arun-gitea-new-v1" || !identifier.MatchString(in.ID) || in.Slots < 1 {
		return "", ErrInvalid
	}
	// Require a unique representation so a signed migration or additional
	// fields cannot be interpreted as an instruction to start empty.
	canonical, err := json.Marshal(in)
	if err != nil || !bytes.Equal(canonical, raw) {
		return "", ErrInvalid
	}
	origin, err := url.Parse(in.Origin)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" {
		return "", ErrInvalid
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	err = w.update(ctx, func(d *controlData, _ time.Time) error {
		if d.Migration != "" {
			if d.Digest == digest && d.GiteaOrigin == in.Origin {
				return nil
			}
			return ErrConflict
		}
		*d = controlData{Schema: 1, Migration: in.ID, Digest: digest, GiteaOrigin: in.Origin, Slots: in.Slots, Projects: map[string]*sharedProject{}}
		return nil
	})
	if err != nil {
		return "", err
	}
	return digest, nil
}

// Activate is restricted to the operator after comparing the staged digest.
func (w *Writer) Activate(ctx context.Context, digest string) error {
	return w.update(ctx, func(d *controlData, _ time.Time) error {
		if digest == "" || d.Digest != digest {
			return ErrConflict
		}
		d.Active = true
		return nil
	})
}

func (d *controlData) matchesTarget(digest, host string) bool {
	expected := d.GiteaOrigin
	if expected == "" {
		expected = "github.com"
	}
	return d.Schema == 1 && host == expected && sha256Text.MatchString(digest) && d.Digest == digest
}

// ActivateForHost checks the operator target in the activation transaction.
func (w *Writer) ActivateForHost(ctx context.Context, digest, host string) error {
	return w.update(ctx, func(d *controlData, _ time.Time) error {
		if !d.matchesTarget(digest, host) || d.RegistrationGap {
			return ErrConflict
		}
		d.Active = true
		return nil
	})
}

// RequireActive pins startup to the migration approved outside the database.
// Starting a replica must never activate a staged or restored copy implicitly.
func (w *Writer) RequireActive(ctx context.Context, digest, host string) error {
	return w.update(ctx, func(d *controlData, _ time.Time) error {
		return d.requireActive(digest, host)
	})
}

func (d *controlData) requireActive(digest, host string) error {
	if !d.matchesTarget(digest, host) || !d.Active || d.RegistrationGap {
		return ErrConflict
	}
	return nil
}

// Checkpoint exports hashes only. An independent journal must cover the gap
// after the restore point, including approvals, pending sends and object refs.
func (w *Writer) Checkpoint(ctx context.Context) (map[string]string, error) {
	sums := map[string]string{}
	err := w.update(ctx, func(d *controlData, _ time.Time) error {
		if !d.Active {
			return ErrFenced
		}
		if d.RegistrationGap {
			return ErrPending
		}
		for id, p := range d.Projects {
			if p.Held {
				return ErrPending
			}
			hash, err := fingerprint(p)
			if err != nil {
				return err
			}
			sums[id] = hash
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sums, nil
}

// RestoreCheck runs on an isolated restore before serving traffic. Missing
// independent records or changed references keep the affected scope closed.
// Only a complete, trusted journal may be passed. Never derive it from the backup.
func (w *Writer) RestoreCheck(ctx context.Context, journal map[string]string) error {
	return w.checkRestore(ctx, "", "", journal)
}

// ReconcileRestore checks the pinned target even when a previous gap is held.
func (w *Writer) ReconcileRestore(ctx context.Context, digest, host string, journal map[string]string) error {
	if digest == "" || host == "" {
		return ErrInvalid
	}
	return w.checkRestore(ctx, digest, host, journal)
}
func (w *Writer) checkRestore(ctx context.Context, digest, host string, journal map[string]string) error {
	held := false
	err := w.update(ctx, func(d *controlData, _ time.Time) error {
		if !d.Active {
			return ErrFenced
		}
		if digest != "" && !d.matchesTarget(digest, host) {
			return ErrConflict
		}
		d.Auth = nil // A restored session must never resurrect a revoked credential.
		extra := journal == nil
		for id := range journal {
			if d.Projects[id] == nil {
				extra = true
			}
		}
		d.RegistrationGap = extra
		held = extra
		for id, p := range d.Projects {
			p.Held = false
			hash, err := fingerprint(p)
			if err != nil {
				return err
			}
			p.Held = extra || journal[id] != hash
			held = held || p.Held
		}
		return nil
	})
	if err == nil && held {
		return ErrPending
	}
	return err
}

// ImportEvidence provides ImportPolicy.Verify from independently prepared
// proofs. ReadRecord checks the signed receipt and all manifest members.
type ImportEvidence struct {
	Archive *evidence.Archive
	Proofs  map[string]*evidence.Proof
}

func (e *ImportEvidence) Verify(ctx context.Context, id string, generation int64, hash, version string) error {
	proof := e.Proofs[hash]
	if proof == nil || e.Archive == nil || proof.Subject.Project != id || proof.Subject.Generation != generation || proof.Verification != hash {
		return ErrConflict
	}
	_, record, err := e.Archive.ReadRecord(ctx, proof)
	if err != nil {
		return err
	}
	if record.Current.Version != version {
		return ErrConflict
	}
	return nil
}

// AddPlan builds a decoder from the operator's pinned plan without opening
// a writable Phase or constructing a worker.
func (p *ImportPolicy) AddPlan(id string, plan *Plan, generation int64) error {
	if plan == nil || plan.Validate() != nil || !identifier.MatchString(id) || generation < 0 || p.Controllers[id] != nil {
		return ErrInvalid
	}
	digest, err := planHash(plan)
	if err != nil {
		return err
	}
	if p.Controllers == nil {
		p.Controllers = make(map[string]*Controller)
	}
	p.Controllers[id] = &Controller{ProjectID: id, plan: *plan, planSHA: digest, EvidenceGeneration: generation}
	return nil
}
