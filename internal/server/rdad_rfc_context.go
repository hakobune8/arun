// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
	"github.com/hakobune8/arun/internal/rdad/evidence"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/s3utils"
)

type rfcContextGrant struct {
	Generation int64  `json:"generation"`
	Operator   string `json:"operator"`
	DataClass  string `json:"dataClass"`
	Search     bool   `json:"search"`
	Query      bool   `json:"query"`

	OperatorCatalogOnly bool `json:"operatorCatalogOnly,omitempty"`
}

type rfcOriginalsConfig struct {
	Endpoint        string `json:"endpoint"`
	Region          string `json:"region"`
	Bucket          string `json:"bucket"`
	CredentialsFile string `json:"credentialsFile"`
	CAFile          string `json:"caFile,omitempty"`
	RetentionDays   int    `json:"retentionDays"`
}

type rfcContextConfig struct {
	Version                  int                   `json:"version"`
	CatalogDirectory         string                `json:"catalogDirectory"`
	EmbeddingLedgerDirectory string                `json:"embeddingLedgerDirectory"`
	Originals                rfcOriginalsConfig    `json:"originals"`
	QdrantOrigin             string                `json:"qdrantOrigin"`
	QdrantCollection         string                `json:"qdrantCollection"`
	QdrantKeyFile            string                `json:"qdrantKeyFile"`
	QdrantCAFile             string                `json:"qdrantCAFile,omitempty"`
	ResponsesEndpoint        string                `json:"responsesEndpoint"`
	GatewayID                string                `json:"gatewayId"`
	LiteLLMCAFile            string                `json:"liteLLMCAFile,omitempty"`
	EmbeddingKeyFile         string                `json:"embeddingKeyFile"`
	EmbeddingResponseModel   string                `json:"embeddingResponseModel"`
	Index                    admission.IndexConfig `json:"index"`
	EmbeddingBudget          admission.EmbedPolicy `json:"embeddingBudget"`
}

func rfcHTTPSOrigin(endpoint, path string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || endpoint != "https://"+u.Host+path {
		return ""
	}
	return "https://" + u.Host
}

func (cat *projectCatalog) validateRFCContext() error {
	c := cat.RFCContext
	if c != nil {
		origin := rfcHTTPSOrigin(c.ResponsesEndpoint, "/v1/responses")
		if c.Version != 1 || !remoteOperationID.MatchString(c.GatewayID) || origin == "" || rfcHTTPSOrigin(c.Index.EmbedRoute, "/v1/embeddings") != origin ||
			rfcHTTPSOrigin(c.QdrantOrigin, "") == "" || rfcHTTPSOrigin("https://"+c.Originals.Endpoint, "") == "" ||
			c.Originals.Region == "" || c.Originals.RetentionDays < 1 || c.Originals.RetentionDays > 36500 ||
			s3utils.CheckValidBucketNameStrict(c.Originals.Bucket) != nil {
			return errors.New("invalid RFC context service configuration")
		}
	}
	for i := range cat.RemoteRepositories {
		repo := &cat.RemoteRepositories[i]
		if repo.RFCPreparation == nil || repo.RFCPreparation.Context == nil {
			continue
		}
		grant := repo.RFCPreparation.Context
		if c == nil || grant.Generation < 1 || !remoteOperationID.MatchString(grant.DataClass) || (grant.Query && !grant.Search) || grant.Operator == "" ||
			strings.TrimSpace(grant.Operator) != grant.Operator || repo.RFCPreparation.ModelBudgetDirectory == "" {
			return errors.New("invalid repository RFC context grant")
		}
		if grant.OperatorCatalogOnly && !cat.canOperateRFCCatalog(repo) {
			return errors.New("a catalog-only RFC operator must be registered separately from the repository actors")
		}
	}
	return nil
}

func (cat *projectCatalog) canOperateRFCCatalog(repo *remoteRepositoryGrant) bool {
	grant := repo.RFCPreparation.Context
	if !cat.canRegister(grant.Operator) {
		return false
	}
	repositoryActor := slices.ContainsFunc(repo.Actors, func(actor string) bool { return strings.EqualFold(actor, grant.Operator) })
	if grant.OperatorCatalogOnly {
		return !repositoryActor
	}
	return repositoryActor
}

func (cat *projectCatalog) catalogOnlyRFCGrant(actor string, repository, generation int64) (*remoteRepositoryGrant, error) {
	for i := range cat.RemoteRepositories {
		repo := &cat.RemoteRepositories[i]
		if repo.RepositoryID != repository || repo.RFCPreparation == nil || repo.RFCPreparation.Context == nil {
			continue
		}
		grant := repo.RFCPreparation.Context
		if grant.OperatorCatalogOnly && grant.Generation == generation && strings.EqualFold(grant.Operator, actor) && cat.canOperateRFCCatalog(repo) {
			return repo, nil
		}
	}
	return nil, rdad.ErrForbidden
}

type rfcContextRuntime struct {
	admission     *localRFCAdmission
	catalog       *admission.Catalog
	embedding     *admission.EmbedGate
	modelCA       *x509.CertPool
	presetAllowed func(admission.Identity, admission.Preset) bool
}

func (r *rfcContextRuntime) close() error {
	return errors.Join(r.embedding.Close(), r.catalog.Close())
}

func (r *rfcContextRuntime) attach(s *Server) {
	s.rfcContext = r
	s.rfcAdmission = r.admission
	s.rfcInspect = inspectModelRFC
	s.rfcRunner = func(ctx context.Context, request rfcRequest, authorize func() error) (rfcResult, error) {
		if request.Admission == nil {
			return runModelRFC(ctx, request, authorize)
		}
		if preset := &request.Admission.Preset; !r.presetAllowed(request.Admission.Identity, *preset) || preset.Profile.HarnessVersion != rdad.RFCResponsesHarnessVersion {
			return request.modelResult(rdad.RFCModelOutcome{}, nil, true)
		}
		return runBoundModelRFC(ctx, &request, authorize, func(ctx context.Context, directory, execution string, input *rdad.RFCModelInput, authorize func() error) (rdad.RFCModelOutcome, error) {
			return rdad.ModelGatewayRFCWithTLSRoots(ctx, directory, execution, input, authorize, r.modelCA)
		})
	}
}

func rfcContextSecret(path string) ([]byte, error) {
	name, err := rdadRealPath(path)
	if err != nil {
		return nil, errors.New("RFC context credential unavailable")
	}
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || !protectedfs.Private(name, info) {
		return nil, errors.New("RFC context credential must be a private regular file")
	}
	return readWorkerRecord(name, 16<<10)
}

func rfcContextRoots(path string) (*x509.CertPool, error) {
	if path == "" {
		return x509.SystemCertPool()
	}
	name, err := rdadRealPath(path)
	if err != nil {
		return nil, errors.New("RFC context trust bundle unavailable")
	}
	data, err := readWorkerRecord(name, 1<<20)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(data) {
		return nil, errors.New("invalid RFC context trust bundle")
	}
	return roots, nil
}

func (c *rfcOriginalsConfig) open() (evidence.S3Originals, error) {
	var auth struct{ AccessKey, SecretKey, SessionToken string }
	raw, err := rfcContextSecret(c.CredentialsFile)
	if err != nil || decodeProtectedBytes(raw, &auth) != nil || auth.AccessKey == "" || auth.SecretKey == "" {
		return evidence.S3Originals{}, errors.New("RFC original storage credentials unavailable")
	}
	trust, err := rfcContextRoots(c.CAFile)
	if err != nil {
		return evidence.S3Originals{}, err
	}
	client, err := minio.New(c.Endpoint, &minio.Options{
		Secure: true, Region: c.Region, BucketLookup: minio.BucketLookupPath,
		Creds:     credentials.NewStaticV4(auth.AccessKey, auth.SecretKey, auth.SessionToken),
		Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: trust}},
	})
	if err != nil {
		return evidence.S3Originals{}, errors.New("invalid RFC original object store")
	}
	return evidence.S3Originals{S3: evidence.S3{Client: client}, Bucket: c.Bucket}, nil
}

func (s *Server) openRFCContext() (*rfcContextRuntime, error) {
	c := s.projects.RFCContext
	catalog, err := rdadRealPath(c.CatalogDirectory)
	if err != nil {
		return nil, errors.New("RFC context catalog directory unavailable")
	}
	ledger, err := rdadRealPath(c.EmbeddingLedgerDirectory)
	if err != nil || rdadWithin(catalog, ledger) || rdadWithin(ledger, catalog) ||
		rdadWithin(s.projects.Directory, catalog) || rdadWithin(s.projects.Directory, ledger) ||
		rdadWithin(catalog, s.projects.Directory) || rdadWithin(ledger, s.projects.Directory) {
		return nil, errors.New("RFC context catalog and embedding ledger require separate private directories")
	}
	objects, err := c.Originals.open()
	if err != nil {
		return nil, err
	}
	modelCA, err := rfcContextRoots(c.LiteLLMCAFile)
	if err != nil {
		return nil, err
	}
	qTrust, err := rfcContextRoots(c.QdrantCAFile)
	if err != nil {
		return nil, err
	}
	qKey, err := rfcContextSecret(c.QdrantKeyFile)
	if err != nil {
		return nil, err
	}
	eKey, err := rfcContextSecret(c.EmbeddingKeyFile)
	if err != nil || strings.TrimSpace(string(qKey)) == strings.TrimSpace(string(eKey)) {
		return nil, errors.New("RFC context requires separate index and embedding credentials")
	}
	index, err := admission.NewQdrantIndex(c.QdrantOrigin, c.QdrantCollection, strings.TrimSpace(string(qKey)), &c.Index, qTrust)
	if err != nil {
		return nil, err
	}
	send, err := admission.NewE5Embedding(c.Index.EmbedRoute, c.Index.EmbedDeployment, c.EmbeddingResponseModel, strings.TrimSpace(string(eKey)), modelCA)
	if err != nil {
		return nil, err
	}
	runtime, err := s.bindRFCContext(c, catalog, ledger, objects, index, send, modelCA)
	if err == nil {
		runtime.admission.search.ValidateIndex = index.ValidateCollection
	}
	return runtime, err
}

type rfcContextScope struct {
	repository   int64
	installation int64
	grant        rfcContextGrant
}

func (s *Server) bindRFCContext(c *rfcContextConfig, catalogPath, ledgerPath string, objects admission.OriginalStore, index admission.SearchIndex, send admission.EmbedDispatch, modelCA *x509.CertPool) (*rfcContextRuntime, error) {
	scopes := make(map[admission.Identity]rfcContextScope)
	for i := range s.projects.RemoteRepositories {
		repo := &s.projects.RemoteRepositories[i]
		if repo.RFCPreparation == nil || repo.RFCPreparation.Context == nil {
			continue
		}
		grant := *repo.RFCPreparation.Context
		id := admission.Identity{Project: remoteID(repo.RepositoryID), Generation: grant.Generation}
		scopes[id] = rfcContextScope{repository: repo.RepositoryID, installation: repo.InstallationID, grant: grant}
	}
	if len(scopes) == 0 {
		return nil, errors.New("RFC context requires an explicitly scoped repository generation")
	}
	current := func(id admission.Identity, readOnly bool) (owner string, query, ok bool) {
		scope, ok := scopes[id]
		if !ok {
			return "", false, false
		}
		return s.currentRFCContext(c, id, &scope, readOnly)
	}
	cat, err := admission.OpenVersionedCatalog(catalogPath, func(actor string, id admission.Identity, role admission.CatalogRole) bool {
		readOnly := role == admission.CatalogViewDefaultPreset || role == admission.CatalogReviewRFC
		owner, _, ok := current(id, readOnly)
		if !ok {
			return false
		}
		switch role {
		case admission.CatalogOwner, admission.CatalogViewDefaultPreset, admission.CatalogReviewRFC:
			return strings.EqualFold(actor, owner)
		case admission.CatalogOperator:
			return strings.EqualFold(actor, scopes[id].grant.Operator)
		default:
			return false
		}
	}, time.Now, objects)
	if err != nil {
		return nil, err
	}
	embedding, err := admission.OpenEmbedGate(ledgerPath, &c.EmbeddingBudget, send, time.Now)
	if err != nil {
		_ = cat.Close()
		return nil, err
	}
	presetAllowed := func(id admission.Identity, p admission.Preset) bool {
		return c.allowsPreset(scopes[id].grant.DataClass, &p)
	}
	check := func(ctx context.Context, id admission.Identity, doc admission.Original, preset admission.Preset, perm admission.Permission) error {
		_, query, ok := current(id, false)
		if ctx.Err() != nil || !ok {
			return admission.ErrDenied
		}
		switch perm {
		case admission.EmbedOriginal, admission.EmbedQuery:
			if preset.Route != c.Index.EmbedRoute || preset.Deployment != c.Index.EmbedDeployment {
				return admission.ErrDenied
			}
			if perm == admission.EmbedQuery {
				if query && doc == (admission.Original{}) {
					return nil
				}
				return admission.ErrDenied
			}
		default:
			if !presetAllowed(id, preset) || preset.Profile.HarnessVersion != rdad.RFCResponsesHarnessVersion {
				return admission.ErrDenied
			}
		}
		return cat.Check(ctx, id, doc, preset, perm)
	}
	l := &localRFCAdmission{
		review:        cat.CanReviewOriginals,
		required:      func(id admission.Identity) bool { _, ok := scopes[id]; return ok },
		requireSearch: func(id admission.Identity) bool { return scopes[id].grant.Search },
		selectForActor: func(id admission.Identity, actor string) (admission.Selection, error) {
			selection, err := cat.Candidate(actor, id)
			if err != nil || !presetAllowed(id, selection.Preset) || selection.Preset.Profile.HarnessVersion != rdad.RFCResponsesHarnessVersion {
				return admission.Selection{}, admission.ErrDenied
			}
			return selection, nil
		},
		check:             check,
		read:              cat.Read,
		selectSearch:      func(admission.Identity) admission.IndexConfig { return c.Index },
		buildBeforeSearch: true,
		search:            &admission.SearchFlow{Check: check, Read: cat.Read, EmbedScoped: embedding.Execute, Index: index},
	}
	return &rfcContextRuntime{admission: l, catalog: cat, embedding: embedding, modelCA: modelCA, presetAllowed: presetAllowed}, nil
}

func (c *rfcContextConfig) allowsPreset(dataClass string, p *admission.Preset) bool {
	return c != nil && dataClass != "" && p != nil && p.Profile.Valid() && p.Route == c.ResponsesEndpoint &&
		p.Profile.GatewayID == c.GatewayID && p.Profile.DataClass == dataClass &&
		(p.Profile.HarnessVersion == rdad.RFCResponsesHarnessVersion || p.Profile.HarnessVersion == rdad.ProposalResponsesHarnessVersion)
}

func (s *Server) currentRFCContext(c *rfcContextConfig, id admission.Identity, scope *rfcContextScope, readOnly bool) (owner string, query, ok bool) {
	project, err := s.readRemoteRecord(scope.repository)
	if err != nil {
		return "", false, false
	}
	p := &project.Generations[len(project.Generations)-1]
	if p.State != "active" || p.ID != id.Project || p.Generation != id.Generation || strings.EqualFold(p.LinkedBy, scope.grant.Operator) {
		return "", false, false
	}
	current, err := s.currentRemoteCatalog()
	if err != nil || current.RFCContext == nil || *current.RFCContext != *c {
		return "", false, false
	}
	repo, err := current.remoteGrant(p.LinkedBy, scope.repository)
	if err != nil || repo.InstallationID != scope.installation || repo.RFCPreparation == nil ||
		repo.RFCPreparation.Context == nil || (!readOnly && !time.Now().Before(repo.RFCPreparation.Expires)) {
		return "", false, false
	}
	grant := repo.RFCPreparation.Context
	if grant.Generation != id.Generation || grant.Search != scope.grant.Search || grant.DataClass != scope.grant.DataClass ||
		grant.OperatorCatalogOnly != scope.grant.OperatorCatalogOnly ||
		!strings.EqualFold(grant.Operator, scope.grant.Operator) {
		return "", false, false
	}
	if !current.canOperateRFCCatalog(repo) {
		return "", false, false
	}
	return p.LinkedBy, scope.grant.Query && grant.Query, true
}
