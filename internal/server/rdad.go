// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/publish"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func (s *Server) rdadController(cfg rdadConfig) (*rdad.Controller, error) {
	store := filepath.Join(cfg.Directory, "controller")
	artifacts := filepath.Join(cfg.Directory, "evidence")
	engines := filepath.Join(cfg.Directory, "native")
	for _, dir := range []string{store, artifacts, engines, filepath.Join(cfg.Directory, "proposals")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("RDAD storage path is not a private directory")
		}
	}
	adapter := &native.Adapter{SourceRepo: cfg.Repository, StoreDir: engines}
	check := func(ctx context.Context, approved verify.Contract, in verify.Request) (verify.Result, error) {
		return verify.RunWithPolicy(ctx, adapter.GitDir(), artifacts, approved, in, cfg.OutputsDirectory, cfg.EvidencePolicy)
	}
	c, err := rdad.Open(store, cfg.Plan, adapter.Build, check)
	if err != nil {
		return nil, err
	}
	c.Publisher = &publish.Broker{CandidateGitDir: adapter.GitDir(), RemoteRoot: filepath.Join(cfg.Directory, "remotes")}
	if cfg.ProposalDirectory != "" {
		c.Proposals = &rdad.ProposalStore{Inbox: cfg.ProposalDirectory, Directory: filepath.Join(cfg.Directory, "proposals")}
	}
	c.Reconcile = func(ctx context.Context, wp string, a rdad.Attempt) (rdad.WorkerObservation, error) {
		h, err := adapter.ObserveHandle(ctx, a.ID)
		obs := rdad.WorkerObservation{ExecutionID: a.ID, Generation: a.Generation}
		if err != nil {
			return obs, err
		}
		if !h.Started && !h.Terminal {
			return obs, rdad.ErrWorkerAbsent
		}
		obs.Terminal, obs.CandidateSHA = h.Terminal, h.CandidateSHA
		if h.Terminal && h.KnownUsage {
			units := a.Reserved
			revision := a.Revision
			if revision == 0 {
				revision = a.Number
			}
			for _, pkg := range cfg.Plan.Packages {
				if pkg.ID == wp && revision >= 1 && revision <= len(pkg.Attempts) && pkg.Attempts[revision-1].Meter == "files" {
					units = h.ChangedFiles
				}
			}
			if h.CandidateSHA == "" {
				units = h.ChangedFiles
			}
			obs.Units = &units
		}
		return obs, nil
	}
	c.WakeEvidence = func(contract verify.Contract, req verify.Request) (string, error) {
		return verify.OutputReceiptDigest(cfg.OutputsDirectory, contract, req)
	}
	c.CheckEvidence = func(ctx context.Context, contract verify.Contract, in verify.Request, id string) error {
		return verify.CheckEvidence(ctx, artifacts, contract, in, id)
	}
	c.CurrentPlan = func() (rdad.Plan, error) {
		current, err := readRDADConfig(s.rdadPath)
		if err != nil {
			return rdad.Plan{}, err
		}
		if current.StartKey != cfg.StartKey || current.Directory != cfg.Directory || current.Repository != cfg.Repository || current.OutputsDirectory != cfg.OutputsDirectory || current.ProposalDirectory != cfg.ProposalDirectory || current.EvidencePolicy != cfg.EvidencePolicy {
			return rdad.Plan{}, errors.New("RDAD installation changed during operation")
		}
		return current.Plan, nil
	}
	return c, nil
}

// Only an unopened phase may initialize its native handle store. After a restart
// an unreadable store leaves outstanding work indeterminate.
func startRDAD(ctx context.Context, cfg rdadConfig, c *rdad.Controller, key string) (*rdad.State, error) {
	if _, err := c.Snapshot(); errors.Is(err, rdad.ErrNotStarted) {
		if cfg.Plan.Revoked || !time.Now().Before(cfg.Plan.Expires) {
			return nil, rdad.ErrForbidden
		}
		adapter := native.Adapter{SourceRepo: cfg.Repository, StoreDir: filepath.Join(cfg.Directory, "native")}
		if err := adapter.Prepare(ctx); err != nil {
			return nil, err
		}
	}
	return c.Start(ctx, key)
}

func (s *Server) recoverRDAD(ctx context.Context) error {
	cfg, err := readRDADConfig(s.rdadPath)
	if err != nil {
		return err
	}
	c, err := s.rdadController(cfg)
	if err != nil {
		return err
	}
	go func() {
		_, err := c.Snapshot()
		if cfg.StartKey != "" && errors.Is(err, rdad.ErrNotStarted) {
			_, err = startRDAD(ctx, cfg, c, cfg.StartKey)
		} else {
			_, err = c.Pump(ctx)
		}
		if err != nil && !errors.Is(err, rdad.ErrNotStarted) && !errors.Is(err, rdad.ErrBusy) && ctx.Err() == nil {
			slog.Warn("RDAD recovery held", "error", err)
		}
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		last := ""
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				err := c.DriveGranted(ctx)
				if err == nil || errors.Is(err, rdad.ErrNotStarted) || errors.Is(err, rdad.ErrBusy) {
					last = ""
					continue
				}
				if ctx.Err() == nil && last != err.Error() {
					last = err.Error()
					slog.Warn("RDAD phase is waiting", "reason", last)
				}
			}
		}
	}()
	return nil
}

func rdadFailure(w http.ResponseWriter, status int, reason string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
}

func rdadStateResponse(w http.ResponseWriter, state *rdad.State, err error) {
	if err != nil {
		status := http.StatusServiceUnavailable
		switch {
		case errors.Is(err, rdad.ErrForbidden):
			status = http.StatusForbidden
		case errors.Is(err, rdad.ErrConflict), errors.Is(err, rdad.ErrBusy):
			status = http.StatusConflict
		case errors.Is(err, rdad.ErrNotStarted):
			status = http.StatusNotFound
		case errors.Is(err, rdad.ErrInvalid):
			status = http.StatusBadRequest
		}
		rdadFailure(w, status, err.Error())
		return
	}
	_ = json.NewEncoder(w).Encode(state)
}

func rdadSameOrigin(r *http.Request) bool {
	raw := r.Header.Get("Origin")
	if raw == "" {
		return r.Header.Get("Sec-Fetch-Site") != "cross-site"
	}
	origin, err := url.Parse(raw)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return err == nil && origin.Scheme == scheme && strings.EqualFold(origin.Host, r.Host) &&
		origin.User == nil && origin.Path == "" && origin.RawQuery == "" && origin.Fragment == ""
}

func rdadJSON(r *http.Request, w http.ResponseWriter, body any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(body); err != nil {
		return err
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return errors.New("unexpected trailing data")
	}
	return nil
}

func (s *Server) handleRDAD(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if s.rdadPath == "" {
		rdadFailure(w, 404, "RDAD is disabled")
		return
	}
	user, err := s.userFromRequest(r)
	if err != nil || user == nil || s.auth.SessionSecret == "" {
		rdadFailure(w, 401, "sign in to view this phase")
		return
	}
	cfg, err := readRDADConfig(s.rdadPath)
	if err != nil {
		rdadFailure(w, 503, "RDAD grant unavailable")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/rdad/")
	method := http.MethodPost
	switch path {
	case "state", "overview":
		method = http.MethodGet
	case "decide", "start", "retry", "revise", "reverify", "publish", "cancel", "reassign", "resume", "pump", "cleanup":
	default:
		rdadFailure(w, 404, "unknown RDAD operation")
		return
	}
	isOwner := strings.EqualFold(cfg.Plan.Owner, user.Login)
	if !isOwner && (path != "state" && path != "overview" && path != "decide") {
		rdadFailure(w, 403, "phase owner required")
		return
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		rdadFailure(w, 405, "method not allowed")
		return
	}
	if method == http.MethodPost && !rdadSameOrigin(r) {
		rdadFailure(w, 403, "origin does not match")
		return
	}
	c, err := s.rdadController(cfg)
	if err != nil {
		rdadStateResponse(w, nil, err)
		return
	}
	var state *rdad.State
	switch path {
	case "overview":
		var overview rdadOverview
		overview, err = rdadOverviewFor(r.Context(), c, cfg.Plan, user.Login)
		if err == nil {
			_ = json.NewEncoder(w).Encode(overview)
			return
		}
	case "state":
		state, err = c.View(r.Context(), user.Login)
	case "decide":
		var answer rdad.Answer
		if err := rdadJSON(r, w, &answer); err != nil {
			rdadFailure(w, 400, "invalid gate decision")
			return
		}
		state, err = c.DecideBefore(s.rdadContext, user.Login, answer, user.ExpiresAt)
	case "pump":
		if err := rdadJSON(r, w, &struct{}{}); err != nil {
			rdadFailure(w, 400, "expected an empty object")
			return
		}
		state, err = c.Pump(s.rdadContext)
	case "cancel", "reassign", "resume":
		var body struct {
			Key         string `json:"key"`
			WP          string `json:"wp"`
			ExecutionID string `json:"executionId,omitempty"`
			Generation  int    `json:"generation,omitempty"`
			Reason      string `json:"reason"`
		}
		if err := rdadJSON(r, w, &body); err != nil || body.Key == "" || body.WP == "" || strings.TrimSpace(body.Reason) == "" ||
			(path != "resume" && (body.ExecutionID == "" || body.Generation < 1)) ||
			(path == "resume" && (body.ExecutionID != "" || body.Generation != 0)) {
			rdadFailure(w, 400, "invalid execution control request")
			return
		}
		switch path {
		case "cancel":
			state, err = c.CancelExecution(s.rdadContext, body.Key, body.WP, body.ExecutionID, body.Generation, body.Reason)
		case "reassign":
			state, err = c.Reassign(s.rdadContext, body.Key, body.WP, body.ExecutionID, body.Generation, body.Reason)
		case "resume":
			state, err = c.Resume(s.rdadContext, body.Key, body.WP, body.Reason)
		}
	case "cleanup":
		if !slices.Contains(cfg.Plan.Operations, "maintain_evidence") || cfg.Plan.Revoked || !time.Now().Before(cfg.Plan.Expires) {
			rdadFailure(w, 403, "evidence maintenance not granted")
			return
		}
		var body struct {
			Plan string `json:"plan,omitempty"`
		}
		if err := rdadJSON(r, w, &body); err != nil {
			rdadFailure(w, 400, "invalid evidence cleanup request")
			return
		}
		res, e := verify.Cleanup(filepath.Join(cfg.Directory, "evidence"), body.Plan)
		if errors.Is(e, verify.ErrCleanupChanged) {
			rdadFailure(w, 409, e.Error())
			return
		}
		if e != nil {
			rdadFailure(w, 503, e.Error())
			return
		}
		_ = json.NewEncoder(w).Encode(res)
		return
	default:
		var body struct {
			Key string `json:"key"`
			WP  string `json:"wp,omitempty"`
		}
		if err := rdadJSON(r, w, &body); err != nil || body.Key == "" || len(body.Key) > 128 || (path != "start") != (body.WP != "") {
			rdadFailure(w, 400, "provide an operation key and the work package for a revision")
			return
		}
		switch path {
		case "start":
			state, err = startRDAD(s.rdadContext, cfg, c, body.Key)
		case "publish":
			state, err = c.Publish(s.rdadContext, body.Key, body.WP)
		case "retry":
			state, err = c.Retry(s.rdadContext, body.Key, body.WP)
		case "revise":
			state, err = c.Revise(s.rdadContext, body.Key, body.WP)
		case "reverify":
			state, err = c.Reverify(s.rdadContext, body.Key, body.WP)
		}
	}
	rdadStateResponse(w, state, err)
}

func rdadAddress(port int, grant string) string {
	if grant != "" {
		return fmt.Sprintf("127.0.0.1:%d", port)
	}
	return fmt.Sprintf(":%d", port)
}
