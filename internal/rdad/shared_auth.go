// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"time"
)

// Only opaque fingerprints and expirations cross this boundary. In
// particular, neither OAuth tokens nor PKCE verifiers enter the ledger.
func (w *Writer) auth(ctx context.Context, kind, value string, expires time.Time, consume bool) error {
	if value == "" {
		return ErrForbidden
	}
	key, err := fingerprint([]string{kind, value})
	if err != nil {
		return err
	}
	return w.update(ctx, func(d *controlData, now time.Time) error {
		if !d.Active {
			return ErrFenced
		}
		if d.Auth == nil {
			d.Auth = map[string]time.Time{}
		}
		for id, until := range d.Auth {
			if !now.Before(until) {
				delete(d.Auth, id)
			}
		}
		_, exists := d.Auth[key]
		if !expires.IsZero() {
			if exists || !now.Before(expires) || len(d.Auth) >= 8192 {
				return ErrForbidden
			}
			d.Auth[key] = expires
			return nil
		}
		if !exists {
			return ErrForbidden
		}
		if consume {
			delete(d.Auth, key)
		}
		return nil
	})
}

func (w *Writer) BeginLogin(ctx context.Context, nonce string, expires time.Time) error {
	if expires.IsZero() {
		return ErrInvalid
	}
	return w.auth(ctx, "state", nonce, expires, false)
}

func (w *Writer) ConsumeLogin(ctx context.Context, nonce string) error {
	return w.auth(ctx, "state", nonce, time.Time{}, true)
}

func (w *Writer) IssueSession(ctx context.Context, key string, expires time.Time) error {
	if expires.IsZero() {
		return ErrInvalid
	}
	return w.auth(ctx, "session", key, expires, false)
}

func (w *Writer) CheckSession(ctx context.Context, key string, logout bool) error {
	return w.auth(ctx, "session", key, time.Time{}, logout)
}
