// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package verifylink

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

// SignedReceipt returns the original envelope, including all signed artifacts.
func (c *Client) SignedReceipt(contract verify.Contract, request verify.Request) ([]byte, error) {
	dir, err := c.location(&Job{Version: Version, Contract: contract, Request: request})
	if err != nil {
		return nil, err
	}
	return readEnvelope(dir)
}

// OpenReceipt verifies the archive independently of the worker and its local cache.
func OpenReceipt(pin string, contract verify.Contract, req verify.Request, manifest string, raw []byte) (Payload, error) {
	var zero Payload
	p, err := authenticateReceipt(pin, contract.TargetOS, &Job{Version: Version, Contract: contract, Request: req}, raw)
	if err != nil {
		return zero, err
	}
	m := p.Result.Manifest
	body, err := json.Marshal(m)
	sum := sha256.Sum256(body)
	if err != nil || manifest != hex.EncodeToString(sum[:]) || p.Result.ManifestSHA256 != manifest || !bytes.Equal(body, p.Files["manifests/"+manifest+".json"]) || m.Verifier == "" || m.ObservedAt.IsZero() || len(m.Conditions) != len(contract.Conditions) {
		return zero, errors.New("signed verification manifest differs")
	}
	if p.Result.Status == verify.Fail {
		if err := CheckSignedFailure(pin, contract, req, raw, manifest); err != nil {
			return zero, err
		}
	} else if p.Result.Status != verify.Pass || m.ExitCode != 0 {
		return zero, errors.New("incomplete verification")
	}
	matches := func(digest string) bool {
		b, ok := p.Files["blobs/"+digest]
		h := sha256.Sum256(b)
		return ok && digest == hex.EncodeToString(h[:])
	}
	conditions := make(map[string]verify.Condition, len(contract.Conditions))
	for _, c := range contract.Conditions {
		conditions[c.ID] = c
	}
	for _, r := range m.Conditions {
		c, ok := conditions[r.ID]
		if !ok || r.Path != c.Path || r.VerifierSHA256 != c.VerifierSHA256 || r.ExpectedSHA256 != c.SHA256 || (r.Status != verify.Pass && (r.Status != verify.Fail || m.Status != verify.Fail)) || (r.Status == verify.Pass && !verify.MatchesPassed(c, &r)) || (r.ArtifactSHA256 != "" && !matches(r.ArtifactSHA256)) {
			return zero, errors.New("signed evidence condition differs")
		}
		delete(conditions, r.ID)
	}
	for _, o := range m.Outputs {
		if !matches(o.SHA256) {
			return zero, errors.New("signed output differs")
		}
	}
	p.Raw = raw
	return p, nil
}
