// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad/admission"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

type v02GenerationRoute struct {
	Preset          admission.Preset
	Model           string
	BudgetDirectory string
	Calls           int
}

type v02GitHubRoute struct {
	Installation, Repository, Issue int64
	FullName                        string
	Checks, Reads, Creates, Lookups int
}

type v02IsolatedProject struct {
	Project    v02LocalProject
	GitHub     v02GitHubRoute
	Generation v02GenerationRoute
}

// v02IsolatedProfile is loaded explicitly by the local fixture. TLS endpoints
// still pass the loopback check, and GitHub has no default client in this path.
type v02IsolatedProfile struct {
	Local                  v02LocalProfile
	Projects               [2]v02IsolatedProject
	CounterDirectory       string
	IndexWrites, Searches  int
	TotalModelBudgetMicros int64
}

type v02IsolatedRuntime struct {
	*v02LocalRuntime
	github projectGitHubClient
}

func (v *v02IsolatedRuntime) attach(s *Server) {
	s.projectGitHub, s.rfcAdmission, s.rfcRunner, s.rfcInspect = v.github, v.admission, v.runner, inspectModelRFC
}

func openV02IsolatedRuntime(p *v02IsolatedProfile, roots *x509.CertPool, now func() time.Time, fixture projectGitHubClient) (*v02IsolatedRuntime, error) {
	if fixture == nil || now == nil || !now().Before(p.Local.EmbeddingBudget.Expires) ||
		p.IndexWrites < 1 || p.IndexWrites > 128 || p.Searches < 1 || p.Searches > 128 ||
		p.Local.EmbeddingBudget.TotalMicros < 1 || p.TotalModelBudgetMicros < p.Local.EmbeddingBudget.TotalMicros {
		return nil, admission.ErrDenied
	}
	dirs := []string{p.CounterDirectory, p.Local.CatalogDirectory, p.Local.EmbeddingLedgerDirectory}
	remaining := p.TotalModelBudgetMicros - p.Local.EmbeddingBudget.TotalMicros
	local := p.Local
	local.Projects = make([]v02LocalProject, 0, len(p.Projects))
	local.generation = make(map[admission.Identity]v02GenerationRoute, len(p.Projects))
	githubRoutes := make(map[int64]v02GitHubRoute, len(p.Projects))
	presets := make(map[string]bool, len(p.Projects))
	for i := range p.Projects {
		scope := &p.Projects[i]
		g, r, id := scope.GitHub, scope.Generation, scope.Project.Identity
		if g.Installation < 1 || g.Repository < 1 || g.FullName == "" ||
			id.Project != "github-"+strconv.FormatInt(g.Repository, 10) ||
			g.Checks < 1 || g.Checks > 128 || g.Reads < 0 || g.Reads > 128 ||
			g.Creates < 0 || g.Creates > 1 || g.Lookups < 0 || g.Lookups > 128 ||
			(g.Reads > 0 && g.Issue < 1) || (g.Creates > 0) != (g.Lookups > 0) {
			return nil, admission.ErrDenied
		}
		if _, exists := githubRoutes[g.Repository]; exists {
			return nil, admission.ErrDenied
		}
		if r.Model == "" || r.Preset.ID == "" || presets[r.Preset.ID] || r.Preset.Version == "" ||
			r.Preset.Route != local.GenerationEndpoint || r.Preset.Deployment == "" ||
			r.Calls < 1 || r.Calls > 128 || r.Preset.LimitMicros < 1 || r.Preset.LimitMicros > remaining {
			return nil, admission.ErrDenied
		}
		remaining -= r.Preset.LimitMicros
		dirs = append(dirs, r.BudgetDirectory)
		presets[r.Preset.ID] = true
		githubRoutes[g.Repository] = g
		local.Projects = append(local.Projects, scope.Project)
		local.generation[id] = r
	}
	if err := distinctV02Directories(dirs); err != nil {
		return nil, err
	}
	counters := v02Counters{dir: p.CounterDirectory, expires: local.EmbeddingBudget.Expires, now: now}
	// Pin only routing and limits. Adapter credentials are supplied separately
	// and are excluded from the persisted profile digest.
	bound := *p
	bound.Local.QdrantKey, bound.Local.EmbeddingKey = "", ""
	bound.Local.Projects = nil
	raw, err := json.Marshal(&bound)
	if err != nil {
		return nil, err
	}
	runtime, err := openV02LocalRuntime(&local, roots, now)
	if err != nil {
		return nil, err
	}
	if err := counters.bind(raw); err != nil {
		_ = runtime.close()
		return nil, err
	}
	flow := runtime.admission.search
	flow.Index = &v02BoundIndex{SearchIndex: flow.Index, counters: counters, writes: p.IndexWrites, searches: p.Searches}
	return &v02IsolatedRuntime{v02LocalRuntime: runtime, github: &v02BoundGitHub{client: fixture, routes: githubRoutes, counters: counters}}, nil
}

func distinctV02Directories(dirs []string) error {
	var seen []os.FileInfo
	for _, dir := range dirs {
		info, err := os.Lstat(dir)
		if err != nil || !filepath.IsAbs(dir) || dir != filepath.Clean(dir) || !info.IsDir() || !protectedfs.Private(dir, info) {
			return admission.ErrDenied
		}
		for _, other := range seen {
			if os.SameFile(info, other) {
				return admission.ErrDenied
			}
		}
		seen = append(seen, info)
	}
	return nil
}

// Count every dispatch attempt, including timeouts and failures. Immutable
// claims survive reopen, and concurrent callers cannot reuse a slot.
type v02Counters struct {
	dir     string
	expires time.Time
	now     func() time.Time
}

func (c v02Counters) bind(profile []byte) error {
	digest := sha256.Sum256(profile)
	path := filepath.Join(c.dir, "profile.sha256")
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || !protectedfs.Private(path, info) || info.Size() != int64(len(digest)) {
			return admission.ErrDenied
		}
		saved, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(saved, digest[:]) {
			return admission.ErrDenied
		}
		return nil
	}
	items, readErr := os.ReadDir(c.dir)
	if !errors.Is(err, os.ErrNotExist) || readErr != nil || len(items) != 0 {
		return admission.ErrDenied
	}
	f, err := os.CreateTemp(c.dir, ".profile-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(digest[:]); err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return protectedfs.Publish(f.Name(), path)
}

func (c v02Counters) reserve(ctx context.Context, route string, limit int) error {
	for i := 1; i <= limit; i++ {
		if ctx.Err() != nil || !c.now().Before(c.expires) {
			break
		}
		err := protectedfs.ClaimDirectory(filepath.Join(c.dir, route+"-"+strconv.Itoa(i)))
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		if ctx.Err() == nil && c.now().Before(c.expires) {
			return nil
		}
		break
	}
	return admission.ErrDenied
}

type v02BoundIndex struct {
	admission.SearchIndex
	counters         v02Counters
	writes, searches int
}

func (q *v02BoundIndex) Upsert(ctx context.Context, cfg *admission.IndexConfig, ref admission.PointRef, vector []float64) error {
	if err := q.counters.reserve(ctx, "qdrant-upsert", q.writes); err != nil {
		return err
	}
	return q.SearchIndex.Upsert(ctx, cfg, ref, vector)
}

func (q *v02BoundIndex) Search(ctx context.Context, cfg *admission.IndexConfig, refs []admission.PointRef, vector []float64) ([]admission.PointRef, error) {
	if err := q.counters.reserve(ctx, "qdrant-search", q.searches); err != nil {
		return nil, err
	}
	return q.SearchIndex.Search(ctx, cfg, refs, vector)
}

type v02BoundGitHub struct {
	client   projectGitHubClient
	routes   map[int64]v02GitHubRoute
	counters v02Counters
}

func (g *v02BoundGitHub) reserve(ctx context.Context, route v02GitHubRoute, inst, repo int64, operation string, limit int) error {
	if route.Repository != repo || route.Installation != inst || limit < 1 ||
		g.counters.reserve(ctx, fmt.Sprintf("github-%d-%s", repo, operation), limit) != nil {
		return github.ErrProjectGitHubDenied
	}
	return nil
}

func (g *v02BoundGitHub) Repository(ctx context.Context, inst, repo int64, write bool) (github.ProjectRepository, error) {
	return g.repository(ctx, inst, repo, write, nil)
}

func (g *v02BoundGitHub) RepositoryForActors(ctx context.Context, inst, repo int64, write bool, actors ...github.ProjectActor) (github.ProjectRepository, error) {
	if len(actors) == 0 {
		return github.ProjectRepository{}, github.ErrProjectGitHubDenied
	}
	return g.repository(ctx, inst, repo, write, actors)
}

func (g *v02BoundGitHub) repository(ctx context.Context, inst, repo int64, write bool, actors []github.ProjectActor) (target github.ProjectRepository, err error) {
	route := g.routes[repo]
	if write && route.Creates == 0 {
		return github.ProjectRepository{}, github.ErrProjectGitHubDenied
	}
	if err := g.reserve(ctx, route, inst, repo, "check", route.Checks); err != nil {
		return github.ProjectRepository{}, err
	}
	if actors == nil {
		target, err = g.client.Repository(ctx, inst, repo, write)
	} else {
		target, err = g.client.RepositoryForActors(ctx, inst, repo, write, actors...)
	}
	if err == nil && (target.ID != repo || target.FullName != route.FullName) {
		return github.ProjectRepository{}, github.ErrProjectGitHubTarget
	}
	return target, err
}

func (g *v02BoundGitHub) ReadIssue(ctx context.Context, inst, repo, issue int64) (github.ProjectIssue, error) {
	route := g.routes[repo]
	if issue != route.Issue {
		return github.ProjectIssue{}, github.ErrProjectGitHubDenied
	}
	if err := g.reserve(ctx, route, inst, repo, "read", route.Reads); err != nil {
		return github.ProjectIssue{}, err
	}
	return g.client.ReadIssue(ctx, inst, repo, issue)
}

func (g *v02BoundGitHub) CreateProjectIssue(ctx context.Context, inst, repo int64, title, body, marker string) (github.ProjectIssue, error) {
	route := g.routes[repo]
	if err := g.reserve(ctx, route, inst, repo, "create", route.Creates); err != nil {
		return github.ProjectIssue{}, err
	}
	return g.client.CreateProjectIssue(ctx, inst, repo, title, body, marker)
}

func (g *v02BoundGitHub) FindProjectIssue(ctx context.Context, inst, repo int64, marker string) (github.ProjectIssue, bool, error) {
	route := g.routes[repo]
	if err := g.reserve(ctx, route, inst, repo, "lookup", route.Lookups); err != nil {
		return github.ProjectIssue{}, false, err
	}
	return g.client.FindProjectIssue(ctx, inst, repo, marker)
}
