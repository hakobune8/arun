// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/evidence"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

// This protected file belongs to the operator, never to a migration source.
// Keep the approval and the independent journal outside the restored volume.
type controlOrder struct {
	Action, Digest, Host, JournalSHA256 string
	Expires                             time.Time
	PublicKey, Signature                []byte
	Payload                             string
	Plans                               map[string]*operatorPlan
	Archive                             *archiveConfig
	Proofs                              map[string]*evidence.Proof
}

type operatorPlan struct {
	Plan               rdad.Plan
	EvidenceGeneration int64
}

func operatorFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() || !protectedfs.Private(path, info) {
		return nil, rdad.ErrInvalid
	}
	return readWorkerRecord(path, 128<<20)
}

func (o *controlOrder) validate(action string, raw []byte) error {
	if o.Action != action || !time.Now().Before(o.Expires) || o.Host == "" {
		return rdad.ErrForbidden
	}
	b, err := hex.DecodeString(o.Digest)
	if err != nil || len(b) != sha256.Size {
		return rdad.ErrInvalid
	}
	switch action {
	case "stage", "new-gitea", "restore-check":
		if len(o.PublicKey) != ed25519.PublicKeySize || !ed25519.Verify(o.PublicKey, raw, o.Signature) {
			return rdad.ErrForbidden
		}
		expected := o.Digest
		if action == "restore-check" {
			expected = o.JournalSHA256
		}
		sum := sha256.Sum256(raw)
		if hex.EncodeToString(sum[:]) != expected {
			return rdad.ErrConflict
		}
	case "activate", "checkpoint":
		if len(raw) != 0 || o.Payload != "" {
			return rdad.ErrInvalid
		}
	default:
		return rdad.ErrInvalid
	}
	return nil
}

// RunControlOperation never provisions a database, signs inputs or starts
// serving. Only the protected operator environment supplies credentials.
func RunControlOperation(ctx context.Context, action, path string) (any, error) {
	data, err := operatorFile(path)
	if err != nil {
		return nil, err
	}
	var order controlOrder
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&order) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, rdad.ErrInvalid
	}
	var raw []byte
	if order.Payload != "" {
		raw, err = operatorFile(order.Payload)
		if err != nil {
			return nil, err
		}
	}
	if err := order.validate(action, raw); err != nil {
		return nil, err
	}
	dsn, err := controlSecret(os.Getenv("ARUN_CONTROL_DSN_FILE"))
	if err != nil {
		return nil, err
	}
	connector, err := controlConnector(dsn)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	return order.run(ctx, db, action, raw)
}

func (o *controlOrder) run(ctx context.Context, db *sql.DB, action string, raw []byte) (any, error) {
	if err := o.validate(action, raw); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithDeadline(ctx, o.Expires)
	defer cancel()
	w, err := rdad.AcquireWriter(ctx, db, "offline-operator")
	if err != nil {
		return nil, err
	}
	switch action {
	case "stage":
		if o.Host != "github.com" {
			return nil, rdad.ErrInvalid
		}
		policy := rdad.ImportPolicy{Key: o.PublicKey}
		for id, input := range o.Plans {
			if input == nil || policy.AddPlan(id, &input.Plan, input.EvidenceGeneration) != nil {
				return nil, rdad.ErrInvalid
			}
		}
		if o.Archive != nil {
			archive, closeArchive, e := o.Archive.open()
			if e != nil {
				return nil, e
			}
			defer closeArchive()
			proofs := rdad.ImportEvidence{Archive: archive, Proofs: o.Proofs}
			policy.Verify = proofs.Verify
		}
		return w.Stage(ctx, raw, o.Signature, &policy)
	case "new-gitea":
		var input struct{ Origin string }
		if json.Unmarshal(raw, &input) != nil || input.Origin != o.Host {
			return nil, rdad.ErrConflict
		}
		return w.StageGitea(ctx, raw, o.Signature, o.PublicKey)
	case "activate":
		return o.Digest, w.ActivateForHost(ctx, o.Digest, o.Host)
	case "checkpoint":
		if err := w.RequireActive(ctx, o.Digest, o.Host); err != nil {
			return nil, err
		}
		return w.Checkpoint(ctx)
	case "restore-check":
		var journal struct {
			Kind, Digest string
			Projects     map[string]string
		}
		if json.Unmarshal(raw, &journal) != nil || journal.Kind != "arun-restore-v1" || journal.Digest != o.Digest || journal.Projects == nil {
			return nil, rdad.ErrInvalid
		}
		return o.Digest, w.ReconcileRestore(ctx, o.Digest, o.Host, journal.Projects)
	}
	return nil, rdad.ErrInvalid
}
