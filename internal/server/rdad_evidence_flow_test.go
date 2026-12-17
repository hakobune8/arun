// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/evidence"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/rdadtest/signedfixture"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

func TestArchiveFixtureSigner(t *testing.T) { signedfixture.Serve(t) }

// Keep the host build isolated and exercise the Linux delivery contract.
func useLinuxFixture(t *testing.T, cfg *rdadConfig) {
	t.Helper()
	cfg.IndependentVerifier = signedfixture.Config(t)
	wp := &cfg.Plan.Packages[0]
	wp.Contract.TargetOS = "linux"
	wp.Capabilities = append(wp.Capabilities, "build-os:"+runtime.GOOS, "verifier:"+cfg.IndependentVerifier.PublicKey)
}

type evidenceServiceFixture struct {
	Phase    string
	Archive  archiveConfig
	Verifier verifylink.Config
}

func TestRDADArchiveNativeGateAndRestore(t *testing.T) { exerciseArchivedProjects(t, nil) }
func exerciseArchivedProjects(t *testing.T, live *evidenceServiceFixture) {
	if !native.Supported() {
		if live != nil {
			t.Fatal("isolated Native required for the service test")
		}
		t.Skip("Native unavailable on this host")
	}
	ctx := context.Background()
	ledger := &fixtureLedger{rows: map[string]evidence.Record{}}
	objects := &fixtureObjects{versions: map[objectName]objectVersion{}}
	root := &Server{projects: &projectCatalog{Directory: t.TempDir()}, rdadContext: ctx}
	if live == nil {
		root.openEvidenceArchive = func(a archiveConfig) (*evidence.Archive, func(), error) {
			return &evidence.Archive{Ledger: ledger, Objects: objects, Bucket: a.Bucket, RestoreBucket: a.RestoreBucket, Retention: 24 * time.Hour}, func() {}, nil
		}
	}
	verifier := signedfixture.Config(t)
	for _, project := range []string{"alpha", "beta"} {
		t.Run(project, func(t *testing.T) {
			cfg, path := recoveryConfig(t)
			cfg.Archive = &archiveConfig{Endpoint: "fixture.invalid", Region: "local", Bucket: "original", RestoreBucket: "restored", Generation: 1, RetentionDays: 1, Operator: "owner"}
			cfg.IndependentVerifier = verifier
			if live != nil {
				cfg.Plan.Phase = live.Phase
				cfg.Archive = &live.Archive
				cfg.IndependentVerifier = &live.Verifier
			}
			pkg := &cfg.Plan.Packages[0]
			pkg.Contract.TargetOS = "linux"
			pkg.Capabilities = []string{"build-os:" + runtime.GOOS, "verifier:" + cfg.IndependentVerifier.PublicKey}
			valid := pkg.Attempts[0]
			bad := valid
			bad.Edits = []native.Edit{{Path: "result.txt", Content: "synthetic first failure"}}
			pkg.Attempts = []rdad.Revision{bad, valid}
			cfg.Plan.Operations = append(cfg.Plan.Operations, "retry")
			cfg.Plan.Delegates = []rdad.Delegation{{Actor: "reader", WP: recoveryWP, Operations: []string{"view"}, Expires: cfg.Plan.Expires}}
			saveRecoveryJSON(t, path, &cfg)
			cfg, err := readRDADConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			binding := bindingFor(&projectSpec{projectName: projectName{ID: project}, Config: path}, &cfg)
			s := root.phaseServer(&binding)
			c, err := s.rdadController(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = startRDAD(ctx, &cfg, c, "start"); err != nil {
				t.Fatal(err)
			}
			await := func(state string) *rdad.State {
				t.Helper()
				for step := 0; step < 24; step++ {
					st, e := c.Pump(ctx)
					if e != nil {
						t.Fatal(e)
					}
					if st.Work[recoveryWP].State == state {
						return st
					}
					if step == 23 {
						t.Fatalf("wanted %s; work=%+v", state, st.Work[recoveryWP])
					}
				}
				return nil
			}
			failed := await("failed")
			failedID := failed.Work[recoveryWP].Attempts[0].Verification.ManifestSHA256
			if _, err = c.Retry(ctx, "retry", recoveryWP); err != nil {
				t.Fatal(err)
			}
			st := await("awaiting_acceptance")
			gate := st.Requests[st.Work[recoveryWP].RequestID]
			auditURL := func(manifest string) string { return "?wp=" + url.QueryEscape(recoveryWP) + "&manifest=" + manifest }
			call := func(method, op, query, body, user string, want int) string {
				t.Helper()
				r := httptest.NewRequest(method, "https://arun.invalid/"+op+query, strings.NewReader(body))
				w := httptest.NewRecorder()
				s.servePhaseOperation(w, r, &authUser{Login: user, ExpiresAt: time.Now().Add(time.Hour)}, op)
				if w.Code != want {
					t.Fatalf("%s as %s: %d %s (want %d)", op, user, w.Code, w.Body.String(), want)
				}
				return w.Body.String()
			}
			// All subsequent browser requests create fresh controllers; hide the local
			// receipt cache to prove they open the registered external version.
			cache := filepath.Join(cfg.Directory, "evidence", "independent", cfg.IndependentVerifier.PublicKey)
			if err = os.Rename(cache, cache+".offline"); err != nil {
				t.Fatal(err)
			}
			query := "?request=" + gate.ID + "&manifest=" + gate.Target.ManifestSHA256 + "&digest=" + gate.Target.Artifacts[0].SHA256
			preview := call("GET", "artifact", query, "", "owner", 200)
			var decoded struct {
				Text   string
				Digest string
			}
			if json.Unmarshal([]byte(preview), &decoded) != nil || decoded.Text != recoveryContent || decoded.Digest != gate.Target.Artifacts[0].SHA256 {
				t.Fatalf("unexpected preview: %s", preview)
			}
			call("GET", "evidence", auditURL(failedID), "", "reader", 200)
			call("POST", "evidence/restore", auditURL(failedID), "", "reader", 403)
			cfg.Plan.Delegates[0].Revoked = true
			saveRecoveryJSON(t, path, &cfg)
			call("GET", "evidence", auditURL(failedID), "", "reader", 404)
			call("GET", "evidence", auditURL(failedID), "", "other", 404)
			answer, _ := json.Marshal(rdad.Answer{RequestID: gate.ID, Action: "approve", Target: gate.Target, Reason: "verified fixture"})
			if live == nil {
				var damaged objectName
				for id := range ledger.rows {
					if ledger.rows[id].Manifest.Subject.Project == project && ledger.rows[id].Manifest.Verification == gate.Target.ManifestSHA256 {
						damaged = objectName{ledger.rows[id].Current.Bucket, id}
					}
				}
				intact := objects.versions[damaged]
				delete(objects.versions, damaged)
				call("POST", "decide", "", string(answer), "owner", 409)
				if snapshot, e := c.Snapshot(); e != nil || snapshot.Requests[gate.ID].Decision != nil {
					t.Fatal("missing evidence approved", e)
				}
				objects.versions[damaged] = intact
			}
			call("POST", "decide", "", string(answer), "owner", 200)
			for _, id := range []string{failedID, gate.Target.ManifestSHA256} {
				call("GET", "evidence", auditURL(id), "", "owner", 200)
				call("POST", "evidence/restore", auditURL(id), "", "other", 404)
				member := call("GET", "evidence", auditURL(id)+"&kind=condition&member=fixed-source", "", "owner", 200)
				var artifact struct{ Text string }
				if json.Unmarshal([]byte(member), &artifact) != nil || artifact.Text == "" {
					t.Fatal("historical artifact missing")
				}
				restored := call("POST", "evidence/restore", auditURL(id), "", "owner", 200)
				var versions map[string]string
				if err = json.Unmarshal([]byte(restored), &versions); err != nil || versions["sourceVersion"] == versions["restoredVersion"] {
					t.Fatal("invalid mapping", restored)
				}
				call("POST", "evidence/delete", auditURL(id)+"&version="+versions["sourceVersion"], "", "owner", 409)
				raw := call("GET", "evidence", auditURL(id)+"&download=1", "", "owner", 200)
				verifyKey, e := hex.DecodeString(cfg.IndependentVerifier.PublicKey)
				if e != nil {
					t.Fatal(e)
				}
				var env verifylink.Envelope
				if json.Unmarshal([]byte(raw), &env) != nil || !ed25519.Verify(verifyKey, env.Payload, env.Signature) {
					t.Fatal("download lost signature")
				}
			}
			end, err := c.Snapshot()
			if err != nil || end.Requests[gate.ID].Decision == nil || end.Work[recoveryWP].State != "accepted" {
				t.Fatal("restore changed decision", err)
			}
			if live == nil && len(ledger.rows) == 0 {
				t.Fatal("empty ledger")
			}
			t.Logf("project=%s candidate=%s failed=%s passed=%s", project, gate.Target.CandidateSHA, failedID, gate.Target.ManifestSHA256)
		})
	}
	if live == nil && (len(ledger.rows) != 4 || len(objects.versions) != 8) {
		t.Fatalf("ledger %d objects %d", len(ledger.rows), len(objects.versions))
	}
}
