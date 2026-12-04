// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

// Package verifylink exchanges immutable verification jobs and signed evidence.
package verifylink

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

const Version = 1

// Older workers reject lookup frames before creating a job.
const lookupVersion = 2
const MaxFrameBytes = 32 << 20

type Job struct {
	Version  int
	Request  verify.Request
	Contract verify.Contract
	Pack     []byte
	ReadOnly bool `json:",omitempty"`
}

// JobID intentionally excludes Git's transfer encoding. Repacking the same
// commit must recover the same verification attempt.
func JobID(j *Job) (string, error) {
	version := j.Version
	if version == lookupVersion && j.ReadOnly {
		version = Version
	}
	identity := struct {
		Version  int
		Request  verify.Request
		Contract verify.Contract
	}{version, j.Request, j.Contract}
	b, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

type Payload struct {
	Raw     []byte `json:"-"` // Original authenticated envelope for authorized download.
	Version int
	JobID   string
	Result  verify.Result
	Files   map[string][]byte
}

type Envelope struct {
	Payload   []byte
	Signature []byte
}
