// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"github.com/hakobune8/arun/internal/rdad/rdadtest"

	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func TestInitialFirefoxRegistration(t *testing.T) {
	type object = map[string]any
	dir := rdadtest.PrivateTempDir(t)
	grant := filepath.Join(dir, "grant")
	write := func(name string, raw []byte) {
		t.Helper()
		if err := os.WriteFile(name, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(grant, []byte("{}"))
	root := grant + ".comparisons"
	blobs := filepath.Join(root, "blobs")
	if err := os.MkdirAll(blobs, 0o700); err != nil {
		t.Fatal(err)
	}
	encode := func(v any) []byte {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	put := func(raw []byte) string {
		digest := fmt.Sprintf("%x", sha256.Sum256(raw))
		write(filepath.Join(blobs, digest), raw)
		return digest
	}
	const a, b = "browser-work", "node-work"
	image := "image@sha256:" + strings.Repeat("1", 64)
	checks := []comparisonCheck{{"HTTP 200", verify.Pass}, {"Initial count is 0", verify.Pass}, {"One click increments to 1", verify.Fail}}
	row := comparisonRecord{WP: a, Stage: "initial", browserObservation: browserObservation{
		Commit: strings.Repeat("a", 40), ArtifactSHA256: put([]byte("original delivered artifact")), Image: image, VerifierSHA256: strings.Repeat("7", 64),
		OS: "linux", Arch: "arm64", Browser: "Firefox", BrowserVersion: "150.0", Status: verify.Fail, Checks: checks,
	}}
	browserSHA := strings.Repeat("3", 64)
	raw := encode(object{"schema": "pilot-firefox-census-witness/2", "stage": "initial", "commit": row.Commit, "artifactSHA256": row.ArtifactSHA256, "oracleSHA256": row.VerifierSHA256,
		"subject": object{"uid": "initial-pod", "imageID": "docker-pullable://" + image}, "result": object{"mode": "initial", "artifactSHA256": row.ArtifactSHA256,
			"browserVersion": row.BrowserVersion, "browserSHA256": browserSHA, "httpStatus": 200, "initialZero": true, "stayedZero": true, "observation": "observed-functional-failure"}})
	row.ReceiptSHA256 = put(raw)
	registration := put(encode(object{"commit": row.Commit, "image": image, "browser": object{"product": row.Browser, "version": row.BrowserVersion, "entrypointSHA256": browserSHA},
		"baseline": object{"initial": object{"record": object{"sha256": row.ReceiptSHA256}, "artifactSHA256": row.ArtifactSHA256, "podUID": "initial-pod", "result": "observed-functional-failure"}}}))
	imageInspection := put(encode(object{"repoDigest": image, "architecture": row.Arch, "os": row.OS}))
	row.Evidence = []string{registration, imageInspection}
	pkg := rdad.Package{ID: a, BaseSHA: row.Commit, Capabilities: []string{"browser:firefox"}, Contract: verify.Contract{TargetOS: "linux"}}
	other := pkg
	other.ID = b
	other.Capabilities = []string{"engine:codex"}
	cfg := rdadConfig{Plan: rdad.Plan{Packages: []rdad.Package{pkg, other}}}
	state := rdad.State{PlanSHA256: strings.Repeat("9", 64), Work: map[string]*rdad.Work{a: {ID: a}, b: {ID: b}}}
	publish := func(record comparisonRecord) {
		otherRow := record
		otherRow.WP = b
		write(filepath.Join(root, "index.json"), encode(object{"planSHA256": state.PlanSHA256, "work": object{
			a: object{"initial": put(encode(record))}, b: object{"initial": put(encode(otherRow))},
		}}))
	}
	publish(row)
	pairs := browserComparisons(grant, &cfg, &state)
	if pairs[a].Initial == nil || pairs[a].Initial.Status != verify.Fail || pairs[a].Candidate != nil {
		t.Fatal("registered initial failure not shown alongside missing final result")
	}
	if _, ok := pairs[b]; ok {
		t.Fatal("Firefox baseline shown on a different task sharing the same commit")
	}
	for _, tc := range []struct {
		name   string
		change func(*comparisonRecord)
	}{
		{"architecture", func(r *comparisonRecord) { r.Arch = "amd64" }},
		{"browser", func(r *comparisonRecord) { r.Browser = "Chromium" }},
		{"initial check", func(r *comparisonRecord) { r.Checks[1].Status = verify.Fail }},
		{"increment check", func(r *comparisonRecord) { r.Checks[2].Status = verify.Pass }},
		{"check name", func(r *comparisonRecord) { r.Checks[0].Name = "An unrelated assertion" }},
		{"registration omitted", func(r *comparisonRecord) { r.Evidence = []string{imageInspection} }},
		{"attempt on baseline", func(r *comparisonRecord) { r.ExecutionID = "some-attempt" }},
		{"relabelled artifact", func(r *comparisonRecord) { r.ArtifactSHA256 = put([]byte("another artifact")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := row
			changed.Checks = slices.Clone(row.Checks)
			tc.change(&changed)
			publish(changed)
			if got := browserComparisons(grant, &cfg, &state)[a]; got.Initial != nil {
				t.Fatal("displayed contradicted baseline")
			}
		})
	}
	publish(row)
	file := filepath.Join(blobs, row.ArtifactSHA256)
	if err := os.Rename(file, file+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file+".original", file); err != nil {
		t.Fatal(err)
	}
	if got := browserComparisons(grant, &cfg, &state)[a]; got.Initial != nil {
		t.Fatal("displayed symlinked evidence")
	}
}
