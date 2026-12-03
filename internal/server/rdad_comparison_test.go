// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"github.com/hakobune8/arun/internal/rdad/rdadtest"

	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

func TestRDADSignedBrowserComparison(t *testing.T) {
	type object = map[string]any
	encode := func(v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	hash := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	write := func(path string, b []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir := rdadtest.PrivateTempDir(t)
	grant := filepath.Join(dir, "grant.json")
	write(grant, []byte("{}"))
	sidecar := grant + ".comparisons"
	put := func(b []byte) string {
		digest := hash(b)
		write(filepath.Join(sidecar, "blobs", digest), b)
		return digest
	}
	const wp = "browser-work"
	req := verify.Request{Commit: strings.Repeat("c", 40), AttemptID: "exec-browser", ExecutionID: "exec-browser"}
	row := browserObservation{
		Commit: req.Commit, ExecutionID: req.ExecutionID, ArtifactSHA256: put([]byte("<!doctype html><p>Counter</p>")),
		VerifierSHA256: hash([]byte("verifier binary")), Image: "registry.example/browser@sha256:" + hash([]byte("browser image")), OS: "linux", Arch: "arm64",
		Browser: "Firefox", BrowserVersion: "Mozilla Firefox 128.0", Status: verify.Pass,
		Checks: []comparisonCheck{{"HTTP 200", verify.Pass}, {"Initial count is 0", verify.Pass}, {"One click increments to 1", verify.Pass}},
	}
	browserBinary := hash([]byte("browser binary"))
	witness := put(encode(object{
		"request":    object{"kind": "browser", "stage": "fixed", "commit": row.Commit, "artifactSHA256": row.ArtifactSHA256, "podUID": "pod-test"},
		"definition": object{"sha256": hash([]byte("oracle"))},
		"witness": object{"schema": "pilot-firefox-census-witness/2", "stage": "fixed", "commit": row.Commit, "artifactSHA256": row.ArtifactSHA256,
			"assertionsPassed": true, "oracleSHA256": hash([]byte("oracle")), "subject": object{"uid": "pod-test", "imageID": "docker-pullable://" + row.Image},
			"result": object{"mode": "fixed", "artifactSHA256": row.ArtifactSHA256, "browserVersion": row.BrowserVersion, "browserSHA256": browserBinary, "httpStatus": 200,
				"initialZero": true, "changedToOne": true, "assertionsPassed": true, "observation": "observed-functional-pass"}},
	}))
	receipt := encode(object{"task": "A", "commit": row.Commit, "verifierSHA256": row.VerifierSHA256,
		"artifactSHA256": row.ArtifactSHA256, "image": row.Image, "disposition": "candidate-passed",
		"witnesses": []object{{"path": "firefox-candidate.json", "sha256": witness}}})
	row.ReceiptSHA256 = put(receipt)
	condition := verify.Condition{ID: "browser", Path: "independent/browser.json", VerifierSHA256: row.VerifierSHA256}
	contract := verify.Contract{Version: "v1", TargetOS: row.OS, Conditions: []verify.Condition{condition}}
	cd, err := verify.ContractDigest(contract)
	if err != nil {
		t.Fatal(err)
	}
	var exit int
	now := time.Now().UTC()
	report := encode(verify.BehaviorReport{ID: condition.ID, Commit: row.Commit, ContractSHA256: cd, VerifierSHA256: row.VerifierSHA256, TargetOS: row.OS,
		ObservedAt: now, ExitCode: &exit, Diagnostic: "independent receipt SHA256 " + row.ReceiptSHA256})
	m := verify.Manifest{Request: req, ContractVersion: contract.Version, ContractSHA256: cd, TargetOS: row.OS, ActualOS: row.OS, Arch: row.Arch, ObservedAt: now, Status: verify.Pass,
		Conditions: []verify.ConditionResult{{ID: condition.ID, Path: condition.Path, ExpectedSHA256: condition.SHA256, VerifierSHA256: row.VerifierSHA256, ArtifactSHA256: hash(report), Status: verify.Pass}},
		Outputs:    []verify.Output{{Path: condition.Path, SHA256: hash(report)}}}
	row.ManifestSHA256 = hash(encode(m))
	result := verify.Result{Status: verify.Pass, Manifest: m, ManifestSHA256: row.ManifestSHA256}
	indexRow := put(encode(comparisonRecord{WP: wp, Stage: "candidate", browserObservation: row, Evidence: []string{witness}}))
	planSHA := hash([]byte("plan"))
	write(filepath.Join(sidecar, "index.json"), encode(object{"planSHA256": planSHA, "work": object{wp: object{"candidate": indexRow}}}))
	jobID, err := verifylink.JobID(&verifylink.Job{Version: verifylink.Version, Request: req, Contract: contract})
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pkg := rdad.Package{ID: wp, Capabilities: []string{"browser:firefox"}, Contract: contract}
	cfg := rdadConfig{Directory: filepath.Join(dir, "runtime"), Plan: rdad.Plan{Packages: []rdad.Package{pkg}},
		IndependentVerifier: &verifylink.Config{TargetOS: row.OS, PublicKey: hex.EncodeToString(pub), Executable: filepath.Join(dir, "must-never-launch")}}
	signedPath := filepath.Join(cfg.Directory, "evidence", "independent", cfg.IndependentVerifier.PublicKey, jobID, "receipt.json")
	payload := encode(verifylink.Payload{Version: verifylink.Version, JobID: jobID, Result: result, Files: map[string][]byte{"blobs/" + hash(report): report}})
	env := verifylink.Envelope{Payload: payload, Signature: ed25519.Sign(priv, payload)}
	signed := encode(env)
	write(signedPath, signed)
	work := &rdad.Work{ID: wp, Attempts: []rdad.Attempt{{ID: req.ExecutionID, Number: 1, Terminated: true, CandidateSHA: row.Commit, Verification: &result}}}
	state := rdad.State{PlanSHA256: planSHA, Work: map[string]*rdad.Work{wp: work}}
	read := func() comparisonPair { return browserComparisons(grant, &cfg, &state)[wp] }
	if got := read(); got.Initial != nil || !reflect.DeepEqual(got.Candidate, &row) {
		t.Fatalf("valid signed candidate: got %+v", got.Candidate)
	}
	t.Run("actor without package", func(t *testing.T) {
		hidden := rdad.State{PlanSHA256: planSHA}
		if _, ok := browserComparisons(grant, &cfg, &hidden)[wp]; ok {
			t.Fatal("hidden work was disclosed")
		}
	})
	t.Run("changed signature", func(t *testing.T) {
		env.Signature[0] ^= 1
		write(signedPath, encode(env))
		t.Cleanup(func() { write(signedPath, signed) })
		if read().Candidate != nil {
			t.Fatal("accepted altered signature")
		}
	})
	t.Run("changed independent receipt", func(t *testing.T) {
		path := filepath.Join(sidecar, "blobs", row.ReceiptSHA256)
		write(path, append(append([]byte{}, receipt...), ' '))
		t.Cleanup(func() { write(path, receipt) })
		if read().Candidate != nil {
			t.Fatal("accepted changed receipt bytes")
		}
	})
	t.Run("mislabelled browser check", func(t *testing.T) {
		altered := row
		altered.Checks = append([]comparisonCheck(nil), row.Checks...)
		altered.Checks[2].Status = verify.Fail
		invalid := put(encode(comparisonRecord{WP: wp, Stage: "candidate", browserObservation: altered, Evidence: []string{witness}}))
		path := filepath.Join(sidecar, "index.json")
		write(path, encode(object{"planSHA256": planSHA, "work": object{wp: object{"candidate": invalid}}}))
		t.Cleanup(func() {
			write(path, encode(object{"planSHA256": planSHA, "work": object{wp: object{"candidate": indexRow}}}))
		})
		if read().Candidate != nil {
			t.Fatal("accepted a displayed check contradicting Firefox")
		}
	})

	t.Run("different recorded manifest", func(t *testing.T) {
		result.ManifestSHA256 = hash([]byte("another manifest"))
		t.Cleanup(func() { result.ManifestSHA256 = row.ManifestSHA256 })
		if read().Candidate != nil {
			t.Fatal("accepted manifest from another execution")
		}
	})
}
