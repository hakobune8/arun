// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"encoding/json"
	"maps"
	"time"
)

// OriginalStore stores retained documents. Each object key allows at most one
// immutable version. Ensure may return an existing version after an uncertain
// write, so the catalog verifies the returned version before registering it.
type OriginalStore interface {
	OriginalStoreID() string
	EnsureOriginal(ctx context.Context, key string, body []byte, retainUntil time.Time) (version string, err error)
	ReadOriginal(ctx context.Context, key, version string, retainUntil time.Time, size int) ([]byte, error)
}

type originalObject struct {
	Version string `json:",omitempty"`
	Size    int
}

// OriginalVersion returns the recorded metadata for an operator's approval or
// revocation. It does not read the original or create a permission to use it.
func (c *Catalog) OriginalVersion(actor string, id Identity, document, version string) (Original, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allowed(actor, id, CatalogOperator) {
		return Original{}, ErrDenied
	}
	record, ok := c.originals[originalKey(id, Original{ID: document, Version: version})]
	if !ok {
		return Original{}, ErrInvalid
	}
	return record.ref, nil
}

func originalObjectID(k catalogKey) string {
	raw, _ := json.Marshal(k)
	return hash(raw)
}

// RegisterStoredOriginal commits the intent before external storage. A retry
// must match the original metadata, permissions, retention, size and digest.
func (c *Catalog) RegisterStoredOriginal(ctx context.Context, actor string, id Identity, o Original, body []byte, expiry time.Time, destinations map[Permission]string) error {
	if c.objects == nil || o.ID == "" || o.Version == "" || o.Source == "" ||
		len(body) == 0 || len(body) > catalogMaxBytes || o.SHA256 != hash(body) {
		return ErrInvalid
	}
	routes, err := originalRoutes(destinations)
	if err != nil {
		return err
	}
	k := originalKey(id, o)
	d := catalogOriginal{ref: o, object: originalObject{Size: len(body)}, expires: expiry.UTC(), destinations: routes}
	pending, err := c.beginOriginal(ctx, actor, k, &d)
	if err != nil || !pending {
		return err
	}
	version, err := c.objects.EnsureOriginal(ctx, originalObjectID(k), body, d.expires)
	if err != nil {
		return err
	}
	c.mu.Lock()
	allowed := c.canStoreOriginal(ctx, actor, k, d.expires)
	c.mu.Unlock()
	if !allowed {
		return ErrDenied
	}
	if _, err = c.readObject(ctx, k, version, &d); err != nil {
		return err
	}
	return c.finishOriginal(ctx, actor, k, version)
}

func (c *Catalog) beginOriginal(ctx context.Context, actor string, k catalogKey, wanted *catalogOriginal) (pending bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.canStoreOriginal(ctx, actor, k, wanted.expires) {
		return false, ErrDenied
	}
	if stored, ok := c.originals[k]; ok {
		if stored.ref != wanted.ref || stored.object.Size != wanted.object.Size || !stored.expires.Equal(wanted.expires) || !maps.Equal(stored.destinations, wanted.destinations) {
			return false, ErrInvalid
		}
		return stored.object.Version == "", nil
	}
	c.originals[k] = *wanted
	return true, c.record(actor, "store-original-intent", k.Identity, k.ID, k.Version)
}

func (c *Catalog) finishOriginal(ctx context.Context, actor string, k catalogKey, version string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.originals[k]
	if !ok || !c.canStoreOriginal(ctx, actor, k, d.expires) {
		return ErrDenied
	}
	if d.object.Version != "" {
		if d.object.Version == version {
			return nil
		}
		return ErrInvalid
	}
	d.object.Version = version
	c.originals[k] = d
	return c.record(actor, "register-original", k.Identity, k.ID, k.Version)
}

// canStoreOriginal is evaluated under the catalog lock at each I/O boundary.
func (c *Catalog) canStoreOriginal(ctx context.Context, actor string, k catalogKey, expires time.Time) bool {
	return ctx.Err() == nil && c.allowed(actor, k.Identity, CatalogOperator) && !c.revoked[k] && c.now().Before(expires)
}

func (c *Catalog) readObject(ctx context.Context, k catalogKey, version string, d *catalogOriginal) ([]byte, error) {
	if version == "" || version == "null" {
		return nil, ErrInvalid
	}
	raw, err := c.objects.ReadOriginal(ctx, originalObjectID(k), version, d.expires, d.object.Size)
	if err != nil {
		return nil, err
	}
	if len(raw) != d.object.Size || hash(raw) != d.ref.SHA256 {
		return nil, ErrInvalid
	}
	return raw, nil
}
