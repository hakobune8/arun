// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/admission"
)

func TestWP02LocalRFCAdmissionAndReservation(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
	}{
		{name: "both origins retain admitted versions"},
		{name: "revoked before preparing", mode: "revoked"},
		{name: "revoked before dispatch receipt", mode: "dispatch-revoked"},
		{name: "budget exhausted before reading", mode: "budget"},
		{name: "unknown response keeps reservation over restart", mode: "unknown"},
		{name: "missing local adapter blocks", mode: "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newIssueFixture(t)
			f.bindRFC(10, "create")
			f.bindRFC(20, "read")
			f.grantRFC(10, 1)
			f.grantRFC(20, 1)
			old := []byte("合成資料の受付版")
			var reads, selections, sends int
			version := "1"
			dispatchRevoked := false
			local := &localRFCAdmission{
				selectInputs: func(id admission.Identity) (admission.Selection, error) {
					selections++
					preset, limit := "standard", int64(100)
					if id.Project == "github-10" {
						preset, limit = "compact", 50
					}
					return admission.Selection{BundleID: "specs", BundleVersion: version,
						Originals: []admission.Original{{ID: "spec", Version: version, SHA256: fixtureHash(old), Source: "fixture:spec"}},
						Preset:    admission.Preset{ID: preset, Version: version, Route: "fixture", Deployment: preset + "-v" + version, LimitMicros: limit}}, nil
				},
				check: func(_ context.Context, id admission.Identity, original admission.Original, preset admission.Preset, _ admission.Permission) error {
					if (tc.mode == "revoked" || dispatchRevoked) && id.Project == "github-20" {
						return admission.ErrDenied
					}
					if id.Generation != 2 || original.Version != "1" || preset.Version != "1" {
						t.Fatalf("lookup didn't use the admitted versions: %+v %+v %+v", id, original, preset)
					}
					return nil
				},
				read: func(_ context.Context, _ admission.Identity, original admission.Original) ([]byte, error) {
					reads++
					if original.Version != "1" {
						t.Fatalf("read asked for another version: %+v", original)
					}
					return old, nil
				},
			}
			f.s.rfcAdmission = local
			f.call("POST", "/github-10/issues/create", "owner", map[string]any{"generation": 2, "operationId": "create", "title": "合成起票", "body": "受付時起票内容"}, http.StatusAccepted)
			f.call("POST", "/github-10/issues/reconcile", "owner", map[string]any{"generation": 2, "operationId": "create"}, 200)
			f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "read", "issue": "1"}, 200)
			createDigest, readDigest := f.rfc(10).AdmissionDigest, f.rfc(20).AdmissionDigest
			if createDigest == "" || readDigest == "" || createDigest == readDigest {
				t.Fatal("admissions were not frozen separately")
			}
			version = "2"
			f.gh.sourceBody = "受付後の新版"
			f.restart()
			if tc.mode != "missing" {
				f.s.rfcAdmission = local
			}
			f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "read", "issue": "1"}, 200)
			if tc.mode == "budget" {
				f.grantRFC(20, 0)
			}
			runner := func(_ context.Context, request rfcRequest, receive func() error) (rfcResult, error) {
				r := f.rfc(request.Issue.RepositoryID)
				preset, limit, issueBody := "standard", int64(100), "取得時点の内容"
				if request.ProjectID == "github-10" {
					preset, limit, issueBody = "compact", 50, "受付時起票内容"
				}
				if r.ReservedUnits != 1 || request.Admission == nil || request.AdmissionDigest != r.AdmissionDigest ||
					request.Admission.BundleVersion != "1" || request.Admission.Preset.ID != preset ||
					request.Admission.Preset.Deployment != preset+"-v1" || request.Admission.Preset.LimitMicros != limit ||
					request.Issue.Body != issueBody || !bytes.Equal(request.Originals["spec"], old) {
					t.Fatalf("wrong intake or reservation: %+v", request)
				}
				if tc.mode == "dispatch-revoked" && request.ProjectID == "github-20" {
					dispatchRevoked = true
					if err := receive(); err == nil {
						t.Fatal("revoked selection reached dispatch")
					}
					result := fixtureRFCResult(&request, 0)
					result.NotSentReason = "access_denied"
					return result, nil
				}
				if err := receive(); err != nil {
					return rfcResult{}, err
				}
				sends++
				if tc.mode == "unknown" && request.ProjectID == "github-20" {
					return rfcResult{}, context.DeadlineExceeded
				}
				return fixtureRFCResult(&request, 1), nil
			}
			f.s.rfcRunner = runner
			f.driveRFCs()
			f.restart()
			if tc.mode != "missing" {
				f.s.rfcAdmission = local
			}
			f.s.rfcRunner = runner
			f.driveRFCs()
			first, second := f.rfc(10), f.rfc(20)
			if f.gh.posts != 1 || selections != 2 || first.AdmissionDigest != createDigest || second.AdmissionDigest != readDigest {
				t.Fatal("replay changed admissions or repeated issue creation")
			}
			if tc.mode == "missing" {
				if sends != 0 || reads != 0 || first.Reason != "admission_unavailable" || second.Reason != "admission_unavailable" {
					t.Fatal("missing adapter didn't block both admissions")
				}
				return
			}
			if first.State != "ready" || first.ReservedUnits != 0 {
				t.Fatal("first case failed")
			}
			switch tc.mode {
			case "revoked", "budget":
				wantReason := "admission_unavailable"
				if tc.mode == "budget" {
					wantReason = "budget_unavailable"
				}
				if second.State != "stopped" || second.Reason != wantReason || second.ReservedUnits != 0 || sends != 1 || reads != 1 {
					t.Fatalf("ineligible case advanced: %+v, sends=%d reads=%d", second, sends, reads)
				}
			case "dispatch-revoked":
				if second.State != "stopped" || second.Reason != "access_denied" || second.ReservedUnits != 0 || sends != 1 || reads != 2 {
					t.Fatalf("late revocation did not stop dispatch: %+v", second)
				}
			case "unknown":
				if second.State != "stopped" || second.Reason != "outcome_unknown" || second.ReservedUnits != 1 || sends != 2 || reads != 2 {
					t.Fatalf("uncertain send was replayed or lost reservation: %+v", second)
				}
			default:
				if second.State != "ready" || second.ReservedUnits != 0 || sends != 2 || reads != 2 {
					t.Fatalf("second case failed: %+v", second)
				}
				f.call("POST", "/github-10/rfc/decide", "owner", map[string]any{"generation": 2, "version": first.Version, "action": "adopt"}, 200)
				if f.rfc(10).State != "adopted" || f.rfc(20).State != "ready" {
					t.Fatal("web decision modified the wrong project")
				}
			}
		})
	}
}
