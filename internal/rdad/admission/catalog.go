// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"sync"
	"time"
)

// Catalog stores the WP-02 lifecycle state. The caller is responsible
// for supplying the current project-scoped actor/role lookup.
type Catalog struct {
	storage     *catalogStorage
	unavailable bool
	mu          sync.Mutex
	authority   func(actor string, id Identity, role CatalogRole) bool
	now         func() time.Time
	originals   map[catalogKey]catalogOriginal
	presets     map[catalogKey]Preset
	revoked     map[catalogKey]bool
	choices     map[Identity]Selection
	pending     map[Identity]catalogRequest
	history     []CatalogEvent
}

type CatalogRole string

const (
	CatalogOperator CatalogRole = "operator"
	CatalogOwner    CatalogRole = "owner"
)

type catalogKey struct {
	Identity
	Kind, ID, Version string
}

type catalogOriginal struct {
	ref          Original
	body         []byte
	expires      time.Time
	approved     bool
	destinations map[Permission]string
}

type catalogRequest struct {
	actor     string
	selection Selection
}

type CatalogEvent struct {
	Identity
	Actor, Action, ID, Version string
}

func NewCatalog(authority func(string, Identity, CatalogRole) bool, now func() time.Time) *Catalog {
	return &Catalog{authority: authority, now: now, originals: make(map[catalogKey]catalogOriginal), presets: make(map[catalogKey]Preset),
		revoked: make(map[catalogKey]bool), choices: make(map[Identity]Selection), pending: make(map[Identity]catalogRequest)}
}

func (c *Catalog) allowed(actor string, id Identity, role CatalogRole) bool {
	return !c.unavailable && c.authority != nil && actor != "" && id.Project != "" && id.Generation > 0 && c.authority(actor, id, role)
}

func (c *Catalog) record(actor, action string, id Identity, resourceID, version string) error {
	c.history = append(c.history, CatalogEvent{Identity: id, Actor: actor, Action: action, ID: resourceID, Version: version})
	if c.storage != nil {
		if err := c.save(); err != nil {
			c.unavailable = true
			return err
		}
	}
	return nil
}

func originalKey(id Identity, o Original) catalogKey {
	return catalogKey{id, "original", o.ID, o.Version}
}
func presetKey(id Identity, p Preset) catalogKey { return catalogKey{id, "preset", p.ID, p.Version} }

func (c *Catalog) RegisterOriginal(actor string, id Identity, o Original, body []byte, expiry time.Time, destinations map[Permission]string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allowed(actor, id, CatalogOperator) {
		return ErrDenied
	}
	k := originalKey(id, o)
	if _, exists := c.originals[k]; exists || o.ID == "" || o.Version == "" || o.Source == "" || len(body) == 0 || o.SHA256 != hash(body) ||
		c.now == nil || !c.now().Before(expiry) {
		return ErrInvalid
	}
	routes := make(map[Permission]string, len(destinations))
	for perm, route := range destinations {
		switch perm {
		case ReadOriginal, SendOriginal, SearchOriginal, EmbedOriginal:
		default:
			return ErrInvalid
		}
		if route == "" {
			return ErrInvalid
		}
		routes[perm] = route
	}
	c.originals[k] = catalogOriginal{ref: o, body: append([]byte(nil), body...), expires: expiry, destinations: routes}
	return c.record(actor, "register-original", id, o.ID, o.Version)
}

func (c *Catalog) ApproveOriginal(actor string, id Identity, o Original) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allowed(actor, id, CatalogOperator) {
		return ErrDenied
	}
	k := originalKey(id, o)
	d, ok := c.originals[k]
	if !ok || d.ref != o || d.approved || c.revoked[k] || !c.now().Before(d.expires) {
		return ErrInvalid
	}
	d.approved = true
	c.originals[k] = d
	return c.record(actor, "approve-original", id, o.ID, o.Version)
}

func (c *Catalog) IssuePreset(actor string, id Identity, p Preset) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allowed(actor, id, CatalogOperator) {
		return ErrDenied
	}
	k := presetKey(id, p)
	if _, exists := c.presets[k]; exists || p.ID == "" || p.Version == "" || p.Route == "" || p.Deployment == "" || p.LimitMicros < 1 {
		return ErrInvalid
	}
	c.presets[k] = p
	return c.record(actor, "issue-preset", id, p.ID, p.Version)
}

func (c *Catalog) RevokeOriginal(actor string, id Identity, o Original) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := originalKey(id, o)
	d, ok := c.originals[k]
	return c.revoke(actor, k, ok && d.ref == o)
}

func (c *Catalog) RevokePreset(actor string, id Identity, p Preset) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := presetKey(id, p)
	found, ok := c.presets[k]
	return c.revoke(actor, k, ok && found == p)
}

func (c *Catalog) revoke(actor string, k catalogKey, exists bool) error {
	if !c.allowed(actor, k.Identity, CatalogOperator) {
		return ErrDenied
	}
	if !exists || c.revoked[k] {
		return ErrInvalid
	}
	c.revoked[k] = true
	return c.record(actor, "revoke-"+k.Kind, k.Identity, k.ID, k.Version)
}

func (c *Catalog) original(id Identity, ref Original) (catalogOriginal, bool) {
	k := originalKey(id, ref)
	d, ok := c.originals[k]
	return d, ok && d.ref == ref && d.approved && !c.revoked[k] && c.now().Before(d.expires)
}
func (c *Catalog) preset(id Identity, p Preset) bool {
	k := presetKey(id, p)
	found, ok := c.presets[k]
	return ok && found == p && !c.revoked[k]
}

func (c *Catalog) eligible(s Selection) bool {
	if !c.preset(s.Identity, s.Preset) {
		return false
	}
	for _, ref := range s.Originals {
		d, ok := c.original(s.Identity, ref)
		if !ok || d.destinations[ReadOriginal] != s.Preset.Route || d.destinations[SendOriginal] != s.Preset.Route {
			return false
		}
	}
	return true
}

// Request is an owner's proposal, not permission to change an active choice.
// Bundle versions are unique per project generation and never rewritten.
func (c *Catalog) Request(actor string, s Selection) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allowed(actor, s.Identity, CatalogOwner) {
		return ErrDenied
	}
	if s.IssueSHA256 != "" {
		return ErrInvalid
	}
	s.IssueSHA256 = hash(nil) // validate a choice before an Issue has been admitted
	frozen, _, err := Freeze(s)
	if err != nil || len(frozen.Originals) == 0 {
		return ErrInvalid
	}
	if !c.eligible(frozen) {
		return ErrDenied
	}
	if _, ok := c.pending[s.Identity]; ok {
		return ErrInvalid
	}
	for _, e := range c.history {
		if e.Identity == s.Identity && e.Action == "approve-choice" && e.ID == frozen.BundleID && e.Version == frozen.BundleVersion {
			return ErrInvalid
		}
	}
	frozen.IssueSHA256 = ""
	c.pending[s.Identity] = catalogRequest{actor, frozen}
	return c.record(actor, "request-choice", s.Identity, frozen.BundleID, frozen.BundleVersion)
}

func (c *Catalog) Resolve(actor string, id Identity, bundle, version string, approve bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allowed(actor, id, CatalogOperator) {
		return ErrDenied
	}
	req, ok := c.pending[id]
	if !ok || req.selection.BundleID != bundle || req.selection.BundleVersion != version {
		return ErrInvalid
	}
	action := "cancel-choice"
	if approve {
		if actor == req.actor || !c.allowed(req.actor, id, CatalogOwner) || !c.eligible(req.selection) {
			return ErrDenied
		}
		c.choices[id] = req.selection
		action = "approve-choice"
	}
	delete(c.pending, id)
	return c.record(actor, action, id, bundle, version)
}

// Candidate returns a detached default, not a WP execution grant.
func (c *Catalog) Candidate(actor string, id Identity) (Selection, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.choices[id]
	if !ok || !c.allowed(actor, id, CatalogOwner) || !c.eligible(s) {
		return Selection{}, ErrDenied
	}
	s.Originals = append([]Original(nil), s.Originals...)
	return s, nil
}

func (c *Catalog) Check(ctx context.Context, id Identity, ref Original, p Preset, perm Permission) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unavailable || ctx.Err() != nil {
		return ErrDenied
	}
	if perm == ReadOriginal || perm == SearchOriginal || perm == SendOriginal {
		if !c.preset(id, p) {
			return ErrDenied
		}
	}
	if perm == EmbedQuery {
		// The server's query callback lacks an original parameter. Do not
		// infer a query grant from a document or project default.
		return ErrDenied
	}
	d, ok := c.original(id, ref)
	if !ok || p.Route == "" || d.destinations[perm] != p.Route {
		return ErrDenied
	}
	return nil
}

func (c *Catalog) Read(ctx context.Context, id Identity, ref Original) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.original(id, ref)
	if c.unavailable || ctx.Err() != nil || !ok || d.destinations[ReadOriginal] == "" {
		return nil, ErrDenied
	}
	return append([]byte(nil), d.body...), nil
}

func (c *Catalog) History(actor string, id Identity) ([]CatalogEvent, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allowed(actor, id, CatalogOperator) && !c.allowed(actor, id, CatalogOwner) {
		return nil, ErrDenied
	}
	var history []CatalogEvent
	for _, event := range c.history {
		if event.Identity == id {
			history = append(history, event)
		}
	}
	return history, nil
}
