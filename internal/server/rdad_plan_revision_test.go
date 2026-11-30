// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
)

func TestProjectRevisionEnvironmentAuthorization(t *testing.T) {
	binary, draft := strings.Repeat("a", 64), strings.Repeat("b", 64)
	cfg, path, worker := registeredNativeFixture(t, binary)
	project := projectSpec{projectName: projectName{ID: "a"}, Config: path}
	binding := bindingFor(&project, &cfg)
	s := (&Server{}).phaseServer(&binding)
	permit := planRevisionEnvironment{ProjectID: "a", WP: recoveryWP, FromEngine: "uninstalled", DraftDigest: draft, ID: "registered-native", Engine: "native", Worker: worker.Worker, BinarySHA256: binary}
	read := func(signedEnvironment string) *rdad.RevisionEnvironment {
		env, _ := s.revisionEnvironment("a", recoveryWP, "uninstalled", draft, signedEnvironment)
		return env
	}
	regPath := filepath.Join(cfg.NativeDirectory, "worker.json")
	saveRecoveryJSON(t, regPath, worker)
	cfg.PlanRevisionEnvironments = []planRevisionEnvironment{permit}
	saveRecoveryJSON(t, path, cfg)
	if env := read(""); env == nil || env.BinarySHA256 != binary || env.Worker != worker.Worker {
		t.Fatalf("matching registered target unavailable: %+v", env)
	}
	for _, mutation := range []func(*planRevisionEnvironment){
		func(p *planRevisionEnvironment) { p.ProjectID = "b" }, func(p *planRevisionEnvironment) { p.WP = "WP-02" },
		func(p *planRevisionEnvironment) { p.FromEngine = "codex" }, func(p *planRevisionEnvironment) { p.DraftDigest = strings.Repeat("c", 64) },
		func(p *planRevisionEnvironment) { p.BinarySHA256 = strings.Repeat("d", 64) }, func(p *planRevisionEnvironment) { p.Worker = "other" },
	} {
		changed := permit
		mutation(&changed)
		cfg.PlanRevisionEnvironments = []planRevisionEnvironment{changed}
		saveRecoveryJSON(t, path, cfg)
		if read("") != nil {
			t.Errorf("matched changed scope: %+v", changed)
		}
	}
	cfg.PlanRevisionEnvironments = []planRevisionEnvironment{permit, permit}
	saveRecoveryJSON(t, path, cfg)
	if read("") != nil {
		t.Fatal("ambiguous target accepted")
	}
	cfg.PlanRevisionEnvironments = []planRevisionEnvironment{permit}
	saveRecoveryJSON(t, path, cfg)
	template := permit
	template.DraftDigest = ""
	cfg.PlanRevisionEnvironments = []planRevisionEnvironment{template}
	saveRecoveryJSON(t, path, cfg)
	if read("") != nil || read("other") != nil || read(permit.ID) == nil {
		t.Fatal("standing permission must match an exact target named by the signed draft")
	}
	cfg.PlanRevisionEnvironments = []planRevisionEnvironment{template, permit}
	saveRecoveryJSON(t, path, cfg)
	if read(permit.ID) != nil {
		t.Fatal("ambiguous standing and per-draft permissions accepted")
	}
	cfg.PlanRevisionEnvironments = []planRevisionEnvironment{permit}
	saveRecoveryJSON(t, path, cfg)
	worker.Expires = time.Now().Add(-time.Second)
	saveRecoveryJSON(t, regPath, worker)
	if read("") != nil {
		t.Fatal("expired Native registration accepted")
	}
}
