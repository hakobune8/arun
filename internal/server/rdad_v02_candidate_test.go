// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

func TestWP02V02CandidateFromGitHubFixtureToBoundTLS(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("local durable catalog requires Linux or macOS")
	}
	f := newIssueFixture(t)
	f.bindRFC(10, "create")
	f.bindRFC(20, "read")
	a, b := admission.Identity{Project: "github-10", Generation: 2}, admission.Identity{Project: "github-20", Generation: 2}
	catalogDir := rdadtest.PrivateTempDir(t)
	auth := func(actor string, id admission.Identity, role admission.CatalogRole) bool {
		return (id == a || id == b) && ((role == admission.CatalogOwner && actor == "owner") || (role == admission.CatalogOperator && actor == "operator"))
	}
	cat, err := admission.OpenCatalog(catalogDir, auth, time.Now)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	must(err)
	t.Cleanup(func() { _ = cat.Close() })
	var modelCalls, searchCalls, embedCalls atomic.Int32
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/v1/embeddings" {
			embedCalls.Add(1)
			var request struct {
				Model string
				Input string
			}
			if json.Unmarshal(raw, &request) != nil || request.Model != "embed-fixture" ||
				(request.Input != "合成本文" && request.Input != "取得時点の内容") {
				t.Error("unbound local embedding query")
				w.WriteHeader(400)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"embedding":[1,0]}]}`))
			return
		}
		modelCalls.Add(1)
		if r.URL.Path != "/v1/responses" || r.Header.Get("X-ARUN-Execution-ID") == "" || !strings.Contains(string(raw), "cited fixture") {
			t.Error("request lost bound execution or authorized original")
		}
		modelID := "backend/first"
		if strings.Contains(string(raw), `"model":"fixture/second"`) {
			modelID = "backend/second"
		} else if !strings.Contains(string(raw), `"model":"fixture/first"`) {
			t.Error("unapproved alias")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "response", "status": "completed", "id": "response-" + r.Header.Get("X-ARUN-Execution-ID"),
			"model": modelID, "usage": map[string]int{"input_tokens": 80, "output_tokens": 12},
			"output": []any{map[string]any{"type": "message", "role": "assistant", "status": "completed",
				"content": []any{map[string]any{"type": "output_text", "text": `{"goal":"fixture","scope":["sketch"],"acceptance":["review"]}`}}}}})
	}))
	defer model.Close()
	qdrant := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		searchCalls.Add(1)
		var body struct {
			Filter struct {
				Should []struct {
					Must []struct {
						Key   string
						Match struct{ Value any }
					}
				}
			}
		}
		if r.URL.Path != "/collections/v02_fixture/points/query" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Filter.Should) != 1 {
			t.Error("search without bound scope")
			w.WriteHeader(400)
			return
		}
		point := map[string]any{}
		for _, part := range body.Filter.Should[0].Must {
			point[part.Key] = part.Match.Value
		}
		if point["project_id"] != a.Project && point["project_id"] != b.Project {
			t.Error("unexpected project")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "result": map[string]any{"points": []any{map[string]any{"payload": point}}}})
	}))
	defer qdrant.Close()
	roots := x509.NewCertPool()
	roots.AddCert(model.Certificate())
	roots.AddCert(qdrant.Certificate())
	cfg := admission.IndexConfig{Environment: "fixture", Revision: "v1", Chunking: "whole-v1", EmbedDeployment: "embed-fixture",
		SearchVersion: "v1", EmbedRoute: "embed-fixture", Dimensions: 2, Limit: 1}
	index, err := admission.NewQdrantIndex(qdrant.URL, "v02_fixture", "fixture-key", cfg, roots)
	must(err)
	raw := []byte("cited fixture")
	for idx, id := range []admission.Identity{a, b} {
		doc := admission.Original{ID: "doc", Version: "v1", Source: "fixture:report", SHA256: fixtureHash(raw)}
		name := []string{"first", "second"}[idx]
		p := admission.Preset{ID: name, Version: "v1", Route: model.URL + "/v1/responses", Deployment: "backend/" + name, LimitMicros: 3840}
		must(cat.RegisterOriginal("operator", id, doc, raw, time.Now().Add(time.Hour), map[admission.Permission]string{
			admission.ReadOriginal: p.Route, admission.SearchOriginal: p.Route, admission.SendOriginal: p.Route}))
		must(cat.ApproveOriginal("operator", id, doc))
		must(cat.IssuePreset("operator", id, p))
		must(cat.Request("owner", admission.Selection{Identity: id, BundleID: "bundle", BundleVersion: "v1", Originals: []admission.Original{doc}, Preset: p}))
		must(cat.Resolve("operator", id, "bundle", "v1", true))
	}
	check := func(ctx context.Context, id admission.Identity, d admission.Original, p admission.Preset, perm admission.Permission) error {
		// Only the fixture supplies the embedding permission. No external
		// embedding or charges are involved in this HTTP contract test.
		if perm == admission.EmbedQuery && (id == a || id == b) && p.Route == cfg.EmbedRoute && p.Deployment == cfg.EmbedDeployment {
			return nil
		}
		return cat.Check(ctx, id, d, p, perm)
	}
	read := func(ctx context.Context, id admission.Identity, d admission.Original) ([]byte, error) {
		return cat.Read(ctx, id, d)
	}
	local := &localRFCAdmission{selectInputs: func(id admission.Identity) (admission.Selection, error) { return cat.Candidate("owner", id) },
		check: check, read: read, selectSearch: func(admission.Identity) admission.IndexConfig { return cfg },
		search: &admission.SearchFlow{Check: check, Read: read, Embed: func(ctx context.Context, route string, query []byte) ([]float64, error) {
			if route != cfg.EmbedRoute {
				return nil, admission.ErrDenied
			}
			data, err := json.Marshal(map[string]string{"model": cfg.EmbedDeployment, "input": string(query)})
			if err != nil {
				return nil, err
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, model.URL+"/v1/embeddings", bytes.NewReader(data))
			if err != nil {
				return nil, err
			}
			response, err := model.Client().Do(req)
			if err != nil {
				return nil, err
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				return nil, admission.ErrDenied
			}
			var result struct {
				Data []struct{ Embedding []float64 }
			}
			if err := json.NewDecoder(response.Body).Decode(&result); err != nil || len(result.Data) != 1 {
				return nil, admission.ErrInvalid
			}
			return result.Data[0].Embedding, nil
		}, Index: index}}
	f.s.rfcAdmission = local
	f.call("POST", "/github-10/issues/create", "owner", map[string]any{"generation": 2, "operationId": "create", "title": "合成起票", "body": "合成本文"}, http.StatusAccepted)
	f.call("POST", "/github-10/issues/reconcile", "owner", map[string]any{"generation": 2, "operationId": "create"}, 200)
	f.call("POST", "/github-20/issues/read", "owner", map[string]any{"generation": 2, "operationId": "read", "issue": "1"}, 200)
	remote, err := f.s.currentRemoteCatalog()
	must(err)
	directories := map[int64]string{}
	for i := range remote.RemoteRepositories {
		entry := &remote.RemoteRepositories[i]
		repo := entry.RepositoryID
		if repo != 10 && repo != 20 {
			continue
		}
		admitted := f.rfc(repo)
		if admitted.Admission == nil || admitted.SearchConfig == nil {
			t.Fatal("admission not frozen")
		}
		dir := rdadtest.PrivateTempDir(t)
		directories[repo] = dir
		entry.RFCPreparation = &rfcPreparationGrant{Expires: time.Now().Add(time.Hour), Units: 1, ModelBudgetDirectory: dir}
		key := filepath.Join(dir, "test-key")
		must(os.WriteFile(key, []byte("fixture-bearer"), 0o600))
		evidence := []byte("fixture controls evidence")
		must(os.WriteFile(filepath.Join(dir, "model-preflight-controls.evidence"), evidence, 0o600))
		p := admitted.Admission.Preset
		grant := map[string]any{
			"directory": dir, "workPackage": "RFC", "environment": "rancher-desktop", "goal": "v02-fixture", "owner": "owner", "operator": "operator",
			"contractSHA256": strings.Repeat("b", 64), "provider": "stapis-k3s", "keyFile": key, "model": "fixture/" + p.ID, "resolvedModel": p.Deployment, "endpoint": p.Route,
			"expires": time.Now().Add(time.Hour).UTC(), "maxCalls": 1, "maxTokens": 2500, "maxSeconds": 30, "inputTokenCap": 2048, "outputTokenCap": 128, "timeoutSeconds": 5,
			"billingSource": "meter", "billingCorrelation": "execution_policy", "pricing": map[string]any{"version": "v1", "source": "tariff", "currency": "JPY", "maxCostMicros": 3840,
				"inputMicrosPerMillion": 1000000, "outputMicrosPerMillion": 2000000, "gpuMode": "not_applicable"},
			"controls": map[string]any{"source": "gateway-admin", "evidenceSHA256": fixtureHash(evidence), "maxAttempts": 1,
				"inputTokenCap": 2048, "outputTokenCap": 128, "timeoutSeconds": 5},
			"rfc": map[string]any{"projectId": admitted.Admission.Identity.Project, "generation": 2, "sourceSHA256": admitted.SourceSHA,
				"admissionSHA256": admitted.AdmissionDigest, "indexSHA256": cfg.Digest()},
		}
		saveRecoveryJSON(t, filepath.Join(dir, "model-preflight-grant.json"), grant)
		saveRecoveryJSON(t, filepath.Join(dir, "model-preflight-ledger.json"), map[string]any{"policySHA256": "", "calls": []any{}})
	}
	saveRecoveryJSON(t, remote.path, remote)
	must(cat.Close())
	cat, err = admission.OpenCatalog(catalogDir, auth, time.Now)
	must(err)
	f.restart()
	f.s.rfcAdmission = local
	f.s.rfcInspect = inspectModelRFC
	f.s.rfcRunner = func(ctx context.Context, req rfcRequest, receive func() error) (rfcResult, error) {
		return runBoundModelRFC(ctx, req, receive, func(ctx context.Context, directory, execution string, input *rdad.RFCModelInput, authorize func() error) (rdad.RFCModelOutcome, error) {
			return rdad.ModelGatewayRFCWithTLSRoots(ctx, directory, execution, input, authorize, roots)
		})
	}
	f.driveRFCs()
	for _, id := range []int64{10, 20} {
		k := f.rfc(id)
		if k.State != "ready" || len(k.SearchEvidence) != 1 || k.SearchEvidence[0].ExecutionID != k.ExecutionID {
			t.Fatalf("repo %d didn't reach review with its search evidence: %s (%s)", id, k.State, k.Reason)
		}
		got, e := rdad.ModelGatewayRFCAccounting(context.Background(), directories[id], k.ExecutionID, "")
		if e != nil || got.Accounting != "actual_cost_unknown" || got.ReservedCostMicros == nil || got.Billing != nil {
			t.Fatalf("repo %d lost reservation or assumed a charge: %+v %v", id, got, e)
		}
	}
	p := f.rfc(10)
	f.call("POST", "/github-10/rfc/decide", "owner", map[string]any{"generation": 2, "version": p.Version, "action": "adopt"}, 200)
	if f.rfc(10).State != "adopted" || f.rfc(20).State != "ready" {
		t.Fatal("decision crossed project")
	}
	f.restart()
	f.driveRFCs()
	if modelCalls.Load() != 2 || embedCalls.Load() != 2 || searchCalls.Load() != 2 || f.gh.posts != 1 {
		t.Fatalf("replay or missing call: model=%d, embed=%d, search=%d, issues=%d", modelCalls.Load(), embedCalls.Load(), searchCalls.Load(), f.gh.posts)
	}
}
