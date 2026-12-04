// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"github.com/hakobune8/arun/internal/rdad/protectedfs"

	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

// Verifier-owned sidecar, separate from the execution grant and its immutable
// plan. An atomic index update publishes content-addressed original files.
type comparisonIndex struct {
	PlanSHA256 string `json:"planSHA256"`
	Work       map[string]struct {
		Initial   string `json:"initial"`
		Candidate string `json:"candidate"`
	} `json:"work"`
}
type comparisonCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}
type browserObservation struct {
	Commit         string            `json:"commit"`
	ArtifactSHA256 string            `json:"artifactSHA256"`
	Image          string            `json:"image"`
	VerifierSHA256 string            `json:"verifierSHA256"`
	OS             string            `json:"os"`
	Arch           string            `json:"arch"`
	Browser        string            `json:"browser"`
	BrowserVersion string            `json:"browserVersion"`
	Status         string            `json:"status"`
	ReceiptSHA256  string            `json:"receiptSHA256"`
	Checks         []comparisonCheck `json:"checks"`
	ExecutionID    string            `json:"executionID,omitempty"`
	ManifestSHA256 string            `json:"manifestSHA256,omitempty"`
}
type comparisonRecord struct {
	browserObservation
	WP       string   `json:"wp"`
	Stage    string   `json:"stage"`
	Evidence []string `json:"evidenceSHA256"`
}
type comparisonPair struct {
	Initial   *browserObservation `json:"initial,omitempty"`
	Candidate *browserObservation `json:"candidate,omitempty"`
}
type comparisonState struct {
	EvidenceArchived bool `json:"evidenceArchived,omitempty"`
	*rdad.State
	Comparisons map[string]comparisonPair `json:"comparisons,omitempty"`
}

func privateComparisonDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && protectedfs.Private(path, info)
}
func comparisonBlob(dir, digest string, limit int64) []byte {
	if !isWorkerDigest(digest) {
		return nil
	}
	data, err := readWorkerRecord(filepath.Join(dir, digest), limit)
	sum := sha256.Sum256(data)
	if err != nil || hex.EncodeToString(sum[:]) != digest {
		return nil
	}
	return data
}

// The original browser witness is separate from its presentation manifest.
type firefoxWitness struct {
	Schema, Stage, Commit, ArtifactSHA256, OracleSHA256 string
	Subject                                             struct{ UID, ImageID string }
	Result                                              struct {
		Mode, ArtifactSHA256, BrowserVersion, BrowserSHA256, Observation, Error string
		HTTPStatus                                                              *int
		InitialZero, StayedZero, ChangedToOne                                   *bool
	}
}

func checkStatus(value *bool) string {
	if value == nil {
		return "Unavailable"
	}
	if *value {
		return verify.Pass
	}
	return verify.Fail
}

func (w *firefoxWitness) matches(row *comparisonRecord, stage string) bool {
	r := &w.Result
	if w.Schema != "pilot-firefox-census-witness/2" || w.Stage != stage || r.Mode != stage ||
		w.Subject.UID == "" || strings.TrimPrefix(w.Subject.ImageID, "docker-pullable://") != row.Image ||
		w.Commit != row.Commit || w.ArtifactSHA256 != row.ArtifactSHA256 || r.ArtifactSHA256 != row.ArtifactSHA256 ||
		r.BrowserVersion != row.BrowserVersion || !isWorkerDigest(r.BrowserSHA256) {
		return false
	}
	var httpOK *bool
	if r.HTTPStatus != nil {
		ok := *r.HTTPStatus == 200
		httpOK = &ok
	}
	increment := r.ChangedToOne
	stayed := r.StayedZero != nil && *r.StayedZero
	// In a fixed run Firefox can time out waiting for the transition after rendering zero.
	timedOut := stage == "fixed" && httpOK != nil && *httpOK && r.InitialZero != nil && *r.InitialZero &&
		strings.HasPrefix(r.Error, "page.waitForFunction: Timeout ") && strings.HasSuffix(r.Error, "ms exceeded.")
	if stayed || timedOut {
		if increment != nil && *increment {
			return false
		}
		no := false
		increment = &no
	}
	checks := []comparisonCheck{
		{"HTTP 200", checkStatus(httpOK)}, {"Initial count is 0", checkStatus(r.InitialZero)}, {"One click increments to 1", checkStatus(increment)},
	}
	return slices.Equal(checks, row.Checks)
}

type candidateBrowserReceipt struct {
	Task, Commit, ArtifactSHA256, VerifierSHA256, Image, Disposition string
	Witnesses                                                        []struct{ SHA256 string }
}

func initialBrowser(row *comparisonRecord, raw []byte, evidence map[string][]byte, pkg *rdad.Package) bool {
	var w firefoxWitness
	if row.Commit != pkg.BaseSHA || row.ExecutionID != "" || row.ManifestSHA256 != "" ||
		json.Unmarshal(raw, &w) != nil || w.OracleSHA256 != row.VerifierSHA256 || !w.matches(row, "initial") {
		return false
	}
	outcome := "observed-functional-failure"
	if row.Status == verify.Pass {
		outcome = "observed-functional-pass"
	}
	if w.Result.Observation != outcome {
		return false
	}
	// Match the recorded image inspection and the pre-dispatch browser registration
	// to the exact raw witness, browser binary and artifact that produced this row.
	var imageOK, registrationOK bool
	for _, blob := range evidence {
		var image struct{ RepoDigest, Architecture, OS string }
		if json.Unmarshal(blob, &image) == nil && image.RepoDigest == row.Image && image.OS == row.OS && image.Architecture == row.Arch {
			imageOK = true
		}
		var reg struct {
			Commit, Image string
			Browser       struct{ Product, Version, EntrypointSHA256 string }
			Baseline      struct {
				Initial struct {
					Record                         struct{ SHA256 string }
					ArtifactSHA256, PodUID, Result string
				}
			}
		}
		if json.Unmarshal(blob, &reg) == nil && reg.Commit == row.Commit && reg.Image == row.Image &&
			reg.Browser.Product == row.Browser && reg.Browser.Version == row.BrowserVersion && reg.Browser.EntrypointSHA256 == w.Result.BrowserSHA256 &&
			reg.Baseline.Initial.Record.SHA256 == row.ReceiptSHA256 && reg.Baseline.Initial.ArtifactSHA256 == row.ArtifactSHA256 &&
			reg.Baseline.Initial.PodUID == w.Subject.UID && reg.Baseline.Initial.Result == outcome {
			registrationOK = true
		}
	}
	return imageOK && registrationOK
}

func candidateBrowser(row *comparisonRecord, raw []byte, evidence map[string][]byte, pkg *rdad.Package, work *rdad.Work, cfg *rdadConfig) bool {
	var src candidateBrowserReceipt
	if json.Unmarshal(raw, &src) != nil || src.Task != "A" || src.Commit != row.Commit || src.ArtifactSHA256 != row.ArtifactSHA256 ||
		src.VerifierSHA256 != row.VerifierSHA256 || src.Image != row.Image || cfg.IndependentVerifier == nil || len(work.Attempts) == 0 {
		return false
	}
	var seen bool
	for _, file := range src.Witnesses {
		blob, ok := evidence[file.SHA256]
		if !ok {
			return false
		}
		var wrapper struct {
			Request struct{ Kind, Stage, Commit, ArtifactSHA256, PodUID string }
			Witness firefoxWitness
		}
		if json.Unmarshal(blob, &wrapper) != nil || wrapper.Request.Kind != "browser" || wrapper.Request.Stage != "fixed" {
			continue
		}
		r, w := &wrapper.Request, &wrapper.Witness
		if seen || r.Commit != row.Commit || r.ArtifactSHA256 != row.ArtifactSHA256 || r.PodUID != w.Subject.UID || !w.matches(row, "fixed") {
			return false
		}
		seen = true
	}
	disposition := "candidate-failed"
	if row.Status == verify.Pass {
		disposition = "candidate-passed"
	}
	if !seen || src.Disposition != disposition {
		return false
	}
	a := &work.Attempts[len(work.Attempts)-1]
	if !a.Terminated || a.ID != row.ExecutionID || a.CandidateSHA != row.Commit {
		return false
	}
	contract, res, req, ok := rdad.CurrentVerification(pkg, work)
	if !ok || req.ExecutionID != a.ID || req.Commit != row.Commit || res.ManifestSHA256 != row.ManifestSHA256 ||
		res.Status != row.Status || res.Manifest.Arch != row.Arch || res.Manifest.ActualOS != row.OS {
		return false
	}
	client := verifylink.Client{Config: *cfg.IndependentVerifier, Store: filepath.Join(cfg.Directory, "evidence", "independent")}
	report, err := client.ReadBehaviorReport(contract, req, row.ManifestSHA256, row.VerifierSHA256, "independent receipt SHA256 "+row.ReceiptSHA256)
	return err == nil && (*report.ExitCode == 0) == (row.Status == verify.Pass)
}

func browserRow(dir, stage, id string, pkg *rdad.Package, work *rdad.Work, cfg *rdadConfig) *browserObservation {
	var row comparisonRecord
	if json.Unmarshal(comparisonBlob(dir, id, 64<<10), &row) != nil || row.WP != pkg.ID || row.Stage != stage {
		return nil
	}
	image, hash, ok := strings.Cut(row.Image, "@sha256:")
	if !ok || image == "" || !isWorkerDigest(hash) || !isWorkerDigest(row.VerifierSHA256) || row.OS != pkg.Contract.TargetOS || row.Arch == "" ||
		row.Browser != "Firefox" || row.BrowserVersion == "" || (row.Status != verify.Pass && row.Status != verify.Fail) ||
		len(row.Checks) != 3 || len(row.Evidence) == 0 || len(row.Evidence) > 32 || comparisonBlob(dir, row.ArtifactSHA256, 1<<20) == nil {
		return nil
	}
	source := comparisonBlob(dir, row.ReceiptSHA256, 1<<20)
	if source == nil {
		return nil
	}
	evidence := make(map[string][]byte, len(row.Evidence))
	for _, digest := range row.Evidence {
		blob := comparisonBlob(dir, digest, 1<<20)
		if blob == nil || evidence[digest] != nil {
			return nil
		}
		evidence[digest] = blob
	}
	if stage == "initial" && initialBrowser(&row, source, evidence, pkg) ||
		stage == "candidate" && candidateBrowser(&row, source, evidence, pkg, work, cfg) {
		return &row.browserObservation
	}
	return nil
}

func browserComparisons(grant string, cfg *rdadConfig, state *rdad.State) map[string]comparisonPair {
	out := map[string]comparisonPair{}
	for i := range cfg.Plan.Packages {
		pkg := &cfg.Plan.Packages[i]
		if state.Work[pkg.ID] != nil && slices.Contains(pkg.Capabilities, "browser:firefox") {
			out[pkg.ID] = comparisonPair{}
		}
	}
	if len(out) == 0 {
		return nil
	}
	grantPath, err := rdadRealPath(grant)
	if err != nil {
		return out
	}
	root := grantPath + ".comparisons"
	for _, other := range []string{cfg.Directory, cfg.Repository, cfg.NativeDirectory, cfg.CodexDirectory, cfg.OutputsDirectory, cfg.ProposalDirectory} {
		if other != "" && (rdadWithin(root, other) || rdadWithin(other, root)) {
			return out
		}
	}
	blobs := filepath.Join(root, "blobs")
	if !privateComparisonDir(root) || !privateComparisonDir(blobs) {
		return out
	}
	raw, err := readWorkerRecord(filepath.Join(root, "index.json"), 128<<10)
	var index comparisonIndex
	if err != nil || json.Unmarshal(raw, &index) != nil || index.PlanSHA256 != state.PlanSHA256 {
		return out
	}
	for i := range cfg.Plan.Packages {
		pkg := &cfg.Plan.Packages[i]
		if _, visible := out[pkg.ID]; !visible {
			continue
		}
		spec, found := index.Work[pkg.ID]
		if !found {
			continue
		}
		work := state.Work[pkg.ID]
		out[pkg.ID] = comparisonPair{Initial: browserRow(blobs, "initial", spec.Initial, pkg, work, cfg),
			Candidate: browserRow(blobs, "candidate", spec.Candidate, pkg, work, cfg)}
	}
	return out
}
