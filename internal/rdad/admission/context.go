// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

// Package admission binds RFC inputs to their accepted versions.
package admission

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

// SelectionBindingDigest pins the bundle, provenance, and preset before an
// Issue exists. Freeze still binds the actual Issue digest at admission.
func SelectionBindingDigest(s *Selection) (string, error) {
	binding := *s
	binding.IssueSHA256 = hash(nil)
	_, digest, err := Freeze(&binding)
	return digest, err
}

var (
	ErrInvalid = errors.New("invalid or mismatched RFC admission")
	ErrDenied  = errors.New("current permission does not allow RFC input use")
)

// Identity separates the same document IDs in different project registrations.
type Identity struct {
	Project    string
	Generation int64
}

type Original struct {
	ID, Version, SHA256, Source string
}

// Preset is an immutable version reference, not an execution permission.
type Preset struct {
	ID, Version, Route, Deployment string
	LimitMicros                    int64
	Profile                        *ModelProfile `json:"profile,omitempty"`
}

// ModelProfile fixes the route identity, allowed data and upper bounds of an
// issued preset. The execution grant supplies the credential and live budget.
type ModelProfile struct {
	GatewayID      string `json:"gatewayId"`
	Model          string `json:"model"`
	ModelVersion   string `json:"modelVersion"`
	HarnessVersion string `json:"harnessVersion"`
	DataClass      string `json:"dataClass"`
	Currency       string `json:"currency"`
	ContextTokens  int    `json:"contextTokens"`
	InputTokens    int    `json:"inputTokens"`
	OutputTokens   int    `json:"outputTokens"`
	TimeoutSeconds int    `json:"timeoutSeconds"`
	MaxSeconds     int    `json:"maxSeconds"`
	MaxCalls       int    `json:"maxCalls"`
	MaxAttempts    int    `json:"maxAttempts"`
}

func (p *ModelProfile) Valid() bool {
	if p == nil {
		return false
	}
	for _, value := range []string{p.GatewayID, p.Model, p.ModelVersion, p.HarnessVersion, p.DataClass} {
		if value == "" || len(value) > 256 || strings.TrimSpace(value) != value {
			return false
		}
	}
	return len(p.Currency) == 3 && strings.Trim(p.Currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" &&
		p.InputTokens > 0 && p.OutputTokens > 0 && p.ContextTokens >= p.InputTokens &&
		p.OutputTokens <= p.ContextTokens-p.InputTokens && p.TimeoutSeconds > 0 && p.MaxSeconds >= p.TimeoutSeconds &&
		p.MaxCalls > 0 && p.MaxAttempts == 1
}

func (p *Preset) Equal(other *Preset) bool {
	profile, otherProfile := p.Profile, other.Profile
	left, right := *p, *other
	left.Profile, right.Profile = nil, nil
	return left == right && (profile == otherProfile ||
		(profile != nil && otherProfile != nil && *profile == *otherProfile))
}

func (p *Preset) valid() bool {
	return p.ID != "" && p.Version != "" && p.Route != "" && p.Deployment != "" && p.LimitMicros > 0 &&
		(p.Profile == nil || p.Profile.Valid())
}

func (p *Preset) snapshot() Preset {
	clone := *p
	if p.Profile != nil {
		profile := *p.Profile
		clone.Profile = &profile
	}
	return clone
}

type Selection struct {
	Identity      Identity
	IssueSHA256   string
	BundleID      string
	BundleVersion string
	Originals     []Original
	Preset        Preset
}

// Freeze produces a detached snapshot and its digest for durable admission.
func Freeze(s *Selection) (snapshot Selection, digest string, err error) {
	if s.Identity.Project == "" || s.Identity.Generation < 1 || !validHash(s.IssueSHA256) ||
		s.BundleID == "" || s.BundleVersion == "" || !s.Preset.valid() {
		return Selection{}, "", ErrInvalid
	}
	seen := make(map[string]bool)
	for _, doc := range s.Originals {
		if doc.ID == "" || doc.Version == "" || doc.Source == "" || !validHash(doc.SHA256) || seen[doc.ID] {
			return Selection{}, "", ErrInvalid
		}
		seen[doc.ID] = true
	}
	snapshot = *s
	snapshot.Originals = append([]Original(nil), s.Originals...)
	snapshot.Preset = s.Preset.snapshot()
	raw, err := json.Marshal(&snapshot)
	if err != nil {
		return Selection{}, "", err
	}
	return snapshot, hash(raw), nil
}

func validHash(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && hex.EncodeToString(b) == s
}

func hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type Permission string

const (
	ReadOriginal Permission = "read_original"
	SendOriginal Permission = "send_original"
)

// Check must consult current permissions for the frozen project, document and
// route. Reader must read the pinned version, not the latest version.
type Check func(context.Context, Identity, Original, Preset, Permission) error
type Reader func(context.Context, Identity, Original) ([]byte, error)

// PrepareOriginal verifies the admission and current rights before returning
// bytes for the selected route. It neither reserves budget nor sends data.
func PrepareOriginal(ctx context.Context, accepted *Selection, digest string, who Identity, docID, route string, check Check, read Reader) ([]byte, error) {
	if accepted == nil || check == nil || read == nil || ctx.Err() != nil {
		return nil, ErrDenied
	}
	s, got, err := Freeze(accepted)
	if err != nil || digest != got || s.Identity != who || route != s.Preset.Route {
		return nil, ErrInvalid
	}
	var doc Original
	for _, candidate := range s.Originals {
		if candidate.ID == docID {
			doc = candidate
			break
		}
	}
	if doc.ID == "" {
		return nil, ErrInvalid
	}
	if check(ctx, who, doc, s.Preset, ReadOriginal) != nil || check(ctx, who, doc, s.Preset, SendOriginal) != nil || ctx.Err() != nil {
		return nil, ErrDenied
	}
	raw, err := read(ctx, who, doc)
	if err != nil {
		return nil, err
	}
	if hash(raw) != doc.SHA256 {
		return nil, ErrInvalid
	}
	if check(ctx, who, doc, s.Preset, SendOriginal) != nil || ctx.Err() != nil {
		return nil, ErrDenied
	}
	return raw, nil
}
