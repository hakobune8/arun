// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package verifylink

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

// ReadBehaviorReport reads only the retained, signed receipt. Displaying a result
// must never start another verification, including on a cache miss.
func (c *Client) ReadBehaviorReport(contract verify.Contract, req verify.Request, manifest, verifier, diagnostic string) (verify.BehaviorReport, error) {
	var zero verify.BehaviorReport
	j := &Job{Version: Version, Request: req, Contract: contract}
	dir, err := c.location(j)
	if err != nil {
		return zero, err
	}
	raw, err := readEnvelope(dir)
	if err != nil {
		return zero, err
	}
	payload, err := c.authenticate(j, raw)
	if err != nil {
		return zero, err
	}
	result := payload.Result
	data, err := json.Marshal(result.Manifest)
	sum := sha256.Sum256(data)
	if err != nil || hex.EncodeToString(sum[:]) != manifest || result.ManifestSHA256 != manifest || (result.Status != verify.Pass && result.Status != verify.Fail) {
		return zero, errors.New("signed manifest differs from recorded verification")
	}
	for _, row := range result.Manifest.Conditions {
		authorized := slices.ContainsFunc(contract.Conditions, func(condition verify.Condition) bool {
			return condition.ID == row.ID && condition.Path == row.Path && condition.VerifierSHA256 == verifier && condition.SHA256 == row.ExpectedSHA256
		})
		if !authorized || row.VerifierSHA256 != verifier || (row.Status != verify.Pass && row.Status != verify.Fail) {
			continue
		}
		blob := payload.Files["blobs/"+row.ArtifactSHA256]
		sum = sha256.Sum256(blob)
		var report verify.BehaviorReport
		if len(blob) == 0 || hex.EncodeToString(sum[:]) != row.ArtifactSHA256 || json.Unmarshal(blob, &report) != nil ||
			report.ID != row.ID || report.Commit != req.Commit || report.ContractSHA256 != result.Manifest.ContractSHA256 ||
			report.VerifierSHA256 != verifier || report.TargetOS != contract.TargetOS || report.ObservedAt.IsZero() ||
			report.ExitCode == nil || (*report.ExitCode == 0) != (row.Status == verify.Pass) || *report.ExitCode < 0 || *report.ExitCode > 255 || report.Diagnostic != diagnostic {
			continue
		}
		return report, nil
	}
	return zero, errors.New("matching signed behavior report unavailable")
}
