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
	"strings"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func (s *Server) rdadController(cfg rdadConfig) (*rdad.Controller, error) {
	store := filepath.Join(cfg.Directory, "controller")
	artifacts := filepath.Join(cfg.Directory, "evidence")
	engines := filepath.Join(cfg.Directory, "native")
	for _, dir := range []string{store, artifacts, engines} {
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
		return verify.RunWithOutputs(ctx, adapter.GitDir(), artifacts, approved, in, cfg.OutputsDirectory)
	}
	c, err := rdad.Open(store, cfg.Plan, adapter.Build, check)
	if err != nil {
		return nil, err
	}
	c.CheckEvidence = func(ctx context.Context, contract verify.Contract, in verify.Request, id string) error {
		return verify.CheckEvidence(ctx, artifacts, contract, in, id)
	}
	c.CurrentPlan = func() (rdad.Plan, error) {
		current, err := readRDADConfig(s.rdadPath)
		if err != nil {
			return rdad.Plan{}, err
		}
		if current.Directory != cfg.Directory || current.Repository != cfg.Repository || current.OutputsDirectory != cfg.OutputsDirectory {
			return rdad.Plan{}, errors.New("RDAD installation changed during operation")
		}
		return current.Plan, nil
	}
	return c, nil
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
		if _, err := c.Pump(ctx); err != nil && !errors.Is(err, rdad.ErrNotStarted) && !errors.Is(err, rdad.ErrBusy) && !errors.Is(err, context.Canceled) {
			slog.Warn("RDAD recovery held", "error", err)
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
	case "decide", "start", "retry", "revise", "reverify":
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
			state, err = c.Start(s.rdadContext, body.Key)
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
