// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

const catalogMaxBytes = 16 << 20

type catalogStorage struct {
	file string
	lock *os.File
}

type savedOriginal struct {
	Identity
	Ref          Original
	Body         []byte
	Object       *originalObject `json:",omitempty"`
	Expires      time.Time
	Approved     bool
	Destinations map[Permission]string
}

type savedPreset struct {
	Identity
	Preset
}

type savedRequest struct {
	Actor string
	Selection
}

type savedCatalog struct {
	Schema    int
	StoreID   string `json:",omitempty"`
	Originals []savedOriginal
	Presets   []savedPreset
	Revoked   []catalogKey
	Choices   []Selection
	Pending   []savedRequest
	History   []CatalogEvent
}

// OpenCatalog opens an operator-owned, single-controller catalog. No contents
// are read from another environment. Close releases the exclusive local lock.
func OpenCatalog(directory string, authority func(string, Identity, CatalogRole) bool, now func() time.Time) (*Catalog, error) {
	return openCatalog(directory, authority, now, nil)
}

// OpenVersionedCatalog keeps only document metadata and version references in
// the local catalog. An inline catalog must be migrated explicitly before use.
func OpenVersionedCatalog(directory string, authority func(string, Identity, CatalogRole) bool, now func() time.Time, objects OriginalStore) (*Catalog, error) {
	if objects == nil || !validHash(objects.OriginalStoreID()) {
		return nil, ErrInvalid
	}
	return openCatalog(directory, authority, now, objects)
}

func openCatalog(directory string, authority func(string, Identity, CatalogRole) bool, now func() time.Time, objects OriginalStore) (*Catalog, error) {
	if authority == nil || now == nil || !filepath.IsAbs(directory) {
		return nil, ErrInvalid
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || !protectedfs.Private(directory, info) {
		return nil, ErrDenied
	}
	lock, err := lockCatalog(filepath.Join(directory, "catalog.lock"))
	if err != nil {
		return nil, err
	}
	c := NewCatalog(authority, now)
	c.objects = objects
	c.storage = &catalogStorage{file: filepath.Join(directory, "catalog.json"), lock: lock}
	if err := c.load(); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return c, nil
}

func (c *Catalog) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unavailable = true
	if c.storage == nil || c.storage.lock == nil {
		return nil
	}
	err := c.storage.lock.Close()
	c.storage.lock = nil
	return err
}

// InitializeEmpty seeds the approved contents in one catalog write. Reopening
// existing history, including revoked material, never replays the seed.
func (c *Catalog) InitializeEmpty(seed func(*Catalog) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unavailable || c.storage == nil || c.objects != nil {
		return ErrDenied
	}
	if len(c.history) != 0 {
		return nil
	}
	staged := NewCatalog(c.authority, c.now)
	if err := seed(staged); err != nil {
		return err
	}
	staged.storage = c.storage
	if err := staged.save(); err != nil {
		c.unavailable = true
		return err
	}
	c.originals, c.presets, c.revoked = staged.originals, staged.presets, staged.revoked
	c.choices, c.pending, c.history = staged.choices, staged.pending, staged.history
	return nil
}

func (c *Catalog) save() error {
	st := savedCatalog{Schema: c.catalogSchema(), History: c.history, StoreID: c.originalStoreID()}
	for k := range c.originals {
		v := c.originals[k]
		item := savedOriginal{Identity: k.Identity, Ref: v.ref, Body: v.body, Expires: v.expires, Approved: v.approved, Destinations: v.destinations}
		if c.objects != nil {
			item.Object = &v.object
		}
		st.Originals = append(st.Originals, item)
	}
	for k, v := range c.presets {
		st.Presets = append(st.Presets, savedPreset{k.Identity, v})
	}
	for k, v := range c.revoked {
		if v {
			st.Revoked = append(st.Revoked, k)
		}
	}
	for k := range c.choices {
		st.Choices = append(st.Choices, c.choices[k])
	}
	for k := range c.pending {
		v := c.pending[k]
		st.Pending = append(st.Pending, savedRequest{v.actor, v.selection})
	}
	raw, err := json.Marshal(st)
	if err != nil || len(raw) > catalogMaxBytes {
		return ErrInvalid
	}
	f, err := os.CreateTemp(filepath.Dir(c.storage.file), ".catalog-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(f.Name(), c.storage.file); err != nil {
		return err
	}
	return protectedfs.SyncParent(c.storage.file)
}

func validCatalogIdentity(i Identity) bool { return i.Project != "" && i.Generation > 0 }

func (c *Catalog) catalogSchema() int {
	if c.objects != nil {
		return 2
	}
	return 1
}

func (c *Catalog) originalStoreID() string {
	if c.objects != nil {
		return c.objects.OriginalStoreID()
	}
	return ""
}

func (c *Catalog) load() error {
	marker := c.storage.file + ".initialized"
	_, err := os.Lstat(c.storage.file)
	if errors.Is(err, os.ErrNotExist) {
		// An existing empty directory is allowed for initial setup only.
		// Keep a schema marker so a restart can distinguish a missing ledger.
		if _, e := os.Lstat(marker); !errors.Is(e, os.ErrNotExist) {
			return ErrInvalid
		}
		if err := c.save(); err != nil {
			return err
		}
		f, e := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if e != nil {
			return e
		}
		syncErr := f.Sync()
		closeErr := f.Close()
		if syncErr != nil {
			return syncErr
		}
		if closeErr != nil {
			return closeErr
		}
		return protectedfs.SyncParent(marker)
	}
	st, err := readSavedCatalog(c.storage.file)
	if err != nil {
		return err
	}
	if st.Schema != c.catalogSchema() || st.StoreID != c.originalStoreID() {
		return ErrInvalid
	}
	for i := range st.Originals {
		v := &st.Originals[i]
		k := originalKey(v.Identity, v.Ref)
		if !validCatalogIdentity(v.Identity) || v.Ref.ID == "" || v.Ref.Version == "" || v.Ref.Source == "" ||
			!validHash(v.Ref.SHA256) || v.Expires.IsZero() {
			return ErrInvalid
		}
		if _, ok := c.originals[k]; ok {
			return ErrInvalid
		}
		routes, err := originalRoutes(v.Destinations)
		if err != nil {
			return err
		}
		record := catalogOriginal{ref: v.Ref, body: v.Body, expires: v.Expires, approved: v.Approved, destinations: routes}
		if c.objects == nil {
			if v.Object != nil || len(v.Body) == 0 || hash(v.Body) != v.Ref.SHA256 {
				return ErrInvalid
			}
		} else {
			if v.Object == nil || len(v.Body) != 0 || v.Object.Size < 1 || v.Object.Size > catalogMaxBytes ||
				v.Object.Version == "null" || (v.Approved && v.Object.Version == "") {
				return ErrInvalid
			}
			record.object = *v.Object
		}
		c.originals[k] = record
	}
	for _, v := range st.Presets {
		k := presetKey(v.Identity, v.ID, v.Version)
		if !validCatalogIdentity(v.Identity) || !v.valid() {
			return ErrInvalid
		}
		if _, ok := c.presets[k]; ok {
			return ErrInvalid
		}
		c.presets[k] = v.Preset
	}
	for _, k := range st.Revoked {
		_, o := c.originals[k]
		_, p := c.presets[k]
		if (!o && !p) || c.revoked[k] {
			return ErrInvalid
		}
		c.revoked[k] = true
	}
	for i := range st.Choices {
		s := &st.Choices[i]
		if _, ok := c.choices[s.Identity]; ok || !c.validSavedChoice(s) {
			return ErrInvalid
		}
		c.choices[s.Identity] = *s
	}
	for i := range st.Pending {
		v := &st.Pending[i]
		if _, ok := c.pending[v.Identity]; ok || v.Actor == "" || !c.validSavedChoice(&v.Selection) {
			return ErrInvalid
		}
		c.pending[v.Identity] = catalogRequest{v.Actor, v.Selection}
	}
	c.history = st.History
	return nil
}

func readSavedCatalog(path string) (savedCatalog, error) {
	var st savedCatalog
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !protectedfs.Private(path, info) || info.Size() > catalogMaxBytes {
		return st, ErrInvalid
	}
	marker := path + ".initialized"
	markerInfo, err := os.Lstat(marker)
	if err != nil || !markerInfo.Mode().IsRegular() || !protectedfs.Private(marker, markerInfo) {
		return st, ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return st, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, catalogMaxBytes+1))
	if err != nil || len(raw) > catalogMaxBytes {
		return st, ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&st) != nil || d.Decode(new(any)) != io.EOF {
		return savedCatalog{}, ErrInvalid
	}
	return st, nil
}

// CheckStoredPreset reads the Controller's atomic catalog snapshot. It exposes
// no originals and does not open a second writer or the original object store.
// The caller separately verifies the active project and work grant.
func CheckStoredPreset(directory string, id Identity, preset *Preset) error {
	if !filepath.IsAbs(directory) || !validCatalogIdentity(id) || preset == nil || !preset.valid() {
		return ErrDenied
	}
	st, err := readSavedCatalog(filepath.Join(directory, "catalog.json"))
	if err != nil || st.Schema != 2 || !validHash(st.StoreID) {
		return ErrDenied
	}
	key := presetKey(id, preset.ID, preset.Version)
	for _, revoked := range st.Revoked {
		if revoked == key {
			return ErrDenied
		}
	}
	found := false
	for i := range st.Presets {
		entry := &st.Presets[i]
		if entry.Identity == id && entry.ID == preset.ID && entry.Version == preset.Version {
			if found || !entry.Equal(preset) {
				return ErrDenied
			}
			found = true
		}
	}
	if !found {
		return ErrDenied
	}
	return nil
}

func (c *Catalog) validSavedChoice(s *Selection) bool {
	if s.IssueSHA256 != "" || len(s.Originals) == 0 {
		return false
	}
	candidate := *s
	candidate.IssueSHA256 = hash(nil)
	if _, _, err := Freeze(&candidate); err != nil {
		return false
	}
	preset := c.presets[presetKey(s.Identity, s.Preset.ID, s.Preset.Version)]
	if !preset.Equal(&s.Preset) {
		return false
	}
	for _, o := range s.Originals {
		d := c.originals[originalKey(s.Identity, o)]
		if d.ref != o || (c.objects != nil && !d.approved) {
			return false
		}
	}
	return true
}
