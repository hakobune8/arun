//go:build linux && arun_evidence_integration

// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/json"
	"os"
	"testing"
)

// Explicit integration entry point for the separately authorized V-01 service window.
func TestWP01ApprovedServices(t *testing.T) {
	path := os.Getenv("ARUN_WP01_SERVICE_FIXTURE")
	if path == "" {
		t.Fatal("supply the operator fixture for the approved isolated service window")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("cannot read operator fixture")
	}
	var fixture evidenceServiceFixture
	if json.Unmarshal(raw, &fixture) != nil || fixture.Phase == "" || !fixture.Archive.valid() || fixture.Archive.Generation != 1 || fixture.Archive.RepositoryID != 0 || fixture.Archive.Operator != "owner" || fixture.Verifier.Validate() != nil {
		t.Fatal("invalid isolated project or verifier configuration")
	}
	exerciseArchivedProjects(t, &fixture)
}
