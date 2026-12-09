// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"errors"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"net/http"
	"runtime"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/admission"
)

func TestWP02CatalogThroughRFCIntake(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("local durable catalog test requires Linux or macOS")
	}
	for _, mode := range []string{"change", "cancel", "expired", "revoke-original", "revoke-preset", "no-execution-grant", "cancel-during-original-read"} {
		t.Run(mode, func(t *testing.T) {
			f := newIssueFixture(t)
			f.bindRFC(10, "create")
			f.bindRFC(20, "read")
			f.grantRFC(10, 1)
			if mode != "no-execution-grant" {
				f.grantRFC(20, 1)
			}
			a := admission.Identity{Project: "github-10", Generation: 2}
			b := admission.Identity{Project: "github-20", Generation: 2}
			oldGeneration := admission.Identity{Project: b.Project, Generation: 1}
			now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
			authority := func(actor string, id admission.Identity, role admission.CatalogRole) bool {
				switch role {
				case admission.CatalogOperator:
					return actor == "operator" && (id == a || id == b)
				case admission.CatalogOwner:
					return (actor == "owner-a" && id == a) || (actor == "owner-b" && id == b)
				}
				return false
			}
			nowFunc := func() time.Time { return now }
			directory := rdadtest.PrivateTempDir(t)
			cat, err := admission.OpenCatalog(directory, authority, nowFunc)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cat.Close() })
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			deny := func(err error) {
				t.Helper()
				if !errors.Is(err, admission.ErrDenied) {
					t.Fatalf("wanted denial, got %v", err)
				}
			}
			invalid := func(err error) {
				t.Helper()
				if !errors.Is(err, admission.ErrInvalid) {
					t.Fatalf("wanted invalid, got %v", err)
				}
			}
			// This fixture is inert input, never an instruction to the controller.
			raw := []byte("合成参考資料。本文の記述だけでは正式仕様にならない。")
			v2 := []byte("合成資料の新版")
			d1 := admission.Original{ID: "reference", Version: "1", SHA256: fixtureHash(raw), Source: "fixture:reference"}
			d2 := admission.Original{ID: "reference", Version: "2", SHA256: fixtureHash(v2), Source: "fixture:reference"}
			p1 := admission.Preset{ID: "compact", Version: "1", Route: "mock", Deployment: "compact-v1", LimitMicros: 50}
			p2 := admission.Preset{ID: "standard", Version: "1", Route: "mock", Deployment: "standard-v1", LimitMicros: 100}
			routes := map[admission.Permission]string{admission.ReadOriginal: "mock", admission.SendOriginal: "mock"}
			sA := admission.Selection{Identity: a, BundleID: "fixture", BundleVersion: "1", Originals: []admission.Original{d1}, Preset: p1}
			sB := admission.Selection{Identity: b, BundleID: "fixture", BundleVersion: "1", Originals: []admission.Original{d1}, Preset: p2}
			deny(cat.RegisterOriginal("owner-a", a, d1, raw, now.Add(time.Hour), routes))
			deny(cat.IssuePreset("owner-b", b, &p2))
			deny(cat.IssuePreset("operator", oldGeneration, &p2))
			for _, setup := range []struct {
				s     admission.Selection
				actor string
				ttl   time.Duration
			}{{sA, "owner-a", 2 * time.Hour}, {sB, "owner-b", time.Hour}} {
				id := setup.s.Identity
				must(cat.RegisterOriginal("operator", id, d1, raw, now.Add(setup.ttl), routes))
				must(cat.IssuePreset("operator", id, &setup.s.Preset))
				deny(cat.Request(setup.actor, &setup.s)) // registered does not mean approved
				deny(cat.ApproveOriginal(setup.actor, id, d1))
				must(cat.ApproveOriginal("operator", id, d1))
				invalid(cat.RegisterOriginal("operator", id, d1, raw, now.Add(setup.ttl), routes))
				must(cat.Request(setup.actor, &setup.s))
				deny(cat.Resolve(setup.actor, id, "fixture", "1", true))
				must(cat.Resolve("operator", id, "fixture", "1", true))
			}
			_, err = cat.Candidate("owner-a", b)
			deny(err)
			_, err = cat.Candidate("owner-b", oldGeneration)
			deny(err)
			altered := p2
			altered.LimitMicros++
			invalid(cat.IssuePreset("operator", b, &altered))

			var reads, sends int
			adapter := &localRFCAdmission{
				selectInputs: func(id admission.Identity) (admission.Selection, error) {
					actor := "owner-b"
					if id == a {
						actor = "owner-a"
					}
					return cat.Candidate(actor, id)
				},
				check: func(ctx context.Context, id admission.Identity, o admission.Original, p admission.Preset, perm admission.Permission) error {
					return cat.Check(ctx, id, o, p, perm)
				},
				read: func(ctx context.Context, id admission.Identity, d admission.Original) ([]byte, error) {
					if !f.s.remoteMu.TryLock() {
						t.Fatal("the project writer lock was held during the original read")
					}
					f.s.remoteMu.Unlock()
					reads++
					if mode == "cancel-during-original-read" && id == b {
						active := f.rfc(20)
						f.call("POST", "/github-20/rfc/stop", "owner", map[string]any{
							"generation": 2, "executionId": active.executionTarget(), "reason": "stop a pending original read",
						}, http.StatusOK)
					}
					return cat.Read(ctx, id, d)
				},
			}
			f.s.rfcAdmission = adapter
			f.call("POST", "/github-10/issues/create", "owner", map[string]any{"generation": 2, "operationId": "create", "title": "合成起票", "body": "合成本文"}, http.StatusAccepted)
			f.call("POST", "/github-10/issues/reconcile", "owner", map[string]any{"generation": 2, "operationId": "create"}, 200)
			f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "read", "issue": "1"}, 200)
			initial := f.rfc(20)
			if initial.Admission == nil || initial.Admission.Preset != p2 {
				t.Fatal("initial preset not admitted")
			}

			must(cat.RegisterOriginal("operator", b, d2, v2, now.Add(2*time.Hour), routes))
			must(cat.ApproveOriginal("operator", b, d2))
			next := p2
			next.Version, next.Deployment, next.LimitMicros = "2", "standard-v2", 200
			must(cat.IssuePreset("operator", b, &next))
			change := admission.Selection{Identity: b, BundleID: "fixture", BundleVersion: "2", Originals: []admission.Original{d2}, Preset: next}
			must(cat.Request("owner-b", &change))
			candidate, err := cat.Candidate("owner-b", b)
			must(err)
			if candidate.Preset != p2 {
				t.Fatal("proposal took effect before approval")
			}
			must(cat.Resolve("operator", b, "fixture", "2", mode != "cancel"))
			candidate, err = cat.Candidate("owner-b", b)
			must(err)
			events, err := cat.History("owner-b", b)
			must(err)
			last := events[len(events)-1]
			if mode == "cancel" {
				if candidate.Preset != p2 || last.Action != "cancel-choice" {
					t.Fatal("canceled change was applied")
				}
			} else if candidate.Preset != next || last.Action != "approve-choice" || last.Actor != "operator" {
				t.Fatal("approved choice or actor was not recorded")
			}

			switch mode {
			case "expired":
				now = now.Add(time.Hour)
			case "revoke-original":
				deny(cat.RevokeOriginal("owner-b", b, d1))
				must(cat.RevokeOriginal("operator", b, d1))
			case "revoke-preset":
				deny(cat.RevokePreset("owner-b", b, &p2))
				must(cat.RevokePreset("operator", b, &p2))
			}
			must(cat.Close())
			cat, err = admission.OpenCatalog(directory, authority, nowFunc)
			must(err)
			persisted, err := cat.History("owner-b", b)
			must(err)
			if len(persisted) < len(events) || persisted[len(events)-1] != last {
				t.Fatal("change or cancellation history lost on catalog reopen")
			}
			f.restart()
			f.s.rfcAdmission = adapter
			f.s.rfcRunner = func(_ context.Context, req rfcRequest, receive func() error) (rfcResult, error) {
				want := p1
				if req.ProjectID == b.Project {
					want = p2
				}
				if req.Admission.Preset != want || req.Admission.BundleVersion != "1" || !bytes.Equal(req.Originals["reference"], raw) {
					t.Fatal("accepted versions were silently replaced")
				}
				if err := receive(); err != nil {
					return rfcResult{}, err
				}
				sends++
				return fixtureRFCResult(&req, 1), nil
			}
			f.driveRFCs()
			x, y := f.rfc(10), f.rfc(20)
			if x.State != "ready" || y.AdmissionDigest != initial.AdmissionDigest {
				t.Fatalf("peer changed or snapshot lost: %s / %s", x.State, y.State)
			}
			switch mode {
			case "change", "cancel":
				if y.State != "ready" || reads != 2 || sends != 2 || y.ReservedUnits != 0 {
					t.Fatalf("invalid successful fixture: %s, reads=%d, sends=%d", y.State, reads, sends)
				}
				f.call("POST", "/github-20/rfc/decide", "owner", map[string]any{"generation": 2, "version": y.Version, "action": "adopt"}, 200)
				if f.rfc(20).State != "adopted" || f.rfc(10).State != "ready" {
					t.Fatal("formal state advanced without the correct Web decision")
				}
			case "cancel-during-original-read":
				if y.State != "canceled" || y.Cancellation == nil || reads != 2 || sends != 1 || y.ReservedUnits != 0 {
					t.Fatalf("canceled read admitted a send or kept a reservation: %s, reads=%d, sends=%d", y.State, reads, sends)
				}
			default:
				wantReason := "admission_unavailable"
				if mode == "no-execution-grant" {
					wantReason = "access_denied"
				}
				if y.State != "stopped" || y.Reason != wantReason || reads != 1 || sends != 1 || y.ReservedUnits != 0 {
					t.Fatalf("ineligible project advanced: %s (%s), reads=%d, sends=%d", y.State, y.Reason, reads, sends)
				}
			}
		})
	}
}
