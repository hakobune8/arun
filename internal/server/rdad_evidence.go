// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/evidence"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
	"github.com/lib/pq"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/s3utils"
)

// The owner grant pins public installation coordinates. Credentials come from
// the Controller deployment and are never included in HTTP results or errors.
type archiveConfig struct {
	Endpoint      string `json:"endpoint"`
	Region        string `json:"region"`
	Bucket        string `json:"bucket"`
	RestoreBucket string `json:"restoreBucket"`
	Operator      string `json:"operator"`
	RepositoryID  int64  `json:"repositoryId,omitempty"`
	Generation    int64  `json:"generation"`
	RetentionDays int    `json:"retentionDays"`
}

func (a *archiveConfig) valid() bool {
	return a != nil && a.RepositoryID >= 0 && a.Generation > 0 && a.RetentionDays > 0 && a.RetentionDays <= 36500 && a.Endpoint != "" && !strings.ContainsAny(a.Endpoint, "/@?#") && a.Region != "" && a.Operator != "" && a.Bucket != a.RestoreBucket && s3utils.CheckValidBucketNameStrict(a.Bucket) == nil && s3utils.CheckValidBucketNameStrict(a.RestoreBucket) == nil
}

func (a *archiveConfig) open() (*evidence.Archive, func(), error) {
	// Only a file reference is inherited by children. The deployment mounts
	// the secret exclusively in the Controller, outside all worker directories.
	path := os.Getenv("ARUN_EVIDENCE_CREDENTIALS_FILE")
	var secret struct{ DatabaseURL, AccessKey, SecretKey, SessionToken string }
	info, err := os.Lstat(path)
	if !a.valid() || !filepath.IsAbs(path) || err != nil || !info.Mode().IsRegular() || !protectedfs.Private(path, info) {
		return nil, nil, errors.New("evidence credentials unavailable")
	}
	raw, err := readWorkerRecord(path, 32<<10)
	if err != nil || json.Unmarshal(raw, &secret) != nil || secret.AccessKey == "" || secret.SecretKey == "" {
		return nil, nil, errors.New("invalid evidence credentials")
	}
	dsn := secret.DatabaseURL
	dbURL, err := url.Parse(dsn)
	if err != nil || (dbURL.Scheme != "postgresql" && dbURL.Scheme != "postgres") || dbURL.Host == "" || dbURL.Query().Get("sslmode") != "verify-full" {
		return nil, nil, errors.New("evidence database requires verified TLS")
	}
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		return nil, nil, errors.New("invalid evidence database configuration")
	}
	s3, err := minio.New(a.Endpoint, &minio.Options{Secure: true, Region: a.Region, Creds: credentials.NewStaticV4(secret.AccessKey, secret.SecretKey, secret.SessionToken), BucketLookup: minio.BucketLookupPath})
	if err != nil {
		return nil, nil, errors.New("invalid evidence object store configuration")
	}
	db := sql.OpenDB(connector)
	return &evidence.Archive{Ledger: evidence.Postgres{DB: db}, Objects: evidence.S3{Client: s3}, Bucket: a.Bucket, RestoreBucket: a.RestoreBucket, Retention: time.Duration(a.RetentionDays) * 24 * time.Hour}, func() { _ = db.Close() }, nil
}

type projectEvidence struct {
	controller *rdad.Controller
	remote     *verifylink.Client
	scope      func() (string, int64, error)
	open       func() (*evidence.Archive, func(), error)
}

func (s *Server) evidenceScope(cfg *rdadConfig) (project string, generation int64, scopeErr error) {
	if s.projectBinding == nil || s.projectRegistry == nil {
		return "", 0, rdad.ErrForbidden
	}
	current, err := s.readPhaseConfig()
	if err != nil || current.Archive == nil || !reflect.DeepEqual(cfg.Archive, current.Archive) || !reflect.DeepEqual(cfg.IndependentVerifier, current.IndependentVerifier) || current.Plan.Revoked || !time.Now().Before(current.Plan.Expires) {
		return "", 0, rdad.ErrForbidden
	}
	id := s.projectBinding.ID
	p, err := s.projectRegistry.findRemoteGeneration(func(p *remoteProject) bool { return p.LegacyProjectID == id })
	if err != nil {
		return "", 0, err
	}
	// Static projects reserve their private registration for life.
	if p == nil && cfg.Archive.RepositoryID == 0 && cfg.Archive.Generation == 1 {
		return id, 1, nil
	}
	if p == nil || p.State != "active" || p.RepositoryID != cfg.Archive.RepositoryID || p.Generation != cfg.Archive.Generation {
		return "", 0, rdad.ErrForbidden
	}
	return id, p.Generation, nil
}
func (a *projectEvidence) proof(contract verify.Contract, req verify.Request, manifest string) (evidence.Proof, error) {
	project, gen, err := a.scope()
	if err != nil {
		return evidence.Proof{}, err
	}
	st, err := a.controller.Snapshot()
	if err != nil {
		return evidence.Proof{}, err
	}
	for wp, work := range st.Work {
		for i := range work.Attempts {
			attempt := &work.Attempts[i]
			if attempt.ID == req.ExecutionID && attempt.CandidateSHA == req.Commit {
				return evidence.Proof{Subject: evidence.Subject{Project: project, Generation: gen, Phase: st.Phase, WP: wp, Execution: req.ExecutionID, Attempt: req.AttemptID}, Request: req, Contract: contract, Signer: a.remote.Config.PublicKey, Verification: manifest}, nil
			}
		}
	}
	return evidence.Proof{}, rdad.ErrConflict
}
func (a *projectEvidence) verify(ctx context.Context, contract verify.Contract, req verify.Request, run rdad.VerifyFunc) (verify.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var zero verify.Result
	proof, err := a.proof(contract, req, "")
	if err != nil {
		return zero, err
	}
	archive, release, err := a.open()
	if err != nil {
		return zero, err
	}
	defer release()
	// A restart after the reference committed needs neither a fresh worker result
	// nor the local cache. Pending intents still use the original signed job.
	record, err := archive.Ledger.Find(ctx, proof.Subject.ID())
	if err == nil {
		proof.Verification = record.Manifest.Verification
		payload, resumeErr := archive.Resume(ctx, &proof, &record)
		if resumeErr == nil {
			return payload.Result, nil
		}
		if !errors.Is(resumeErr, evidence.ErrObjectAbsent) || record.Current.Version != "" {
			return zero, resumeErr
		}
		// A pending intent proves this job already produced a signed result.
		run = a.remote.Read
	} else if !errors.Is(err, sql.ErrNoRows) {
		return zero, err
	}
	r, err := run(ctx, contract, req)
	if err != nil {
		return zero, err
	}
	raw, err := a.remote.SignedReceipt(contract, req)
	if err != nil {
		return zero, err
	}
	proof.Verification = r.ManifestSHA256
	if err := archive.Save(ctx, &proof, raw); err != nil {
		return zero, err
	}
	return r, nil
}

func (a *projectEvidence) read(ctx context.Context, contract verify.Contract, req verify.Request, manifest string) (verifylink.Payload, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	p, err := a.proof(contract, req, manifest)
	if err != nil {
		return verifylink.Payload{}, err
	}
	archive, release, err := a.open()
	if err != nil {
		return verifylink.Payload{}, err
	}
	defer release()
	return archive.Read(ctx, &p)
}
func (a *projectEvidence) check(ctx context.Context, contract verify.Contract, req verify.Request, manifest string) error {
	p, err := a.read(ctx, contract, req, manifest)
	if err != nil || p.Result.Status != verify.Pass {
		return errors.New("archived signed evidence unavailable; reconcile the recorded object version")
	}
	return nil
}
func (a *projectEvidence) run(ctx context.Context, contract verify.Contract, req verify.Request) (verify.Result, error) {
	r, err := a.verify(ctx, contract, req, a.remote.Run)
	if err != nil {
		return verify.Result{}, fmt.Errorf("%w: reconcile the signed receipt, storage and evidence ledger", rdad.ErrVerifierPending)
	}
	return r, nil
}

func (s *Server) projectArchive(c *rdad.Controller, cfg *rdadConfig, remote *verifylink.Client) *projectEvidence {
	open := cfg.Archive.open
	if s.projectRegistry != nil && s.projectRegistry.openEvidenceArchive != nil {
		open = func() (*evidence.Archive, func(), error) { return s.projectRegistry.openEvidenceArchive(*cfg.Archive) }
	}
	return &projectEvidence{controller: c, remote: remote, scope: func() (string, int64, error) { return s.evidenceScope(cfg) }, open: open}
}

// Only the signed original in the ledger-selected version can supply a preview.
func (s *Server) archivedArtifact(ctx context.Context, c *rdad.Controller, cfg *rdadConfig, user *authUser, contract verify.Contract, req verify.Request, manifest, digest, wp string) ([]byte, error) {
	a := s.projectArchive(c, cfg, &verifylink.Client{Config: *cfg.IndependentVerifier})
	signed, err := a.read(ctx, contract, req, manifest)
	if err != nil {
		return nil, err
	}
	data, ok := signed.Files["blobs/"+digest]
	if !ok {
		return nil, evidence.ErrConflict
	}
	if _, err = s.evidenceView(ctx, c, cfg, user, wp); err != nil {
		return nil, err
	}
	return data, nil
}
func (s *Server) evidenceView(ctx context.Context, c *rdad.Controller, cfg *rdadConfig, user *authUser, wp string) (*rdad.State, error) {
	if _, _, err := s.evidenceScope(cfg); err != nil {
		return nil, err
	}
	if !time.Now().Before(user.ExpiresAt) {
		return nil, rdad.ErrForbidden
	}
	if _, ok := s.projectRegistry.legacyProjectNotification(c.ProjectID, user); !ok {
		return nil, rdad.ErrForbidden
	}
	view, err := c.View(ctx, user.Login)
	if err != nil || view.Work[wp] == nil {
		return nil, rdad.ErrForbidden
	}
	return view, nil
}

func recordedEvidence(cfg *rdadConfig, view *rdad.State, wp, manifest string) (verify.Contract, *verify.Result, error) {
	work := view.Work[wp]
	if work == nil || !isWorkerDigest(manifest) {
		return verify.Contract{}, nil, rdad.ErrForbidden
	}
	for i := range cfg.Plan.Packages {
		pkg := &cfg.Plan.Packages[i]
		if pkg.ID != wp {
			continue
		}
		for j := range work.Attempts {
			a := &work.Attempts[j]
			results := append([]verify.Result(nil), a.Rechecks...)
			if a.Verification != nil {
				results = append(results, *a.Verification)
			}
			for k := range results {
				r := &results[k]
				if r.ManifestSHA256 != manifest || r.Manifest.ExecutionID != a.ID || r.Manifest.Commit != a.CandidateSHA {
					continue
				}
				for _, contract := range append([]verify.Contract{pkg.Contract}, pkg.RecheckContracts...) {
					if sum, err := verify.ContractDigest(contract); err == nil && sum == r.Manifest.ContractSHA256 {
						return contract, r, nil
					}
				}
			}
		}
	}
	return verify.Contract{}, nil, rdad.ErrConflict
}
