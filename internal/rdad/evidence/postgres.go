// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package evidence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Postgres stores one operation identity, including both ends of a restore.
type Postgres struct{ DB *sql.DB }

const columns = "manifest, retain_until, source_bucket, source_version, current_bucket, current_version, removal"

func scan(row *sql.Row) (Record, error) {
	var r Record
	var raw []byte
	err := row.Scan(&raw, &r.Until, &r.Original.Bucket, &r.Original.Version, &r.Current.Bucket, &r.Current.Version, &r.Removal)
	if err != nil {
		return r, err
	}
	err = json.Unmarshal(raw, &r.Manifest)
	return r, err
}
func (s Postgres) Find(ctx context.Context, id string) (Record, error) {
	return scan(s.DB.QueryRowContext(ctx, "SELECT "+columns+" FROM arun_evidence_v1 WHERE id=$1", id))
}
func (s Postgres) Intent(ctx context.Context, m *Manifest, until time.Time) (Record, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return Record{}, err
	}
	id := m.Subject.ID()
	_, err = s.DB.ExecContext(ctx, "INSERT INTO arun_evidence_v1(id,manifest,retain_until) VALUES($1,$2,$3) ON CONFLICT(id) DO NOTHING", id, string(raw), until)
	if err != nil {
		return Record{}, err
	}
	return s.Find(ctx, id)
}
func (s Postgres) Register(ctx context.Context, id string, from, to Reference) (Record, error) {
	if to.Bucket == "" || to.Version == "" || to.Version == "null" {
		return Record{}, ErrConflict
	}
	r, err := scan(s.DB.QueryRowContext(ctx, `UPDATE arun_evidence_v1
 SET source_bucket=CASE WHEN source_version='' THEN $4 ELSE source_bucket END,
 source_version=CASE WHEN source_version='' THEN $5 ELSE source_version END,
 current_bucket=$4, current_version=$5
 WHERE id=$1 AND current_bucket=$2 AND current_version=$3 AND retain_until>CURRENT_TIMESTAMP
 RETURNING `+columns, id, from.Bucket, from.Version, to.Bucket, to.Version))
	if !errors.Is(err, sql.ErrNoRows) {
		return r, err
	}
	r, err = s.Find(ctx, id)
	if err == nil && (r.Current != to || !time.Now().Before(r.Until)) {
		return Record{}, ErrConflict
	}
	return r, err
}

func (s Postgres) MarkRemoval(ctx context.Context, id string, source, current Reference, state string) error {
	if state != "pending" && state != "removed" {
		return ErrConflict
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE arun_evidence_v1 SET removal=$6
 WHERE id=$1 AND source_bucket=$2 AND source_version=$3 AND current_bucket=$4 AND current_version=$5
 AND source_bucket<>current_bucket AND retain_until<=CURRENT_TIMESTAMP
 AND (removal='pending' OR (removal='' AND $6='pending') OR removal=$6)`, id, source.Bucket, source.Version, current.Bucket, current.Version, state)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}
