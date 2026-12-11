// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestFrozenVersionsAndCurrentAuthority(t *testing.T) {
	old := []byte("合成資料・受付時")
	s := Selection{
		Identity:    Identity{Project: "fixture-alpha", Generation: 1},
		IssueSHA256: strings.Repeat("a", 64),
		BundleID:    "requirements", BundleVersion: "1",
		Originals: []Original{{ID: "spec", Version: "1", SHA256: hash(old), Source: "fixture:spec"}},
		Preset:    Preset{ID: "default", Version: "1", Route: "fixture", Deployment: "model-1", LimitMicros: 100},
	}
	frozen, digest, err := Freeze(&s)
	if err != nil {
		t.Fatal(err)
	}
	// Add a new Bundle, original and preset version after the old intake.
	s.BundleVersion, s.Originals[0].Version, s.Preset.Version, s.Preset.Deployment = "2", "2", "2", "model-2"
	next, nextDigest, err := Freeze(&s)
	if err != nil || nextDigest == digest || next.BundleVersion != "2" {
		t.Fatalf("version change not distinguished: %v", err)
	}
	raw, err := json.Marshal(&frozen)
	if err != nil {
		t.Fatal(err)
	}
	var replay Selection
	if err := json.Unmarshal(raw, &replay); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		condition string
		want      error
		wantReads int
	}{
		{name: "replayed intake", wantReads: 1},
		{name: "permission revoked before read", condition: "read", want: ErrDenied},
		{name: "send denied before read", condition: "send", want: ErrDenied},
		{name: "send revoked during read", condition: "concurrent", want: ErrDenied, wantReads: 1},
		{name: "different project with same document", condition: "other", want: ErrInvalid},
		{name: "different registration generation", condition: "generation", want: ErrInvalid},
		{name: "other route", condition: "route", want: ErrInvalid},
		{name: "replacement original", condition: "replacement", want: ErrInvalid, wantReads: 1},
		{name: "different selection under old digest", condition: "selection", want: ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			who, route, accepted := replay.Identity, replay.Preset.Route, &replay
			switch tc.condition {
			case "other":
				who.Project = "fixture-beta"
			case "generation":
				who.Generation++
			case "route":
				route = "fixture-other"
			case "selection":
				accepted = &next
			}
			check := func(_ context.Context, got Identity, doc Original, preset Preset, permission Permission) error {
				if got != replay.Identity || doc.Version != "1" || preset.Version != "1" || preset.Deployment != "model-1" {
					t.Fatal("lost admitted version or project")
				}
				if tc.condition == "read" && permission == ReadOriginal ||
					tc.condition == "send" && permission == SendOriginal ||
					tc.condition == "concurrent" && permission == SendOriginal && reads > 0 {
					return ErrDenied
				}
				return nil
			}
			read := func(_ context.Context, project Identity, doc Original) ([]byte, error) {
				reads++
				if project != replay.Identity || doc.Version != "1" {
					t.Fatal("did not read the admitted version")
				}
				if tc.condition == "replacement" {
					return []byte("合成資料・新版"), nil
				}
				return old, nil
			}
			got, err := PrepareOriginal(context.Background(), accepted, digest, who, "spec", route, check, read)
			if !errors.Is(err, tc.want) || reads != tc.wantReads {
				t.Fatalf("reads=%d, err=%v; want reads=%d, err=%v", reads, err, tc.wantReads, tc.want)
			}
			if tc.want != nil && got != nil || tc.want == nil && !bytes.Equal(got, old) {
				t.Fatalf("unexpected returned original: %q", got)
			}
		})
	}
}

func TestWP02ModelProfileSurvivesFreeze(t *testing.T) {
	profile := ModelProfile{GatewayID: "gateway", Model: "alias", ModelVersion: "model-v1", HarnessVersion: "harness-v1",
		DataClass: "synthetic", Currency: "USD", ContextTokens: 12, InputTokens: 8, OutputTokens: 4,
		TimeoutSeconds: 2, MaxSeconds: 5, MaxCalls: 1, MaxAttempts: 1}
	s := Selection{Identity: Identity{Project: "fixture", Generation: 1}, IssueSHA256: hash(nil), BundleID: "bundle", BundleVersion: "1",
		Preset: Preset{ID: "preset", Version: "1", Route: "fixture", Deployment: "model", LimitMicros: 100, Profile: &profile}}
	frozen, digest, err := Freeze(&s)
	if err != nil {
		t.Fatal(err)
	}
	profile.DataClass = "other-class"
	if !frozen.Preset.Profile.Valid() || frozen.Preset.Profile.DataClass != "synthetic" || frozen.Preset.Equal(&s.Preset) {
		t.Fatal("the approved profile retained a mutable alias to the caller's settings")
	}
	raw, err := json.Marshal(&frozen)
	if err != nil {
		t.Fatal(err)
	}
	var saved Selection
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	_, restored, err := Freeze(&saved)
	if err != nil || restored != digest || !saved.Preset.Equal(&frozen.Preset) {
		t.Fatal("the profile or admission digest changed after persistence")
	}
}
