// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"time"
)

// Send identifies a single non-idempotent operation. The digest must cover
// the complete payload, actor and destination, not just the operation ID.
type Send struct {
	ID, Project, Digest, Kind string
	Generation, Reserve       int64
}

func (s *Send) valid() bool {
	return s != nil && identifier.MatchString(s.ID) && identifier.MatchString(s.Project) && sha256Text.MatchString(s.Digest) && s.Generation > 0 && s.Reserve >= 0 && (s.Kind == "issue" || s.Kind == "notification" || s.Kind == "model")
}

type effect struct {
	Input  Send
	Owner  string
	Epoch  int64
	Result string
	Spent  int64
}

// ConsumeSend commits before network I/O. Authorization runs against the
// pinned registration at DB time, and must perform no network I/O itself.
func (w *Writer) ConsumeSend(ctx context.Context, s *Send, authorize func(time.Time, int64, int64) bool) error {
	if !s.valid() || authorize == nil {
		return ErrInvalid
	}
	return w.update(ctx, func(d *controlData, now time.Time) error {
		p, err := d.project(s.Project, s.Generation)
		if err != nil {
			return err
		}
		if p.Unlinked || !authorize(now, p.Registration.Repository, p.Registration.Installation) {
			return ErrForbidden
		}
		if old, ok := p.Effects[s.ID]; ok {
			if old.Input != *s {
				return ErrConflict
			}
			return ErrPending
		}
		remaining := p.Registration.SendLimit
		for id := range p.Effects {
			v := p.Effects[id]
			units := v.Input.Reserve
			if v.Result != "" {
				units = v.Spent
			}
			if units > remaining {
				return ErrBusy
			}
			remaining -= units
		}
		if s.Reserve > remaining {
			return ErrBusy
		}
		p.Effects[s.ID] = effect{Input: *s, Owner: w.holder, Epoch: w.epoch}
		return nil
	})
}

// SettleSend requires a verified result digest. Unknown spend retains the
// original reservation. The original send ID can never be consumed again.
func (w *Writer) SettleSend(ctx context.Context, s *Send, result string, spent int64) error {
	if !s.valid() || !sha256Text.MatchString(result) || spent < 0 || spent > s.Reserve {
		return ErrInvalid
	}
	return w.update(ctx, func(d *controlData, _ time.Time) error {
		p, err := d.project(s.Project, s.Generation)
		if err != nil {
			return err
		}
		e, ok := p.Effects[s.ID]
		if !ok || e.Input != *s || e.Result != "" && (e.Result != result || e.Spent != spent) {
			return ErrConflict
		}
		e.Result, e.Spent = result, spent
		p.Effects[s.ID] = e
		return nil
	})
}
