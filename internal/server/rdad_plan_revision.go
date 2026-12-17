// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/hakobune8/arun/internal/rdad"
)

var errProjectNotRegistered = errors.New("waiting for project registration")

// The operator binds a project/WP transition to a binary-pinned Native worker.
// A signed environment ID or an exact draft digest identifies the allowed use.
type planRevisionEnvironment struct {
	ProjectID    string `json:"projectId"`
	WP           string `json:"wp"`
	FromEngine   string `json:"fromEngine"`
	DraftDigest  string `json:"draftDigest"`
	ID           string `json:"id"`
	Engine       string `json:"engine"`
	Worker       string `json:"worker"`
	BinarySHA256 string `json:"binarySHA256"`
}

func (s *Server) revisionEnvironment(projectID, wp, fromEngine, draftDigest, signedEnvironment string) (*rdad.RevisionEnvironment, error) {
	if s.projectBinding == nil || s.projectBinding.ID != projectID || !isWorkerDigest(draftDigest) {
		return nil, rdad.ErrForbidden
	}
	cfg, err := s.readPhaseConfig()
	if err != nil {
		return nil, err
	}
	var grant *planRevisionEnvironment
	for i := range cfg.PlanRevisionEnvironments {
		entry := &cfg.PlanRevisionEnvironments[i]
		if entry.ProjectID != projectID || entry.WP != wp || entry.FromEngine != fromEngine {
			continue
		}
		if signedEnvironment != "" && entry.ID != signedEnvironment {
			continue
		}
		// Legacy drafts contain prose only. They require an exact digest.
		if entry.DraftDigest != draftDigest && (entry.DraftDigest != "" || signedEnvironment == "") {
			continue
		}
		if grant != nil {
			return nil, errors.New("multiple Native environments match this revised plan")
		}
		grant = entry
	}
	if grant == nil {
		return nil, errors.New("no Native environment is authorized for this revised plan")
	}
	if grant.Engine != "native" || grant.ID == "" || grant.Worker == "" ||
		!isWorkerDigest(grant.BinarySHA256) || cfg.NativeDirectory == "" {
		return nil, errors.New("the authorized Native environment is not configured")
	}
	i := slices.IndexFunc(cfg.Plan.Packages, func(p rdad.Package) bool { return p.ID == wp })
	if i < 0 {
		return nil, rdad.ErrConflict
	}
	// Resolve the identity of this installation. The controller also checks
	// every inherited capability of the approved WP before reserving work.
	p := rdad.Package{Capabilities: []string{"engine:native", "worker:" + grant.Worker, "binary:" + grant.BinarySHA256}}
	mail := codexMailbox{directory: cfg.NativeDirectory, engine: "native", lifecycle: cfg.WorkerLifecycle["native"]}
	if err := mail.Check(p, cfg.Plan.Packages[i].Contract); err != nil {
		return nil, fmt.Errorf("registered Native environment: %w", err)
	}
	return &rdad.RevisionEnvironment{ID: grant.ID, Engine: "native", Worker: grant.Worker, BinarySHA256: grant.BinarySHA256}, nil
}

// A broker for a registered project uses the same path bindings as the
// server when rechecking a queued job. Single-project installations can use
// their existing grant directly.
func receiverPhaseServer(grantPath string) (*Server, error) {
	server := &Server{rdadPath: grantPath}
	catalogPath := os.Getenv("ARUN_RDAD_PROJECTS")
	if catalogPath == "" {
		return server, nil
	}
	cat, err := readProjectCatalog(catalogPath)
	if err != nil {
		return nil, err
	}
	path, err := rdadRealPath(grantPath)
	if err != nil {
		return nil, err
	}
	for i := range cat.Projects {
		p := &cat.Projects[i]
		if p.Config != path {
			continue
		}
		b, err := cat.registered(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %w", errProjectNotRegistered, err)
		}
		if err != nil {
			return nil, err
		}
		server.projects = cat
		return server.phaseServer(b), nil
	}
	return nil, errors.New("no project in the installed catalog uses this grant")
}
