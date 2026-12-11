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

type localRFCIndex struct {
	search func(admission.IndexConfig, []admission.PointRef) []admission.PointRef
	upsert func(admission.PointRef)
}

func (i localRFCIndex) Upsert(_ context.Context, _ *admission.IndexConfig, point admission.PointRef, _ []float64) error {
	if i.upsert == nil {
		return admission.ErrInvalid
	}
	i.upsert(point)
	return nil
}

func (i localRFCIndex) Search(_ context.Context, cfg *admission.IndexConfig, scope []admission.PointRef, _ []float64) ([]admission.PointRef, error) {
	return i.search(*cfg, scope), nil
}

func TestWP02LocalSearchFeedsRFCTwoOriginPaths(t *testing.T) {
	for _, scenario := range []string{"both", "missing", "stale", "late-revocation", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			f := newIssueFixture(t)
			f.bindRFC(10, "create")
			f.bindRFC(20, "read")
			f.grantRFC(10, 1)
			f.grantRFC(20, 1)
			doc := []byte("合成検索資料")
			var sends, reads, searches int
			revoked := false
			revision := "r1"
			local := &localRFCAdmission{
				selectInputs: func(_ admission.Identity) (admission.Selection, error) {
					return admission.Selection{BundleID: "specs", BundleVersion: "1",
						Originals: []admission.Original{{ID: "doc", Version: "1", SHA256: fixtureHash(doc), Source: "fixture:doc"}},
						Preset:    admission.Preset{ID: "draft", Version: "1", Route: "fixture-model", Deployment: "mock-draft", LimitMicros: 50}}, nil
				},
				selectSearch: func(_ admission.Identity) admission.IndexConfig {
					return admission.IndexConfig{Environment: "fixture", Revision: revision, Chunking: "whole-v1", EmbedDeployment: "mock",
						SearchVersion: "q1", EmbedRoute: "fixture-embed", Dimensions: 2, Limit: 1}
				},
				check: func(_ context.Context, id admission.Identity, _ admission.Original, _ admission.Preset, p admission.Permission) error {
					if id.Project == "github-20" && (revoked || scenario == "stale") && (p == admission.ReadOriginal || p == admission.SendOriginal) {
						return admission.ErrDenied
					}
					return nil
				},
				read: func(_ context.Context, _ admission.Identity, _ admission.Original) ([]byte, error) {
					reads++
					return doc, nil
				},
			}
			local.search = &admission.SearchFlow{Check: local.check, Read: local.read,
				Embed: func(_ context.Context, route string, query []byte) ([]float64, error) {
					if route != "fixture-embed" || string(query) != "合成起票時の本文" && string(query) != "取得時点の内容" {
						t.Fatalf("search didn't use the admitted query: %q %q", route, query)
					}
					return []float64{1, 0}, nil
				},
				Index: localRFCIndex{search: func(cfg admission.IndexConfig, scope []admission.PointRef) []admission.PointRef {
					searches++
					if cfg.Revision != "r1" || len(scope) != 1 || scope[0].Identity.Generation != 2 {
						t.Fatalf("search didn't use admitted index and scope: %+v, %+v", cfg, scope)
					}
					if scope[0].Identity.Project == "github-20" && scenario == "missing" {
						return nil
					}
					return scope
				}},
			}
			f.s.rfcAdmission = local
			f.call("POST", "/github-10/issues/create", "owner", map[string]any{"generation": 2, "operationId": "create", "title": "合成起票", "body": "合成起票時の本文"}, http.StatusAccepted)
			f.call("POST", "/github-10/issues/reconcile", "owner", map[string]any{"generation": 2, "operationId": "create"}, 200)
			f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "read", "issue": "1"}, 200)
			revision = "r2"
			f.gh.sourceBody = "受付後の新版"
			f.restart()
			f.s.rfcAdmission = local
			runner := func(_ context.Context, req rfcRequest, receive func() error) (rfcResult, error) {
				if len(req.SearchEvidence) != 1 || req.SearchEvidence[0].ExecutionID != req.ExecutionID ||
					req.SearchEvidence[0].Point.Identity.Project != req.ProjectID || !bytes.Equal(req.Originals["doc"], doc) ||
					f.rfc(req.Issue.RepositoryID).ReservedUnits != 1 {
					t.Fatal("search evidence, original or reservation missing at mock dispatch")
				}
				if scenario == "late-revocation" && req.ProjectID == "github-20" {
					revoked = true
					if receive() == nil {
						t.Fatal("revoked result reached send")
					}
					result := fixtureRFCResult(&req, 0)
					result.NotSentReason = "access_denied"
					return result, nil
				}
				if err := receive(); err != nil {
					return rfcResult{}, err
				}
				// After the receipt the provenance must already be durable.
				if got := f.rfc(req.Issue.RepositoryID).SearchEvidence; len(got) != 1 || got[0].Digest() != req.SearchEvidence[0].Digest() {
					t.Fatal("sending before evidence is saved")
				}
				sends++
				if scenario == "unknown" && req.ProjectID == "github-20" {
					return rfcResult{}, context.DeadlineExceeded
				}
				return fixtureRFCResult(&req, 1), nil
			}
			f.s.rfcRunner = runner
			f.driveRFCs()
			f.restart()
			f.s.rfcAdmission, f.s.rfcRunner = local, runner
			f.driveRFCs()
			first, second := f.rfc(10), f.rfc(20)
			if first.State != "ready" || len(first.SearchEvidence) != 1 || f.gh.posts != 1 || searches != 2 {
				t.Fatalf("first case or replay was incorrect: sends=%d searches=%d", sends, searches)
			}
			switch scenario {
			case "missing", "stale":
				if second.Reason != "search_unavailable" || len(second.SearchEvidence) != 0 || second.ReservedUnits != 0 || sends != 1 || reads != 1 {
					t.Fatal("missing or revoked search fell back to a direct read or send")
				}
			case "late-revocation":
				if second.Reason != "access_denied" || len(second.SearchEvidence) != 0 || second.ReservedUnits != 0 || sends != 1 || reads != 2 {
					t.Fatal("late revocation allowed a send")
				}
			case "unknown":
				if second.Reason != "outcome_unknown" || len(second.SearchEvidence) != 1 || second.ReservedUnits != 1 || sends != 2 || reads != 2 {
					t.Fatal("unknown send lost provenance or repeated dispatch")
				}
			default:
				if second.State != "ready" || len(second.SearchEvidence) != 1 || sends != 2 || reads != 2 {
					t.Fatal("second path was not ready")
				}
				f.call("POST", "/github-10/rfc/decide", "owner", map[string]any{"generation": 2, "version": first.Version, "action": "adopt"}, 200)
				if f.rfc(10).State != "adopted" || f.rfc(20).State != "ready" {
					t.Fatal("decision crossed project boundary")
				}
			}
		})
	}
}
