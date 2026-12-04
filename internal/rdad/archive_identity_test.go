// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import "testing"

// A shared verification worker signs the execution ID. Even byte-identical
// plans and candidate commits from two registrations must produce distinct jobs.
func TestArchivedAttemptBindsProjectAndGeneration(t *testing.T) {
	const plan = "same-plan"
	id := func(project string, generation int64) string {
		c := Controller{ProjectID: project, EvidenceGeneration: generation, planSHA: plan}
		return c.attemptID("", "WP-01", 1)
	}
	base, _ := fingerprint([]any{plan, "WP-01", 1})
	if id("alpha", 0) != "exec-"+base[:32] || id("beta", 0) != id("alpha", 0) {
		t.Fatal("legacy execution identity changed")
	}
	seen := map[string]bool{}
	for _, scope := range []struct {
		project    string
		generation int64
	}{{"alpha", 1}, {"beta", 1}, {"alpha", 2}} {
		value := id(scope.project, scope.generation)
		if value == id(scope.project, 0) || seen[value] || value != id(scope.project, scope.generation) {
			t.Fatalf("execution identity conflict for %+v", scope)
		}
		seen[value] = true
	}
}
