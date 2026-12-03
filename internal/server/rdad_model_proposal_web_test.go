// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

// TestFinalModelProposalWeb uses a local TLS model double from the rdad test
// binary, the product controllers and a separately configured Linux verifier.
// Build the fixture with go test -c ./internal/rdad and pass its absolute path.
func TestFinalModelProposalWeb(t *testing.T) {
	bin := os.Getenv("ARUN_WP03_MODEL_FIXTURE_BINARY")
	if bin == "" {
		t.Skip("opt-in model proposal Web fixture")
	}
	if !filepath.IsAbs(bin) || !native.Supported() {
		t.Fatal("the Web fixture requires its rdad test executable and isolated Native")
	}
	webEnv := os.Environ()
	dir, err := filepath.EvalSymlinks(rdadtest.PrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARUN_HOME", selfDirectory(t, filepath.Join(dir, "arun")))
	t.Setenv("ARUN_RDAD_CONFIG", "")
	t.Setenv("ARUN_AUTH_REQUIRED", "true")
	t.Setenv("ARUN_SESSION_SECRET", randomToken()+randomToken())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	const wp = "WP-03"
	const project = "fixture-project"
	const other = "comparison"
	const modelText = "content supplied by the fixture model\n"
	key := selfEnv(t, "ARUN_PROJECT_VERIFIER_PUBLIC_KEY")
	worker := &verifylink.Config{Executable: selfEnv(t, "ARUN_PROJECT_VERIFIER_TRANSPORT"), PublicKey: key, TargetOS: "linux"}
	if err := worker.Validate(); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	makeProject := func(id, name string, proposal bool) (projectSpec, rdadConfig) {
		root := selfDirectory(t, filepath.Join(dir, id))
		repo := selfDirectory(t, filepath.Join(root, "repo"))
		selfGit(t, repo, "init", "-q", "--template=")
		selfGit(t, repo, "commit", "--allow-empty", "-qm", "Web projection fixture base")
		p := rdad.Package{ID: wp, BaseSHA: selfGit(t, repo, "rev-parse", "HEAD"),
			Contract: verify.Contract{Version: "wp03-web-v1", TargetOS: "linux", Conditions: []verify.Condition{
				{ID: "output", Path: "out.txt", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(modelText)))},
			}}, Attempts: []rdad.Revision{{Meter: "files", Units: 1, ProposalPaths: []string{"out.txt"}}}}
		cfg := rdadConfig{Repository: repo, Directory: selfDirectory(t, filepath.Join(root, "state")), IndependentVerifier: worker}
		if proposal {
			p.Capabilities = []string{"isolated", "build-os:" + runtime.GOOS, "verifier:" + key}
			cfg.ProposalDirectory = selfDirectory(t, filepath.Join(root, "inbox"))
		} else {
			p.Capabilities = []string{"engine:uninstalled", "verifier:" + key}
			p.Attempts = []rdad.Revision{{Units: 1, Edits: []native.Edit{{Path: "out.txt", Content: modelText}}}}
		}
		cfg.Plan = rdad.Plan{Goal: "wp03-web-fixture", Phase: id, Version: "v1", Owner: "owner", Expires: expires,
			Operations: []string{"build", "verify", "decide"}, Budget: 1, Packages: []rdad.Package{p}}
		config := filepath.Join(root, "grant.json")
		saveRecoveryJSON(t, config, cfg)
		return projectSpec{projectName: projectName{ID: id, Name: name}, Config: config}, cfg
	}
	main, mainCfg := makeProject(project, "通知ポータル", true)
	peer, peerCfg := makeProject(other, "在庫レポート", false)
	catalogPath := filepath.Join(dir, "catalog.json")
	saveRecoveryJSON(t, catalogPath, projectCatalog{Directory: selfDirectory(t, filepath.Join(dir, "registry")),
		Registrars: []string{"owner"}, Projects: []projectSpec{main, peer}})
	t.Setenv("ARUN_RDAD_PROJECTS", catalogPath)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	origin := "http://" + listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	entries := projectBrowserLogin(t, origin, "owner")
	_, stop := selfServer(t, port, origin)
	web := func(action string) {
		t.Helper()
		runSelfWeb(t, webEnv, "scripts/rdad-model-proposal.mjs", map[string]any{"origin": origin, "entry": entries["participant"],
			"action": action, "modelFixture": bin, "phaseGrant": main.Config})
	}
	web("start")
	mainCase := &selfCase{id: project, cfg: mainCfg}
	mainState := mainCase.stateForWP(t, wp, func(w *rdad.Work) bool {
		return w.State == "awaiting_proposal"
	})
	if len(mainState.Work[wp].Attempts) != 0 {
		t.Fatal("Native ran before a proposal arrived")
	}
	otherCase := &selfCase{id: other, cfg: peerCfg}
	otherBefore := otherCase.stateForWP(t, wp, func(w *rdad.Work) bool { return w.State == "blocked" })
	web("waiting")
	web("decide")
	verified := mainCase.stateForWP(t, wp, func(w *rdad.Work) bool {
		return w.State == "accepted" || w.State == "blocked"
	}).Work[wp]
	if verified.State != "accepted" || len(verified.Attempts) != 1 {
		t.Fatalf("the product controller did not record the decision: %+v", verified)
	}
	bare := filepath.Join(mainCfg.Directory, "native", "candidates.git")
	if root := selfGit(t, bare, "rev-parse", verified.Attempts[0].CandidateSHA+"^"); root != mainCfg.Plan.Packages[0].BaseSHA {
		t.Fatal("candidate did not branch from the approved base")
	}
	stop()
	_, _ = selfServer(t, port, origin)
	web("readback")
	otherAfter := otherCase.stateForWP(t, wp, func(w *rdad.Work) bool { return w.State == "blocked" })
	if !reflect.DeepEqual(otherBefore, otherAfter) {
		t.Fatal("the stopped comparison project changed during the model proposal and approval")
	}
}

func (p *selfCase) stateForWP(t *testing.T, wp string, ready func(*rdad.Work) bool) *rdad.State {
	t.Helper()
	return p.stateWhen(t, func(s *rdad.State) bool {
		w := s.Work[wp]
		return w != nil && ready(w)
	})
}
