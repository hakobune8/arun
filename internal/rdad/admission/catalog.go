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
	objects     OriginalStore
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
	CatalogOperator          CatalogRole = "operator"
	CatalogOwner             CatalogRole = "owner"
	CatalogViewDefaultPreset CatalogRole = "view-default-preset"
	CatalogReviewRFC         CatalogRole = "review-rfc"
)

type catalogKey struct {
	Identity
	Kind, ID, Version string
}

type catalogOriginal struct {
	ref          Original
	body         []byte
	object       originalObject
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

// VersionRef identifies an already registered catalog entry without accepting
// the entry's source, routing, or budget metadata from a caller.
type VersionRef struct {
	ID      string `json:"id"`
	Version string `json:"version"`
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
func presetKey(id Identity, name, version string) catalogKey {
	return catalogKey{id, "preset", name, version}
}

func (c *Catalog) RegisterOriginal(actor string, id Identity, o Original, body []byte, expiry time.Time, destinations map[Permission]string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allowed(actor, id, CatalogOperator) {
		return ErrDenied
	}
	k := originalKey(id, o)
	if _, exists := c.originals[k]; c.objects != nil || exists || o.ID == "" || o.Version == "" || o.Source == "" || len(body) == 0 || o.SHA256 != hash(body) ||
		c.now == nil || !c.now().Before(expiry) {
		return ErrInvalid
	}
	routes, err := originalRoutes(destinations)
	if err != nil {
		return err
	}
	c.originals[k] = catalogOriginal{ref: o, body: append([]byte(nil), body...), expires: expiry, destinations: routes}
	return c.record(actor, "register-original", id, o.ID, o.Version)
}

func originalRoutes(destinations map[Permission]string) (map[Permission]string, error) {
	routes := make(map[Permission]string, len(destinations))
	for perm, route := range destinations {
		switch perm {
		case ReadOriginal, SendOriginal, SearchOriginal, EmbedOriginal:
		default:
			return nil, ErrInvalid
		}
		if route == "" {
			return nil, ErrInvalid
		}
		routes[perm] = route
	}
	return routes, nil
}

func (c *Catalog) ApproveOriginal(actor string, id Identity, o Original) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allowed(actor, id, CatalogOperator) {
		return ErrDenied
	}
	k := originalKey(id, o)
	d, ok := c.originals[k]
	if !ok || d.ref != o || d.approved || c.revoked[k] || !c.now().Before(d.expires) || (c.objects != nil && d.object.Version == "") {
		return ErrInvalid
	}
	d.approved = true
	c.originals[k] = d
	return c.record(actor, "approve-original", id, o.ID, o.Version)
}

func (c *Catalog) IssuePreset(actor string, id Identity, p *Preset) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allowed(actor, id, CatalogOperator) {
		return ErrDenied
	}
	k := presetKey(id, p.ID, p.Version)
	if _, exists := c.presets[k]; exists || !p.valid() {
		return ErrInvalid
	}
	c.presets[k] = p.snapshot()
	return c.record(actor, "issue-preset", id, p.ID, p.Version)
}

func (c *Catalog) RevokeOriginal(actor string, id Identity, o Original) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := originalKey(id, o)
	d, ok := c.originals[k]
	return c.revoke(actor, k, ok && d.ref == o)
}

func (c *Catalog) RevokePreset(actor string, id Identity, p *Preset) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := presetKey(id, p.ID, p.Version)
	found, ok := c.presets[k]
	return c.revoke(actor, k, ok && found.Equal(p))
}

func (c *Catalog) RevokePresetVersion(actor string, id Identity, ref VersionRef) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := presetKey(id, ref.ID, ref.Version)
	_, exists := c.presets[k]
	return c.revoke(actor, k, exists)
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
func (c *Catalog) preset(id Identity, p *Preset) bool {
	k := presetKey(id, p.ID, p.Version)
	found, ok := c.presets[k]
	return ok && found.Equal(p) && !c.revoked[k]
}

func (c *Catalog) eligible(s *Selection) bool {
	if !c.preset(s.Identity, &s.Preset) {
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
func (c *Catalog) Request(actor string, s *Selection) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.request(actor, s)
}

// RequestVersions resolves the requested versions in the caller's current
// project generation before recording the owner's proposed selection.
func (c *Catalog) RequestVersions(actor string, id Identity, bundle, preset VersionRef, originals []VersionRef) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allowed(actor, id, CatalogOwner) {
		return ErrDenied
	}
	p, ok := c.presets[presetKey(id, preset.ID, preset.Version)]
	if !ok || len(originals) == 0 || len(originals) > 128 {
		return ErrInvalid
	}
	selection := Selection{Identity: id, BundleID: bundle.ID, BundleVersion: bundle.Version, Preset: p}
	for _, ref := range originals {
		d, ok := c.originals[originalKey(id, Original{ID: ref.ID, Version: ref.Version})]
		if !ok {
			return ErrInvalid
		}
		selection.Originals = append(selection.Originals, d.ref)
	}
	return c.request(actor, &selection)
}

// request requires the catalog lock.
func (c *Catalog) request(actor string, s *Selection) error {
	if !c.allowed(actor, s.Identity, CatalogOwner) {
		return ErrDenied
	}
	if s.IssueSHA256 != "" {
		return ErrInvalid
	}
	candidate := *s
	candidate.IssueSHA256 = hash(nil) // validate a choice before an Issue has been admitted
	frozen, _, err := Freeze(&candidate)
	if err != nil || len(frozen.Originals) == 0 {
		return ErrInvalid
	}
	if !c.eligible(&frozen) {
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
		if actor == req.actor || !c.allowed(req.actor, id, CatalogOwner) || !c.eligible(&req.selection) {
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
	if !ok || !c.allowed(actor, id, CatalogOwner) || !c.eligible(&s) {
		return Selection{}, ErrDenied
	}
	s.Originals = append([]Original(nil), s.Originals...)
	s.Preset = s.Preset.snapshot()
	return s, nil
}

// DefaultPreset projects the approved choice without admitting documents or
// granting a model execution. A later approved choice is used for future work.
func (c *Catalog) DefaultPreset(actor string, id Identity) (Preset, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.choices[id]
	if !ok || !c.allowed(actor, id, CatalogViewDefaultPreset) || !c.preset(id, &s.Preset) {
		return Preset{}, ErrDenied
	}
	return s.Preset.snapshot(), nil
}

// CanReviewOriginals checks the current read permission for every source of an
// existing draft. It never opens an object or consults a model execution grant.
func (c *Catalog) CanReviewOriginals(actor string, id Identity, route string, refs []Original) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if route == "" || len(refs) == 0 || !c.allowed(actor, id, CatalogReviewRFC) {
		return false
	}
	for _, ref := range refs {
		doc, ok := c.original(id, ref)
		if !ok || doc.destinations[ReadOriginal] != route {
			return false
		}
	}
	return true
}

//nolint:gocritic // Check implements the shared value-typed authorization callback.
func (c *Catalog) Check(ctx context.Context, id Identity, ref Original, p Preset, perm Permission) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unavailable || ctx.Err() != nil {
		return ErrDenied
	}
	if perm == ReadOriginal || perm == SearchOriginal || perm == SendOriginal {
		if !c.preset(id, &p) {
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
	k := originalKey(id, ref)
	c.mu.Lock()
	d, ok := c.readableOriginal(ctx, k, ref)
	if !ok {
		c.mu.Unlock()
		return nil, ErrDenied
	}
	if c.objects == nil {
		raw := append([]byte(nil), d.body...)
		c.mu.Unlock()
		return raw, nil
	}
	c.mu.Unlock()
	raw, err := c.readObject(ctx, k, d.object.Version, &d)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current, ok := c.readableOriginal(ctx, k, ref)
	if !ok || current.object != d.object {
		return nil, ErrDenied
	}
	return raw, nil
}

func (c *Catalog) readableOriginal(ctx context.Context, k catalogKey, ref Original) (catalogOriginal, bool) {
	d, ok := c.original(k.Identity, ref)
	return d, ok && !c.unavailable && ctx.Err() == nil && d.destinations[ReadOriginal] != ""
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
