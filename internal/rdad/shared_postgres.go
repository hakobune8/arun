// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"time"
)

// SharedSchema is for provisioning a new isolated target, never auto-applied.
//
//go:embed shared.sql
var SharedSchema string

var ErrFenced = errors.New("control writer expired or superseded")
var ErrPending = errors.New("control operation requires reconciliation")

// One serialization point for the single active writer. Large evidence blobs
// remain in versioned object storage. Never hold this lock during external I/O.
type sharedBackend interface {
	acquire(context.Context, string) (int64, error)
	update(context.Context, string, int64, func(*controlData, time.Time) error) error
}

type controlDB interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}
type postgresControl struct{ db controlDB }

func (p postgresControl) acquire(ctx context.Context, holder string) (int64, error) {
	var epoch int64
	err := p.db.QueryRowContext(ctx, `UPDATE arun_control_v1 SET holder=$1,
 epoch=epoch+1, deadline=clock_timestamp()+interval '15 seconds'
 WHERE singleton AND current_setting('server_version_num')::int / 10000 = 17
 AND deadline<=clock_timestamp() RETURNING epoch`, holder).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrFenced
	}
	return epoch, err
}

func (p postgresControl) update(ctx context.Context, holder string, epoch int64, fn func(*controlData, time.Time) error) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var raw []byte
	var now time.Time
	err = tx.QueryRowContext(ctx, `SELECT body,clock_timestamp() FROM arun_control_v1
 WHERE singleton AND holder=$1 AND epoch=$2 AND deadline>clock_timestamp() FOR UPDATE`, holder, epoch).Scan(&raw, &now)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrFenced
	}
	if err != nil {
		return err
	}
	var d controlData
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &d); err != nil {
			return err
		}
		if d.Schema != 1 {
			return ErrConflict
		}
	}
	if err := fn(&d, now); err != nil {
		return err
	}
	raw, err = json.Marshal(&d)
	if err != nil {
		return err
	}
	// Recheck expiry after validation, even when a competing takeover is blocked.
	res, err := tx.ExecContext(ctx, `UPDATE arun_control_v1 SET body=$3,
 deadline=clock_timestamp()+interval '15 seconds'
 WHERE singleton AND holder=$1 AND epoch=$2 AND deadline>clock_timestamp()`, holder, epoch, raw)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrFenced
	}
	return tx.Commit()
}

// Writer is bound to one acquisition, including after a restart under the same ID.
type Writer struct {
	backend sharedBackend
	holder  string
	epoch   int64
}

// CheckControlTarget verifies the operator-selected installation before
// either forwarding traffic or attempting to replace a writer.
func CheckControlTarget(ctx context.Context, db *sql.DB, digest, host string) error {
	if db == nil {
		return ErrInvalid
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT body FROM arun_control_v1 WHERE singleton
 AND current_setting('server_version_num')::int / 10000 = 17`).Scan(&raw); err != nil {
		return err
	}
	var d controlData
	if json.Unmarshal(raw, &d) != nil {
		return ErrInvalid
	}
	return d.requireActive(digest, host)
}

// AcquireWriter requires a dedicated PostgreSQL 17 connection pool.
func AcquireWriter(ctx context.Context, db *sql.DB, holder string) (*Writer, error) {
	if db == nil {
		return nil, ErrInvalid
	}
	return acquireWriter(ctx, postgresControl{db}, holder)
}

func acquireWriter(ctx context.Context, b sharedBackend, holder string) (*Writer, error) {
	if !identifier.MatchString(holder) {
		return nil, ErrInvalid
	}
	epoch, err := b.acquire(ctx, holder)
	if err != nil {
		return nil, err
	}
	return &Writer{b, holder, epoch}, nil
}

func (w *Writer) update(ctx context.Context, fn func(*controlData, time.Time) error) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return w.backend.update(ctx, w.holder, w.epoch, fn)
}

// Renew is called by the serving process at intervals shorter than the lease.
func (w *Writer) Renew(ctx context.Context) error {
	return w.update(ctx, func(d *controlData, _ time.Time) error {
		if d.Schema == 0 {
			*d = controlData{Schema: 1}
		}
		return nil
	})
}
