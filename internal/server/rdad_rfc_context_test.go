// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

type rfcContextFixtureStore struct {
	bodies   map[string][]byte
	firstKey string
	reads    int
}

func (*rfcContextFixtureStore) OriginalStoreID() string {
	return fixtureHash([]byte("fixture document store"))
}

func (s *rfcContextFixtureStore) EnsureOriginal(_ context.Context, key string, raw []byte, _ time.Time) (string, error) {
	if s.firstKey == "" {
		s.firstKey = key
	}
	if _, exists := s.bodies[key]; !exists {
		s.bodies[key] = bytes.Clone(raw)
	}
	return "fixture-version", nil
}

func (s *rfcContextFixtureStore) ReadOriginal(_ context.Context, key, version string, _ time.Time, _ int) ([]byte, error) {
	s.reads++
	if raw := s.bodies[key]; version == "fixture-version" && raw != nil {
		return bytes.Clone(raw), nil
	}
	return nil, os.ErrNotExist
}

func TestWP02ScopedRFCRequiresFrozenAdmissionAfterLegacyIntake(t *testing.T) {
	prepare := func(t *testing.T) *issueFixture {
		f := newIssueFixture(t)
		f.bindRFC(10, "previous-create")
		f.bindRFC(20, "scoped-read")
		f.call("POST", "/github-10/issues/create", "owner", map[string]any{
			"generation": 2, "operationId": "previous-create", "title": "Synthetic Issue", "body": "Synthetic Issue body",
		}, http.StatusAccepted)

		// Enable WP-02 after GitHub has created the Issue but before ARUN has
		// recorded its result. The running Controller has not loaded this scope.
		catalog, err := f.s.currentRemoteCatalog()
		if err != nil {
			t.Fatal(err)
		}
		catalog.Registrars = append(catalog.Registrars, "catalog-operator")
		const models = "https://models.example.invalid"
		catalog.RFCContext = &rfcContextConfig{
			Version: 1, GatewayID: "fixture-gateway", ResponsesEndpoint: models + "/v1/responses",
			QdrantOrigin: "https://index.example.invalid", Index: admission.IndexConfig{EmbedRoute: models + "/v1/embeddings"},
			Originals: rfcOriginalsConfig{Endpoint: "originals.example.invalid", Region: "us-east-1",
				Bucket: "fixture-originals", RetentionDays: 7},
		}
		for i := range catalog.RemoteRepositories {
			catalog.RemoteRepositories[i].RFCPreparation = &rfcPreparationGrant{
				Expires: time.Now().Add(time.Hour), Units: 1, ModelBudgetDirectory: rdadtest.PrivateTempDir(t),
				Context: &rfcContextGrant{Generation: 2, Operator: "catalog-operator", OperatorCatalogOnly: true, DataClass: "synthetic"},
			}
		}
		saveRecoveryJSON(t, catalog.path, catalog)
		return f
	}

	t.Run("fresh intake waits for current catalog", func(t *testing.T) {
		f := prepare(t)
		f.call("POST", "/github-20/issues/read", "owner", map[string]any{
			"generation": 2, "operationId": "scoped-read", "issue": "1",
		}, http.StatusForbidden)
		if f.gh.reads != 0 || f.rfc(20).State != "" {
			t.Fatal("the newly scoped RFC admitted an Issue without a loaded catalog")
		}
	})
	t.Run("existing Issue result reconciles without dispatch", func(t *testing.T) {
		f := prepare(t)
		f.call("POST", "/github-10/issues/reconcile", "owner", map[string]any{
			"generation": 2, "operationId": "previous-create",
		}, http.StatusOK)
		if k := f.rfc(10); k.SourceSHA == "" || k.Admission != nil || f.gh.posts != 1 {
			t.Fatal("reconciliation lost the original Issue or repeated its creation")
		}

		// Loading the scope cannot retroactively supply the original Bundle,
		// preset or source approval missing from the durable legacy receipt.
		f.s.rfcAdmission = &localRFCAdmission{required: func(id admission.Identity) bool {
			return id == (admission.Identity{Project: "github-10", Generation: 2})
		}}
		f.s.rfcRunner = func(context.Context, rfcRequest, func() error) (rfcResult, error) {
			t.Fatal("the model runner was called without a frozen WP-02 admission")
			return rfcResult{}, nil
		}
		f.driveRFCs()
		if k := f.rfc(10); k.State != "stopped" || k.Reason != "admission_unavailable" ||
			k.ExecutionID != "" || k.ReservedUnits != 0 || k.SourceSHA == "" {
			t.Fatalf("missing admission did not stop the RFC before charging budget: %+v", k)
		}
	})
}

func TestWP02OrdinaryControllerContextIntake(t *testing.T) {
	t.Run("evidence after rebuild", func(t *testing.T) { testWP02OrdinaryControllerContextIntake(t, "") })
	t.Run("original revoked before decision", func(t *testing.T) { testWP02OrdinaryControllerContextIntake(t, "decision") })
	t.Run("owner revoked while queued", func(t *testing.T) { testWP02OrdinaryControllerContextIntake(t, "queued") })
	t.Run("operator revoked after index search", func(t *testing.T) { testWP02OrdinaryControllerContextIntake(t, "search") })
	t.Run("owner revoked at model boundary", func(t *testing.T) { testWP02OrdinaryControllerContextIntake(t, "model") })
}

func testWP02OrdinaryControllerContextIntake(t *testing.T, revokeAt string) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("local catalog locks require Linux or macOS")
	}
	const origin = "https://models.example.invalid"
	expires := time.Now().Add(time.Hour).UTC()
	material, ledger := rdadtest.PrivateTempDir(t), rdadtest.PrivateTempDir(t)
	secrets := rdadtest.PrivateTempDir(t)
	writeSecret := func(name, text string) string {
		t.Helper()
		path := filepath.Join(secrets, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	config := &rfcContextConfig{
		Version: 1, CatalogDirectory: material, EmbeddingLedgerDirectory: ledger,
		Originals: rfcOriginalsConfig{Endpoint: "originals.example.invalid", Region: "us-east-1", Bucket: "fixture-originals",
			CredentialsFile: writeSecret("s3", `{"AccessKey":"fixture-s3","SecretKey":"fixture-secret"}`), RetentionDays: 7},
		QdrantOrigin: "https://index.example.invalid", QdrantCollection: "fixture", QdrantKeyFile: writeSecret("index", "fixture-index"),
		ResponsesEndpoint: origin + "/v1/responses", GatewayID: "fixture-gateway",
		EmbeddingKeyFile: writeSecret("embed", "fixture-embed"), EmbeddingResponseModel: "embed-v1",
		Index: admission.IndexConfig{Environment: "fixture", Revision: "1", Chunking: "whole-v1", EmbedDeployment: "embed-v1",
			SearchVersion: "1", EmbedRoute: origin + "/v1/embeddings", Dimensions: 3, Limit: 1},
		EmbeddingBudget: admission.EmbedPolicy{Revision: "1", Currency: "USD", Expires: expires, TotalMicros: 4,
			Original: admission.EmbedBudget{Calls: 2, MaxBytes: 1024, ReserveMicros: 1}, Query: admission.EmbedBudget{Calls: 2, MaxBytes: 1024, ReserveMicros: 1}},
	}
	preparation := func(grant *rfcContextGrant) *rfcPreparationGrant {
		return &rfcPreparationGrant{Expires: expires, Units: 1, ModelBudgetDirectory: rdadtest.PrivateTempDir(t), Context: grant}
	}
	projectConfig := &projectCatalog{RFCContext: config, Registrars: []string{"owner-a", "owner-b", "legacy", "operator"},
		RemoteRepositories: []remoteRepositoryGrant{
			{RepositoryID: 10, InstallationID: 20, Actors: []string{"owner-a"}, AllowCreate: true,
				RFCPreparation: preparation(&rfcContextGrant{Generation: 2, Operator: "operator", OperatorCatalogOnly: true, DataClass: "synthetic-github-10"})},
			{RepositoryID: 20, InstallationID: 30, Actors: []string{"owner-b"},
				RFCPreparation: preparation(&rfcContextGrant{Generation: 2, Operator: "operator", OperatorCatalogOnly: true, DataClass: "synthetic-github-20", Search: true, Query: true})},
			{RepositoryID: 30, InstallationID: 40, Actors: []string{"legacy"}, RFCPreparation: preparation(nil)},
		}}
	projectConfig.RemoteRepositories[0].Actors = []string{"owner-a", "operator"}
	if err := projectConfig.validateRFCContext(); err == nil {
		t.Fatal("a catalog-only operator was accepted as a repository actor")
	}
	projectConfig.RemoteRepositories[0].Actors = []string{"owner-a"}
	registrars := projectConfig.Registrars
	projectConfig.Registrars = []string{"owner-a", "owner-b", "legacy"}
	if err := projectConfig.validateRFCContext(); err != nil || projectConfig.canOperateRFCCatalog(&projectConfig.RemoteRepositories[0]) {
		t.Fatalf("removing the delegated registrar did not revoke only its authority: %v", err)
	}
	projectConfig.Registrars = registrars
	gh := &fixtureGitHub{sourceBody: "synthetic source", repositories: map[int64]v02GitHubRoute{
		10: {Installation: 20, FullName: "example/create", Creates: 1},
		20: {Installation: 30, FullName: "example/read"},
		30: {Installation: 40, FullName: "example/legacy"},
	}}
	denyActor := func(actor string) {
		gh.mu.Lock()
		gh.deniedActor = actor
		gh.mu.Unlock()
	}
	f := newIssueFixtureWithCatalog(t, projectConfig, gh)
	f.bindRFCAs(10, "create", "owner-a")
	f.bindRFCAs(20, "read", "owner-b")
	f.bindRFCAs(30, "legacy-read", "legacy")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// Open the same protected paths as ordinary startup. Service clients do
	// not make network requests while loading the catalog and spend policy.
	bootConfig := *config
	bootConfig.CatalogDirectory, bootConfig.EmbeddingLedgerDirectory = rdadtest.PrivateTempDir(t), rdadtest.PrivateTempDir(t)
	f.s.projects.RFCContext = &bootConfig
	boot, err := f.s.openRFCContext()
	must(err)
	boot.attach(f.s)
	must(boot.close())
	f.s.projects.RFCContext = config

	store := &rfcContextFixtureStore{bodies: make(map[string][]byte)}
	points := make(map[admission.PointRef]bool)
	embedCalls := 0
	index := localRFCIndex{
		upsert: func(point admission.PointRef) { points[point] = true },
		search: func(_ admission.IndexConfig, scope []admission.PointRef) []admission.PointRef {
			if revokeAt == "search" {
				denyActor("operator")
			}
			var hits []admission.PointRef
			for _, point := range scope {
				if points[point] {
					hits = append(hits, point)
				}
			}
			return hits
		},
	}
	attachLocal := func() *rfcContextRuntime {
		t.Helper()
		r, err := f.s.bindRFCContext(f.s.projects.RFCContext, material, ledger, store, index,
			func(_ context.Context, _ admission.EmbedRequest, _ string) (admission.EmbedResponse, error) {
				embedCalls++
				return admission.EmbedResponse{Vector: []float64{1, 0, 0}, InputTokens: 2, ProviderRequest: "fixture"}, nil
			}, x509.NewCertPool())
		must(err)
		r.attach(f.s)
		t.Cleanup(func() { _ = r.close() })
		return r
	}
	r := attachLocal()
	create := issueInput{Generation: 2, OperationID: "create", Title: "synthetic Issue", Body: "synthetic body"}
	f.call("POST", "/github-10/issues/create", "owner-a", create, http.StatusForbidden)
	f.call("POST", "/link", "operator", map[string]any{"repositoryId": 10, "generation": 2, "operationId": "operator-link"}, http.StatusForbidden)
	f.call("POST", "/github-10/issues/create", "operator", create, http.StatusForbidden)
	f.call("POST", "/github-10/issues/read", "operator", map[string]any{"generation": 2, "operationId": "operator-read", "issue": "1"}, http.StatusForbidden)
	f.call("POST", "/unlink", "operator", map[string]any{"projectId": "github-10", "generation": 2, "operationId": "operator-unlink"}, http.StatusForbidden)
	if gh.posts != 0 {
		t.Fatal("posted an Issue without an approved context")
	}

	a := admission.Identity{Project: "github-10", Generation: 2}
	b := admission.Identity{Project: "github-20", Generation: 2}
	selectVersion := func(id admission.Identity, actor, version string, body []byte) {
		t.Helper()
		doc := admission.VersionRef{ID: "fixture", Version: version}
		preset := admission.VersionRef{ID: "preset-" + id.Project, Version: version}
		base := "/" + id.Project + "/rfc/"
		register := rfcOriginalInput{SchemaVersion: 1, Generation: id.Generation, ID: doc.ID, Version: version, Source: "synthetic:fixture",
			Body: string(body), ExpiresAt: expires, Purposes: []admission.Permission{admission.ReadOriginal, admission.SendOriginal, admission.SearchOriginal, admission.EmbedOriginal}}
		f.call("POST", base+"originals/register", actor, register, http.StatusForbidden)
		f.call("POST", base+"originals/register", "operator", register, http.StatusOK)
		approve := rfcOriginalInput{SchemaVersion: 1, Generation: id.Generation, ID: doc.ID, Version: version}
		f.call("POST", base+"originals/approve", actor, approve, http.StatusForbidden)
		f.call("POST", base+"originals/approve", "operator", approve, http.StatusOK)
		profile := admission.ModelProfile{GatewayID: config.GatewayID, Model: "fixture-model", ModelVersion: version,
			HarnessVersion: rdad.RFCResponsesHarnessVersion, DataClass: "synthetic-" + id.Project, Currency: "USD",
			ContextTokens: 2048, InputTokens: 1024, OutputTokens: 256, TimeoutSeconds: 5, MaxSeconds: 15, MaxCalls: 1, MaxAttempts: 1}
		issue := rfcPresetInput{SchemaVersion: 1, Generation: id.Generation, ID: preset.ID, Version: version,
			Deployment: "deployment-" + version, LimitMicros: 100, Profile: &profile}
		f.call("POST", base+"presets/issue", actor, issue, http.StatusForbidden)
		outOfScope := profile
		outOfScope.DataClass = "another-class"
		issue.Profile = &outOfScope
		f.call("POST", base+"presets/issue", "operator", issue, http.StatusForbidden)
		issue.Profile = &profile
		f.call("POST", base+"presets/issue", "operator", issue, http.StatusNoContent)
		bundle := admission.VersionRef{ID: "fixture", Version: version}
		request := rfcBundleInput{SchemaVersion: 1, Generation: id.Generation, Bundle: bundle, Preset: &preset, Originals: []admission.VersionRef{doc}}
		f.call("POST", base+"bundles/request", "operator", request, http.StatusForbidden)
		f.call("POST", base+"bundles/request", actor, request, http.StatusNoContent)
		accepted := true
		resolve := rfcBundleInput{SchemaVersion: 1, Generation: id.Generation, Bundle: bundle, Approve: &accepted}
		f.call("POST", base+"bundles/resolve", actor, resolve, http.StatusForbidden)
		f.call("POST", base+"bundles/resolve", "operator", resolve, http.StatusNoContent)
	}
	confirmedSelection := func(repo int64, actor string, githubID int64) *intakeSelection {
		t.Helper()
		var preview struct{ Choices []intakeChoiceView }
		path := fmt.Sprintf("/intake?repositoryId=%d&generation=2", repo)
		must(json.Unmarshal([]byte(f.callAs("GET", path, actor, githubID, nil, http.StatusOK)), &preview))
		if len(preview.Choices) != 1 {
			t.Fatalf("expected one approved intake choice for %s, got %d", actor, len(preview.Choices))
		}
		return &preview.Choices[0].intakeSelection
	}
	original := []byte("same approved source on each project")
	selectVersion(a, "owner-a", "1", original)
	selectVersion(b, "owner-b", "1", original)
	create.Intake = confirmedSelection(10, "owner-a", 0)
	f.call("POST", "/github-10/issues/create", "owner-a", create, http.StatusAccepted)
	selectVersion(a, "owner-a", "2", []byte("later source"))
	must(r.close())

	f.restart()
	r = attachLocal()
	f.call("POST", "/github-10/issues/reconcile", "owner-a", map[string]any{"generation": 2, "operationId": "create"}, http.StatusOK)
	var ownerBID int64
	if revokeAt == "model" {
		ownerBID = 102
	}
	f.callAs("POST", "/github-20/issues/read", "owner-b", ownerBID, issueInput{
		Generation: 2, OperationID: "read", Issue: "1", Intake: confirmedSelection(20, "owner-b", ownerBID),
	}, http.StatusOK)
	f.call("POST", "/github-30/issues/read", "legacy", map[string]any{"generation": 2, "operationId": "legacy-read", "issue": "1"}, http.StatusOK)
	first := f.rfc(10).Admission
	if gh.posts != 1 || first == nil || first.BundleVersion != "1" || first.Preset.Version != "1" ||
		first.Preset.Profile == nil || first.Preset.Profile.ModelVersion != "1" ||
		f.rfc(20).SearchConfig == nil || f.rfc(30).Admission != nil {
		t.Fatal("intake repeated creation, changed a frozen selection or changed a legacy grant")
	}

	// In this test the gateway boundary is a Fixture. Normal startup uses the
	// protected model ledger and the TLS Responses connector in attach.
	modelCalls := 0
	f.s.rfcRunner = func(_ context.Context, req rfcRequest, authorize func() error) (rfcResult, error) {
		if req.ProjectID != "github-30" && (!bytes.Equal(req.Originals["fixture"], original) || req.Admission.Preset.Version != "1") {
			t.Fatal("generation received a different original or preset")
		}
		if revokeAt == "model" && req.ProjectID == "github-20" {
			denyActor("owner-b")
		}
		if err := authorize(); err != nil {
			return rfcResult{}, err
		}
		modelCalls++
		return fixtureRFCResult(&req, 1), nil
	}
	if revokeAt == "queued" {
		denyActor("owner-b")
	}
	readsBeforeDispatch := store.reads
	f.driveRFCs()
	switch revokeAt {
	case "queued", "search", "model":
		k := f.rfc(20)
		if k.State != "stopped" || k.Draft != nil || modelCalls != 2 ||
			f.rfc(10).State != "ready" || f.rfc(30).State != "ready" {
			t.Fatalf("lost host access did not stop only the affected scope: RFC=%+v, model sends=%d", k, modelCalls)
		}
		switch revokeAt {
		case "queued":
			if k.Reason != "access_denied" || k.ReservedUnits != 0 || embedCalls != 0 || store.reads-readsBeforeDispatch != 1 {
				t.Fatalf("queued revocation: reason=%s, reserved=%d, embeddings=%d, reads=%d", k.Reason,
					k.ReservedUnits, embedCalls, store.reads-readsBeforeDispatch)
			}
		case "search":
			if k.Reason != "search_unavailable" || k.ReservedUnits != 0 || embedCalls != 2 || store.reads-readsBeforeDispatch != 2 {
				t.Fatalf("search revocation: reason=%s, reserved=%d, embeddings=%d, reads=%d", k.Reason,
					k.ReservedUnits, embedCalls, store.reads-readsBeforeDispatch)
			}
		case "model":
			if k.SourceActorID != ownerBID || k.Reason != "outcome_unknown" || k.ReservedUnits != 1 || embedCalls != 2 {
				t.Fatal("revocation at send lost its actor binding or released an uncertain reservation")
			}
		}
		return
	}
	if modelCalls != 3 || f.rfc(10).State != "ready" || f.rfc(20).State != "ready" || f.rfc(30).State != "ready" {
		t.Fatalf("expected two scoped drafts and a legacy draft, got %d sends", modelCalls)
	}
	proofA := wp02ActiveRFC(t, f, a.Project, "owner-a").Provenance
	if proofA == nil || proofA.Bundle.Version != "1" || proofA.Preset.Version != "1" || proofA.GatewayID != config.GatewayID ||
		proofA.Deployment != "deployment-1" || len(proofA.Originals) != 1 || proofA.Originals[0].Version != "1" ||
		proofA.Originals[0].Source != "synthetic:fixture" || proofA.Originals[0].SHA256 != fixtureHash(original) || proofA.IndexSHA256 != "" {
		t.Fatalf("the create draft did not expose its frozen direct sources: %+v", proofA)
	}
	k := f.rfc(20)
	proofB := wp02ActiveRFC(t, f, b.Project, "owner-b").Provenance
	if len(k.SearchEvidence) != 1 || proofB == nil || proofB.IssueSHA256 != k.SourceSHA || proofB.AdmissionSHA256 != k.AdmissionDigest ||
		proofB.ExecutionID != k.ExecutionID || proofB.IndexSHA256 != k.SearchConfig.Digest() || len(proofB.Originals) != 1 ||
		proofB.SHA256 == "" || proofB.SHA256 != k.ProvenanceSHA256 || proofB.SHA256 != proofB.digest() ||
		proofB.Originals[0].SearchSHA256 != k.SearchEvidence[0].Digest() || proofB.Originals[0].ChunkID != k.SearchEvidence[0].Point.ChunkID ||
		proofB.Originals[0].SHA256 != proofA.Originals[0].SHA256 || proofB.Preset.ID == proofA.Preset.ID {
		t.Fatalf("the read draft did not expose its scoped search record: %+v", proofB)
	}
	var operatorList struct{ Projects []remoteProjectView }
	must(json.Unmarshal([]byte(f.call("GET", "", "operator", nil, http.StatusOK)), &operatorList))
	for i := range operatorList.Projects {
		id := operatorList.Projects[i].ID
		if id == a.Project || id == b.Project {
			t.Fatal("a catalog-only operator could read the owner's scoped project")
		}
	}
	if revokeAt == "decision" {
		f.call("POST", "/github-20/rfc/originals/revoke", "operator", rfcOriginalInput{SchemaVersion: 1, Generation: b.Generation,
			ID: "fixture", Version: "1"}, http.StatusOK)
		view := wp02ActiveRFC(t, f, b.Project, "owner-b")
		if view.Draft != nil || view.Provenance != nil || view.CanDecide || !view.DraftRestricted {
			t.Fatal("the draft exposed restricted content or decision actions after revocation")
		}
		f.call("POST", "/github-20/rfc/decide", "owner-b", map[string]any{
			"generation": 2, "version": k.Version, "action": "adopt",
		}, http.StatusForbidden)
		if !reflect.DeepEqual(wp02ActiveRFC(t, f, a.Project, "owner-a").Provenance, proofA) ||
			f.rfc(20).Decision != nil || modelCalls != 3 {
			t.Fatal("revocation changed another project's evidence or admitted a new decision or send")
		}
		return
	}
	denyActor("operator")
	f.call("POST", "/github-20/rfc/originals/revoke", "operator", rfcOriginalInput{SchemaVersion: 1, Generation: b.Generation,
		ID: "fixture", Version: "1"}, http.StatusForbidden)
	denyActor("owner-b")
	gh.mu.Lock()
	readsBeforeRevocationCheck := gh.reads
	gh.mu.Unlock()
	f.call("POST", "/github-20/rfc/decide", "owner-b", map[string]any{
		"generation": b.Generation, "version": k.Version, "action": "adopt",
	}, http.StatusForbidden)
	f.call("POST", "/github-20/issues/read", "owner-b", map[string]any{
		"generation": b.Generation, "operationId": "actor-revoked-read", "issue": "1",
	}, http.StatusForbidden)
	var restrictedList struct{ Projects []remoteProjectView }
	must(json.Unmarshal([]byte(f.call("GET", "", "owner-b", nil, http.StatusOK)), &restrictedList))
	for i := range restrictedList.Projects {
		project := &restrictedList.Projects[i]
		if project.ID == b.Project && (project.RFC != nil || len(project.Goals) != 0) {
			t.Fatal("the revoked owner can still view private issue and RFC content")
		}
	}
	if f.rfc(20).Decision != nil || modelCalls != 3 {
		t.Fatal("a revoked actor changed the accepted RFC or authorized another send")
	}
	gh.mu.Lock()
	readsAfterRevocationCheck := gh.reads
	gh.deniedActor = ""
	gh.mu.Unlock()
	if readsAfterRevocationCheck != readsBeforeRevocationCheck {
		t.Fatal("the revoked owner triggered an upstream issue read")
	}
	assertWP02DraftRequiresProvenance(t, f, b.Project, "owner-b")
	legacy := wp02ActiveRFC(t, f, "github-30", "legacy")
	if legacy.Draft == nil || !legacy.CanDecide || legacy.DraftRestricted {
		t.Fatal("existing RFC without scoped admission lost its normal review")
	}
	clear(points)
	rebuild := map[string]any{"schemaVersion": 1, "generation": b.Generation, "executionId": k.ExecutionID}
	f.call("POST", "/github-20/rfc/index/rebuild", "owner-b", rebuild, http.StatusForbidden)
	f.call("POST", "/github-20/rfc/index/rebuild", "operator", rebuild, http.StatusNoContent)
	if len(points) != 1 || modelCalls != 3 || !reflect.DeepEqual(wp02ActiveRFC(t, f, b.Project, "owner-b").Provenance, proofB) {
		t.Fatal("rebuilding the index changed the sealed proof, indexed another project or sent another RFC")
	}
	live, err := f.s.currentRemoteCatalog()
	must(err)
	owners := []struct {
		repo  int64
		owner string
		id    int64
		phase string
	}{{10, "owner-a", 101, "create-phase"}, {20, "owner-b", 102, "read-phase"}}
	for i, item := range owners {
		drafts, err := rdadRealPath(rdadtest.PrivateTempDir(t))
		must(err)
		live.Projects = append(live.Projects, projectSpec{projectName: projectName{ID: item.phase, Name: item.phase},
			Config: filepath.Join(rdadtest.PrivateTempDir(t), "phase.json"), PlanningOnly: true})
		live.RemoteRepositories[i].Planning = &initialPlanningGrant{Generation: 2, Phase: item.phase,
			Owner:  github.ProjectNotificationRecipient{Login: item.owner, UserID: item.id},
			Drafts: drafts, Expires: expires}
	}
	saveRecoveryJSON(t, live.path, live)
	for _, item := range owners {
		f.callAs("POST", "/"+remoteID(item.repo)+"/rfc/decide", item.owner, item.id, map[string]any{
			"generation": 2, "version": f.rfc(item.repo).Version, "action": "adopt",
		}, http.StatusOK)
		if decision := f.rfc(item.repo).Decision; decision == nil || decision.Actor != item.owner {
			t.Fatal("Web decision linked to the wrong owner")
		}
	}

	planning := func(repo int64, actor string, actorID int64) *initialPlanningView {
		t.Helper()
		raw := f.callAs("GET", "", actor, actorID, nil, http.StatusOK)
		var list struct{ Projects []remoteProjectView }
		must(json.Unmarshal([]byte(raw), &list))
		for i := range list.Projects {
			if list.Projects[i].RepositoryID == repo && list.Projects[i].State == "active" {
				return list.Projects[i].Planning
			}
		}
		return nil
	}
	wantA, wantB := admission.VersionRef{ID: "preset-github-10", Version: "2"}, admission.VersionRef{ID: "preset-github-20", Version: "1"}
	verifyDefault := func(view *initialPlanningView, want admission.VersionRef) {
		t.Helper()
		if view == nil || view.DefaultModelPreset == nil || *view.DefaultModelPreset != want || view.Start != nil && view.Start.CanStart {
			t.Fatalf("unexpected default or independent start permission: %+v", view)
		}
	}
	verifyDefault(planning(10, "owner-a", 101), wantA)
	verifyDefault(planning(20, "owner-b", 102), wantB)
	if planning(10, "owner-a", 999) != nil || planning(10, "operator", 0) != nil {
		t.Fatal("project permissions alone exposed the owner's preset")
	}
	testWP02PlanningDeniesStartWithoutGrant(t, f, &live.RemoteRepositories[1])
	verifyDefault(planning(20, "owner-b", 102), wantB)
	testWP02ProposalRechecksPreset(t, f, live, &live.RemoteRepositories[1])
	f.call("POST", "/github-10/rfc/presets/revoke", "operator", rfcPresetInput{
		SchemaVersion: 1, Generation: a.Generation, ID: wantA.ID, Version: wantA.Version,
	}, http.StatusNoContent)
	if view := planning(10, "owner-a", 101); view == nil || view.DefaultModelPreset != nil || f.rfc(10).Admission.Preset.Version != "1" {
		t.Fatal("revocation left a default visible or changed the historical RFC preset")
	}

	// Revocation of a scoped grant cannot silently switch the same running
	// Controller to the legacy path or stop work in another repository.
	live, err = f.s.currentRemoteCatalog()
	must(err)
	live.RemoteRepositories[0].RFCPreparation.Context = nil
	saveRecoveryJSON(t, live.path, live)
	record, err := f.s.readRemoteRecord(10)
	must(err)
	if !f.s.rfcAdmission.applies(&record.Generations[len(record.Generations)-1]) {
		t.Fatal("removed live grant bypassed the configured admission gate")
	}
	if _, err := r.catalog.Candidate("owner-a", a); err == nil {
		t.Fatal("removed live grant still allowed a selection")
	}
	if _, err := r.catalog.Candidate("owner-b", b); err != nil {
		t.Fatalf("another repository lost its context: %v", err)
	}
	live.RemoteRepositories[1].RFCPreparation.Expires = time.Now().Add(-time.Minute)
	saveRecoveryJSON(t, live.path, live)
	verifyDefault(planning(20, "owner-b", 102), wantB)
	if _, err := r.catalog.Candidate("owner-b", b); err == nil {
		t.Fatal("showing the default reopened an expired RFC execution grant")
	}
}

func assertWP02DraftRequiresProvenance(t *testing.T, f *issueFixture, project, owner string) {
	t.Helper()
	repoID, err := remoteRepoID(project)
	if err != nil {
		t.Fatal(err)
	}
	record, err := f.s.readRemoteRecord(repoID)
	if err != nil {
		t.Fatal(err)
	}
	p := &record.Generations[len(record.Generations)-1]
	saved := p.RFC
	defer func() {
		p.RFC = saved
		if err := f.s.writeRemoteRecord(repoID, record); err != nil {
			t.Error(err)
		}
	}()
	for _, missingProfile := range []bool{false, true} {
		snapshot, selection := *saved, *saved.Admission
		snapshot.ProvenanceSHA256 = ""
		if missingProfile {
			selection.Preset.Profile = nil
			_, snapshot.AdmissionDigest, err = admission.Freeze(&selection)
			if err != nil {
				t.Fatal(err)
			}
		}
		snapshot.Admission = &selection
		p.RFC = &snapshot
		if err := f.s.writeRemoteRecord(repoID, record); err != nil {
			t.Fatal(err)
		}
		if view := wp02ActiveRFC(t, f, project, owner); view.Draft != nil || view.Provenance != nil || view.CanDecide || !view.DraftRestricted {
			t.Fatalf("draft without provenance was released for review (historical profile: %t)", missingProfile)
		}
		f.call("POST", "/"+project+"/rfc/decide", owner, map[string]any{
			"generation": p.Generation, "version": snapshot.Version, "action": "adopt",
		}, http.StatusForbidden)
		if got := f.rfc(repoID); got.State != "ready" || got.Decision != nil || got.Version != snapshot.Version {
			t.Fatal("the stored draft or decision changed after an unverified adoption attempt")
		}
	}
}

func wp02ActiveRFC(t *testing.T, f *issueFixture, id, actor string) *remoteRFCView {
	t.Helper()
	var list struct{ Projects []remoteProjectView }
	if err := json.Unmarshal([]byte(f.call("GET", "", actor, nil, http.StatusOK)), &list); err != nil {
		t.Fatal(err)
	}
	for i := range list.Projects {
		p := &list.Projects[i]
		if p.ID == id && p.State == "active" && p.RFC != nil {
			return p.RFC
		}
	}
	t.Fatal("active RFC view is absent")
	return nil
}

func testWP02ProposalRechecksPreset(t *testing.T, f *issueFixture, catalog *projectCatalog, grant *remoteRepositoryGrant) {
	t.Helper()
	record, err := f.s.readRemoteRecord(grant.RepositoryID)
	if err != nil {
		t.Fatal(err)
	}
	p := &record.Generations[len(record.Generations)-1]
	id := admission.Identity{Project: p.ID, Generation: p.Generation}
	plan := rdad.Plan{Packages: []rdad.Package{{Attempts: []rdad.Revision{{ProposalPaths: []string{"fixture.txt"}}}}}}
	if f.s.initialModelScopeMatches(p, grant, &plan) {
		t.Fatal("a scoped phase with proposal work accepted a plan without a model scope")
	}
	plan.ModelScope = &id
	if !f.s.initialModelScopeMatches(p, grant, &plan) {
		t.Fatal("the independently installed plan could not bind the current generation")
	}
	spec := catalog.phaseSpec(grant.Planning.Phase)
	stateDir := rdadtest.PrivateTempDir(t)
	binding := projectRegistration{ID: spec.ID, Config: spec.Config, State: stateDir, PlanningOnly: true}
	saveRecoveryJSON(t, filepath.Join(catalog.Directory, spec.ID+".json"), &binding)
	p.LegacyProjectID = spec.ID
	now := time.Now().UTC()
	p.Planning.Start = &initialStartRecord{Phase: spec.ID, StartedAt: &now}
	if err := f.s.writeRemoteRecord(grant.RepositoryID, record); err != nil {
		t.Fatal(err)
	}
	preset := p.RFC.Admission.Preset
	profile := *preset.Profile
	profile.HarnessVersion = rdad.ProposalResponsesHarnessVersion
	preset.ID, preset.Profile = "wp-proposal", &profile
	path := "/" + p.ID + "/rfc/presets/"
	f.call("POST", path+"issue", "operator", rfcPresetInput{SchemaVersion: 1, Generation: id.Generation,
		ID: preset.ID, Version: preset.Version, Profile: &profile, Deployment: preset.Deployment, LimitMicros: preset.LimitMicros}, http.StatusNoContent)
	req := rdad.ModelProposalAdmission{Scope: id, PhaseID: spec.ID, PhaseGrant: spec.Config, StateDir: stateDir, Preset: &preset}
	check := func(request *rdad.ModelProposalAdmission, want error) {
		t.Helper()
		if err := f.s.authorizeModelProposal(context.Background(), request); !errors.Is(err, want) {
			t.Fatalf("current model proposal authorization: got %v, want %v", err, want)
		}
	}
	check(&req, nil)
	wrongGeneration := req
	wrongGeneration.Scope.Generation--
	check(&wrongGeneration, rdad.ErrForbidden)
	f.gh.deny = true
	check(&req, rdad.ErrForbidden)
	f.gh.deny = false
	f.gh.mu.Lock()
	f.gh.deniedActor = grant.Planning.Owner.Login
	f.gh.mu.Unlock()
	check(&req, rdad.ErrForbidden)
	f.gh.mu.Lock()
	f.gh.deniedActor = ""
	f.gh.mu.Unlock()
	f.call("POST", path+"revoke", "operator", rfcPresetInput{SchemaVersion: 1, Generation: id.Generation,
		ID: preset.ID, Version: preset.Version}, http.StatusNoContent)
	check(&req, rdad.ErrForbidden)
}

func testWP02PlanningDeniesStartWithoutGrant(t *testing.T, f *issueFixture, grant *remoteRepositoryGrant) {
	t.Helper()
	rec, err := f.s.readRemoteRecord(grant.RepositoryID)
	if err != nil {
		t.Fatal(err)
	}
	p := &rec.Generations[len(rec.Generations)-1]
	subject, ok := p.planningSubject(grant)
	if !ok {
		t.Fatal("the RFC choice did not reach initial planning")
	}
	parent := ""
	var action initialPlanningAction
	owner := grant.Planning.Owner
	path := "/" + p.ID + "/planning/"
	for _, kind := range []initialGateKind{initialContract, initialPlan} {
		draft := initialDraft{Schema: 1, Kind: kind, Subject: subject, Title: "synthetic draft", Summary: "summary",
			Outcome: "recommendation", SelfReview: "review", Impact: "impact", Contract: parent, Evidence: map[string]string{}}
		for _, field := range initialEvidence[kind] {
			draft.Evidence[field] = "synthetic evidence"
		}
		if kind == initialPlan {
			draft.PhaseGrant = fixtureHash([]byte("fixture phase grant"))
			draft.Work = []initialPlanWork{{ID: "WP-following"}}
		}
		saveRecoveryJSON(t, filepath.Join(grant.Planning.Drafts, string(kind)+".json"), &draft)
		if err := f.s.driveInitialPlanning(context.Background(), grant.RepositoryID); err != nil {
			t.Fatal(err)
		}
		rec, err = f.s.readRemoteRecord(grant.RepositoryID)
		if err != nil {
			t.Fatal(err)
		}
		state := rec.Generations[len(rec.Generations)-1].Planning
		if state == nil {
			t.Fatalf("missing state after reading the %s draft", kind)
		}
		gate := state.Contract
		if kind == initialPlan {
			gate = state.Plan
		}
		if gate == nil {
			t.Fatalf("missing gate for %s", kind)
		}
		action = initialPlanningAction{Generation: p.Generation, RequestID: gate.Request, Version: gate.Version, Action: "approve"}
		f.callAs("POST", path+string(kind), owner.Login, owner.UserID, action, http.StatusOK)
		parent = gate.Version
	}
	action.Action = ""
	f.callAs("POST", path+"start", owner.Login, owner.UserID, action, http.StatusForbidden)
}
