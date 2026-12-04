// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

// Package evidence records immutable signed verification receipts in versioned storage.
package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

var (
	ErrObjectAbsent = errors.New("no version under the evidence key")
	ErrConflict     = errors.New("evidence identity or version differs")
	ErrPending      = errors.New("evidence is pending reconciliation")
	ErrExpired      = errors.New("evidence retention expired")
)

// Subject names one proof independently of its contents. Reuse with different bytes conflicts.
type Subject struct {
	Project    string `json:"project_id"`
	Generation int64  `json:"generation"`
	Phase      string `json:"phase"`
	WP         string `json:"wp"`
	Execution  string `json:"execution_id"`
	Attempt    string `json:"attempt_id"`
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ID returns the stable operation key used by both storage systems.
func (s *Subject) ID() string {
	b, _ := json.Marshal(s)
	return digest(b)
}

// Member distinguishes logical outputs even when multiple files share one blob.
type Member struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Digest string `json:"sha256"`
	Size   int    `json:"size"`
}

// Manifest binds the immutable signed object and its members to the execution.
type Manifest struct {
	Schema          int      `json:"schema"`
	Subject         Subject  `json:"subject"`
	Candidate       string   `json:"candidate_sha"`
	Contract        string   `json:"contract_sha256"`
	ContractVersion string   `json:"contract_version"`
	Verifier        string   `json:"verifier_version"`
	Signer          string   `json:"signer"`
	Verification    string   `json:"verification_sha256"`
	SHA256          string   `json:"sha256"`
	Size            int      `json:"size"`
	Members         []Member `json:"members"`
}

// Reference selects exactly one version of a subject in a logical bucket.
type Reference struct{ Bucket, Version string }

// Record keeps the original version and its current read location.
type Record struct {
	Removal           string
	Manifest          Manifest
	Until             time.Time
	Original, Current Reference
}

// Ledger commits an intent once and conditionally changes its registered version.
type Ledger interface {
	MarkRemoval(context.Context, string, Reference, Reference, string) error
	Intent(context.Context, *Manifest, time.Time) (Record, error)
	Find(context.Context, string) (Record, error)
	Register(context.Context, string, Reference, Reference) (Record, error)
}

// Objects accesses the versioned and retention-protected object store.
type Objects interface {
	DeleteExpired(context.Context, string, Reference) error
	Lookup(context.Context, string, string) (string, error)
	// Ensure conditionally creates or reconciles exactly one version of a write-once key.
	Ensure(context.Context, string, string, []byte, time.Time) (string, error)
	Read(context.Context, string, Reference, time.Time) ([]byte, error)
	// ReadExactRetention requires the version's effective COMPLIANCE deadline to match.
	ReadExactRetention(context.Context, string, Reference, time.Time) ([]byte, error)
}

// Archive binds the immutable object transport to the authoritative reference ledger.
type Archive struct {
	Ledger                Ledger
	Objects               Objects
	Bucket, RestoreBucket string
	Retention             time.Duration
}

// Proof identifies the result expected by the trusted Controller.
type Proof struct {
	Subject              Subject
	Contract             verify.Contract
	Request              verify.Request
	Signer, Verification string
}

func (p *Proof) inspect(raw []byte) (Manifest, verifylink.Payload, error) {
	s := p.Subject
	if s.Project == "" || s.Generation < 1 || s.Phase == "" || s.WP == "" || s.Execution != p.Request.ExecutionID || s.Attempt != p.Request.AttemptID || s.Execution == "" || s.Attempt == "" {
		return Manifest{}, verifylink.Payload{}, ErrConflict
	}
	signed, err := verifylink.OpenReceipt(p.Signer, p.Contract, p.Request, p.Verification, raw)
	if err != nil {
		return Manifest{}, verifylink.Payload{}, err
	}
	m := signed.Result.Manifest
	info := Manifest{Schema: 1, Subject: s, Candidate: p.Request.Commit, Contract: m.ContractSHA256, ContractVersion: m.ContractVersion, Verifier: m.Verifier, Signer: p.Signer, Verification: p.Verification, SHA256: digest(raw), Size: len(raw)}
	for _, c := range m.Conditions {
		if c.ArtifactSHA256 != "" {
			info.Members = append(info.Members, Member{"condition", c.ID, c.ArtifactSHA256, len(signed.Files["blobs/"+c.ArtifactSHA256])})
		}
	}
	for _, o := range m.Outputs {
		info.Members = append(info.Members, Member{"output", o.Path, o.SHA256, len(signed.Files["blobs/"+o.SHA256])})
	}
	return info, signed, nil
}

type objectRead func(context.Context, string, Reference, time.Time) ([]byte, error)

func (a *Archive) open(ctx context.Context, p *Proof, r *Record, ref Reference) ([]byte, verifylink.Payload, error) {
	return a.openWith(ctx, p, r, ref, a.Objects.Read)
}

func (a *Archive) openWith(ctx context.Context, p *Proof, r *Record, ref Reference, read objectRead) ([]byte, verifylink.Payload, error) {
	if !time.Now().Before(r.Until) {
		return nil, verifylink.Payload{}, ErrExpired
	}
	return a.readVersion(ctx, p, r, ref, read)
}

func (a *Archive) readVersion(ctx context.Context, p *Proof, r *Record, ref Reference, read objectRead) ([]byte, verifylink.Payload, error) {
	var zero verifylink.Payload
	if ref.Version == "" || ref.Version == "null" {
		return nil, zero, ErrPending
	}
	if r.Manifest.Subject != p.Subject || ref.Bucket != a.Bucket && ref.Bucket != a.RestoreBucket {
		return nil, zero, ErrConflict
	}
	raw, err := read(ctx, p.Subject.ID(), ref, r.Until)
	if err != nil {
		return nil, zero, err
	}
	info, signed, err := p.inspect(raw)
	if err != nil {
		return nil, zero, err
	}
	if !reflect.DeepEqual(&info, &r.Manifest) {
		return nil, zero, ErrConflict
	}
	return raw, signed, nil
}

// Save commits a reference only after reading and authenticating its exact version.
func (a *Archive) Save(ctx context.Context, p *Proof, raw []byte) error {
	m, _, err := p.inspect(raw)
	if err != nil {
		return err
	}
	r, err := a.Ledger.Intent(ctx, &m, time.Now().UTC().Add(a.Retention).Truncate(time.Second))
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(&m, &r.Manifest) {
		return ErrConflict
	}
	if r.Current.Version != "" {
		_, _, err = a.open(ctx, p, &r, r.Current)
		return err
	}
	if !time.Now().Before(r.Until) {
		return ErrExpired
	}
	id := p.Subject.ID()
	version, err := a.Objects.Ensure(ctx, a.Bucket, id, raw, r.Until)
	if err != nil {
		return err
	}
	ref := Reference{a.Bucket, version}
	if _, _, err = a.open(ctx, p, &r, ref); err != nil {
		return err
	}
	_, err = a.Ledger.Register(ctx, id, Reference{}, ref)
	return err
}

// Resume completes a persisted intent from storage alone after a lost reply.
func (a *Archive) Resume(ctx context.Context, p *Proof, r *Record) (verifylink.Payload, error) {
	if r.Current.Version != "" {
		_, signed, err := a.open(ctx, p, r, r.Current)
		return signed, err
	}
	id := p.Subject.ID()
	version, err := a.Objects.Lookup(ctx, a.Bucket, id)
	if err != nil {
		return verifylink.Payload{}, err
	}
	ref := Reference{Bucket: a.Bucket, Version: version}
	_, signed, err := a.open(ctx, p, r, ref)
	if err != nil {
		return verifylink.Payload{}, err
	}
	_, err = a.Ledger.Register(ctx, id, Reference{}, ref)
	return signed, err
}

// Read returns the authenticated receipt for the registered version.
func (a *Archive) Read(ctx context.Context, p *Proof) (verifylink.Payload, error) {
	signed, _, err := a.ReadRecord(ctx, p)
	return signed, err
}

// ReadRecord keeps the metadata returned to the browser on the same version as its bytes.
func (a *Archive) ReadRecord(ctx context.Context, p *Proof) (verifylink.Payload, Record, error) {
	r, err := a.Ledger.Find(ctx, p.Subject.ID())
	if err != nil {
		return verifylink.Payload{}, Record{}, err
	}
	_, signed, err := a.open(ctx, p, &r, r.Current)
	return signed, r, err
}

// Restore retains the original reference and fences the switch against concurrent changes.
// authorize checks the live project, operator, and phase decision history at the switch.
func (a *Archive) Restore(ctx context.Context, p *Proof, authorize func() error) (Record, error) {
	if authorize == nil || a.RestoreBucket == "" || a.RestoreBucket == a.Bucket {
		return Record{}, ErrConflict
	}
	if err := authorize(); err != nil {
		return Record{}, err
	}
	id := p.Subject.ID()
	r, err := a.Ledger.Find(ctx, id)
	if err != nil {
		return Record{}, err
	}
	raw, _, err := a.openWith(ctx, p, &r, r.Original, a.Objects.ReadExactRetention)
	if err != nil {
		return Record{}, err
	}
	if r.Current.Bucket == a.RestoreBucket {
		_, _, err = a.openWith(ctx, p, &r, r.Current, a.Objects.ReadExactRetention)
		return r, err
	}
	version, err := a.Objects.Ensure(ctx, a.RestoreBucket, id, raw, r.Until)
	if err != nil {
		return Record{}, err
	}
	to := Reference{a.RestoreBucket, version}
	if _, _, err = a.openWith(ctx, p, &r, to, a.Objects.ReadExactRetention); err != nil {
		return Record{}, err
	}
	if err := authorize(); err != nil {
		return Record{}, err
	}
	return a.Ledger.Register(ctx, id, r.Original, to)
}

// DeleteOriginal permits an explicitly named superseded version to be removed.
// The original mapping and signed proof in the active restore location survive.
func (a *Archive) DeleteOriginal(ctx context.Context, p *Proof, version string, authorize func() error) error {
	if authorize == nil || version == "" {
		return ErrConflict
	}
	if err := authorize(); err != nil {
		return err
	}
	id := p.Subject.ID()
	r, err := a.Ledger.Find(ctx, id)
	if err != nil {
		return err
	}
	if r.Manifest.Subject != p.Subject || r.Original.Version != version || r.Original.Bucket != a.Bucket || r.Current.Bucket != a.RestoreBucket || r.Current == r.Original || time.Now().Before(r.Until) {
		return ErrConflict
	}
	if r.Removal == "removed" {
		return nil
	}
	if _, _, err = a.readVersion(ctx, p, &r, r.Current, a.Objects.Read); err != nil {
		return err
	}
	if err := a.Ledger.MarkRemoval(ctx, id, r.Original, r.Current, "pending"); err != nil {
		return err
	}
	if err := authorize(); err != nil {
		return err
	}
	if err := a.Objects.DeleteExpired(ctx, id, r.Original); err != nil {
		return err
	}
	return a.Ledger.MarkRemoval(ctx, id, r.Original, r.Current, "removed")
}
