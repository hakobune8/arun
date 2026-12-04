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

func (c *Catalog) save() error {
	st := savedCatalog{Schema: 1, History: c.history}
	for k, v := range c.originals {
		st.Originals = append(st.Originals, savedOriginal{k.Identity, v.ref, v.body, v.expires, v.approved, v.destinations})
	}
	for k, v := range c.presets {
		st.Presets = append(st.Presets, savedPreset{k.Identity, v})
	}
	for k, v := range c.revoked {
		if v {
			st.Revoked = append(st.Revoked, k)
		}
	}
	for _, v := range c.choices {
		st.Choices = append(st.Choices, v)
	}
	for _, v := range c.pending {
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

func (c *Catalog) load() error {
	marker := c.storage.file + ".initialized"
	info, err := os.Lstat(c.storage.file)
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
	if err != nil || !info.Mode().IsRegular() || !protectedfs.Private(c.storage.file, info) || info.Size() > catalogMaxBytes {
		return ErrInvalid
	}
	markerInfo, markerErr := os.Lstat(marker)
	if markerErr != nil || !markerInfo.Mode().IsRegular() || !protectedfs.Private(marker, markerInfo) {
		return ErrInvalid
	}
	f, err := os.Open(c.storage.file)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, catalogMaxBytes+1))
	if err != nil || len(raw) > catalogMaxBytes {
		return ErrInvalid
	}
	var st savedCatalog
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&st) != nil || d.Decode(new(any)) != io.EOF || st.Schema != 1 {
		return ErrInvalid
	}
	for _, v := range st.Originals {
		k := originalKey(v.Identity, v.Ref)
		if !validCatalogIdentity(v.Identity) || v.Ref.ID == "" || v.Ref.Version == "" || v.Ref.Source == "" ||
			len(v.Body) == 0 || hash(v.Body) != v.Ref.SHA256 || v.Expires.IsZero() {
			return ErrInvalid
		}
		if _, ok := c.originals[k]; ok {
			return ErrInvalid
		}
		for perm, route := range v.Destinations {
			if route == "" || (perm != ReadOriginal && perm != SendOriginal && perm != SearchOriginal && perm != EmbedOriginal) {
				return ErrInvalid
			}
		}
		c.originals[k] = catalogOriginal{v.Ref, v.Body, v.Expires, v.Approved, v.Destinations}
	}
	for _, v := range st.Presets {
		k := presetKey(v.Identity, v.Preset)
		if !validCatalogIdentity(v.Identity) || k.ID == "" || k.Version == "" || v.Route == "" || v.Deployment == "" || v.LimitMicros <= 0 {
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
	for _, s := range st.Choices {
		if _, ok := c.choices[s.Identity]; ok || !c.validSavedChoice(s) {
			return ErrInvalid
		}
		c.choices[s.Identity] = s
	}
	for _, v := range st.Pending {
		if _, ok := c.pending[v.Identity]; ok || v.Actor == "" || !c.validSavedChoice(v.Selection) {
			return ErrInvalid
		}
		c.pending[v.Identity] = catalogRequest{v.Actor, v.Selection}
	}
	c.history = st.History
	return nil
}

func (c *Catalog) validSavedChoice(s Selection) bool {
	if s.IssueSHA256 != "" || len(s.Originals) == 0 {
		return false
	}
	s.IssueSHA256 = hash(nil)
	if _, _, err := Freeze(s); err != nil {
		return false
	}
	if c.presets[presetKey(s.Identity, s.Preset)] != s.Preset {
		return false
	}
	for _, o := range s.Originals {
		if c.originals[originalKey(s.Identity, o)].ref != o {
			return false
		}
	}
	return true
}
