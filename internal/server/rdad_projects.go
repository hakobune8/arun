// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

type projectName struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type projectSpec struct {
	projectName
	Config       string `json:"config"`
	PlanningOnly bool   `json:"planningOnly,omitempty"`
}
type projectCatalog struct {
	Host               gitHost                 `json:"gitHost"`
	GiteaUsers         map[string]int64        `json:"giteaUsers,omitempty"`
	Directory          string                  `json:"directory"`
	Registrars         []string                `json:"registrars"`
	Projects           []projectSpec           `json:"projects"`
	RemoteRepositories []remoteRepositoryGrant `json:"remoteRepositories,omitempty"`
	RFCContext         *rfcContextConfig       `json:"rfcContext,omitempty"`
	path               string
}

// Pin all resource bindings durably at registration. Operators can update a
// grant's delegations without redirecting an existing project's data or workers.
type projectRegistration struct {
	QueueBinding   string `json:"queueBinding,omitempty"`
	ArchiveBinding string `json:"archiveBinding,omitempty"`
	ID             string `json:"id"`
	Config         string `json:"config"`
	Repository     string `json:"repository"`
	State          string `json:"state"`
	Native         string `json:"native,omitempty"`
	Codex          string `json:"codex,omitempty"`
	Outputs        string `json:"outputs,omitempty"`
	Proposals      string `json:"proposals,omitempty"`
	PlanningOnly   bool   `json:"planningOnly,omitempty"`
}

func bindingFor(p *projectSpec, cfg *rdadConfig) projectRegistration {
	var archivePin string
	if cfg.Archive != nil {
		raw, _ := json.Marshal(cfg.Archive)
		archivePin = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	var queuePin string
	if cfg.SharedNativeQueue != nil {
		raw, _ := json.Marshal(cfg.SharedNativeQueue)
		queuePin = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	return projectRegistration{ArchiveBinding: archivePin, QueueBinding: queuePin,
		ID: p.ID, Config: p.Config, Repository: cfg.Repository, State: cfg.Directory, PlanningOnly: p.PlanningOnly,
		Native: cfg.NativeDirectory, Codex: cfg.CodexDirectory,
		Outputs: cfg.OutputsDirectory, Proposals: cfg.ProposalDirectory,
	}
}

func (b *projectRegistration) roots() []string {
	return []string{b.Config, b.Repository, b.State, b.Native, b.Codex, b.Outputs, b.Proposals}
}

func overlappingRoots(left, right []string) bool {
	for _, a := range left {
		for _, b := range right {
			if a != "" && b != "" && (rdadWithin(a, b) || rdadWithin(b, a)) {
				return true
			}
		}
	}
	return false
}

func decodeProjectFile(path string, v any) error {
	return decodeProtectedRecord(path, 8<<20, v)
}

func decodeProtectedRecord(path string, limit int64, v any) error {
	data, err := readWorkerRecord(path, limit)
	if err != nil {
		return err
	}
	return decodeProtectedBytes(data, v)
}

func decodeProtectedBytes(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return errors.New("unexpected trailing data in project file")
	}
	return nil
}

var projectIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func readProjectCatalog(path string) (*projectCatalog, error) {
	path, err := rdadRealPath(path)
	if err != nil {
		return nil, err
	}
	cat := &projectCatalog{path: path}
	if err := decodeProjectFile(path, cat); err != nil {
		return nil, err
	}
	cat.Directory, err = rdadRealPath(cat.Directory)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(cat.Directory)
	if err != nil || !info.IsDir() || !protectedfs.Private(cat.Directory, info) || rdadWithin(path, cat.Directory) {
		return nil, errors.New("project registry must be a private directory separate from the catalog")
	}
	ids := map[string]bool{}
	grants := map[string]bool{}
	for i := range cat.Projects {
		p := &cat.Projects[i]
		if !projectIDPattern.MatchString(p.ID) || ids[p.ID] || strings.TrimSpace(p.Name) == "" || !filepath.IsAbs(p.Config) {
			return nil, errors.New("invalid project ID, name or grant path")
		}
		// Grants may be offline. Resolve links when actually opening a grant;
		// the listed absolute path must then match its resolved location.
		p.Config = filepath.Clean(p.Config)
		if resolved, err := rdadRealPath(p.Config); err == nil {
			p.Config = resolved
		}
		if grants[p.Config] || rdadWithin(p.Config, cat.Directory) || p.Config == path {
			return nil, errors.New("project grants must be distinct from each other and the registry")
		}
		ids[p.ID], grants[p.Config] = true, true
	}
	if err := cat.validateHost(); err != nil {
		return nil, err
	}
	if err := validateRemoteGrants(cat.RemoteRepositories); err != nil {
		return nil, err
	}
	if err := cat.validateRFCContext(); err != nil {
		return nil, err
	}
	if err := cat.validateInitialPlanning(); err != nil {
		return nil, err
	}
	return cat, nil
}

func (cat *projectCatalog) registered(p *projectSpec) (*projectRegistration, error) {
	var binding projectRegistration
	err := decodeProjectFile(filepath.Join(cat.Directory, p.ID+".json"), &binding)
	if err != nil {
		return nil, err
	}
	if binding.ID != p.ID || binding.Config != p.Config || binding.PlanningOnly != p.PlanningOnly {
		return nil, errors.New("registered project binding changed")
	}
	return &binding, nil
}

func (s *Server) readPhaseConfig() (rdadConfig, error) {
	cfg, digest, err := readRDADConfigSnapshot(s.rdadPath)
	if err == nil && s.initialExecutionCheck != nil {
		err = s.initialExecutionCheck(digest)
	}
	if err != nil || s.projectBinding == nil {
		return cfg, err
	}
	b := s.projectBinding
	spec := projectSpec{projectName: projectName{ID: b.ID}, Config: s.rdadPath, PlanningOnly: b.PlanningOnly}
	current, err := rdadRealPath(s.rdadPath)
	if err != nil || current != b.Config || *b != bindingFor(&spec, &cfg) {
		return rdadConfig{}, errors.New("registered project paths changed")
	}
	return cfg, nil
}

func (s *Server) phaseServer(binding *projectRegistration) *Server {
	return &Server{rdadPath: binding.Config, projectBinding: binding, projectRegistry: s, rdadContext: s.rdadContext, recoveryWorkers: s.recoveryWorkers, auth: s.auth}
}

func (s *Server) runProject(binding *projectRegistration) error {
	if !s.projectDrivers[binding.ID] {
		phase := s.phaseServer(binding)
		if err := phase.recoverRDAD(s.rdadContext); err != nil {
			return err
		}
		s.projectDrivers[binding.ID] = true
	}
	return nil
}

func (s *Server) recoverRegisteredProjects() {
	s.projectsMu.Lock()
	defer s.projectsMu.Unlock()
	for i := range s.projects.Projects {
		p := &s.projects.Projects[i]
		b, err := s.projects.registered(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			err = s.runProject(b)
		}
		if err != nil {
			slog.Warn("RDAD project recovery held", "project", p.ID, "error", err)
		}
	}
}

func (s *Server) registerProject(ctx context.Context, p *projectSpec, expires time.Time) error {
	return s.registerProjectWithPlanning(ctx, p, expires, nil)
}

func (s *Server) registerProjectWithPlanning(ctx context.Context, p *projectSpec, expires time.Time, planning *initialStartRecord) error {
	if p.PlanningOnly != (planning != nil) {
		return rdad.ErrForbidden
	}
	s.projectsMu.Lock()
	defer s.projectsMu.Unlock()
	cat := s.projects
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(expires) {
		return rdad.ErrForbidden
	}
	binding, err := cat.registered(p)
	if err == nil {
		return s.runProject(binding)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cfg, rawDigest, err := readRDADConfigSnapshot(p.Config)
	if err != nil {
		return err
	}
	if planning != nil && (rawDigest != planning.PhaseGrant || cfg.StartKey != "") {
		return rdad.ErrConflict
	}
	configPath, err := rdadRealPath(p.Config)
	if err != nil || p.Config != configPath {
		return errors.New("project grant path must be canonical")
	}
	added := bindingFor(p, &cfg)
	roots := added.roots()
	if overlappingRoots(roots, []string{cat.Directory, cat.path}) {
		return errors.New("project overlaps the registry")
	}
	// Keep old bindings reserved even if an operator removes them from the
	// allowlist. Reusing a previous project store would expose its history.
	files, err := os.ReadDir(cat.Directory)
	if err != nil {
		return err
	}
	for _, f := range files {
		if filepath.Ext(f.Name()) != ".json" {
			continue
		}
		var other projectRegistration
		if err := decodeProjectFile(filepath.Join(cat.Directory, f.Name()), &other); err != nil {
			return err
		}
		if overlappingRoots(roots, other.roots()) {
			return fmt.Errorf("%w: project resources already registered", rdad.ErrConflict)
		}
	}
	// Never attach a previously started, unbound phase to this new identity.
	if _, err = os.Lstat(filepath.Join(added.State, "controller", "phase.json")); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: project state is already in use", rdad.ErrConflict)
	}
	if _, err := s.phaseServer(&added).rdadController(cfg); err != nil {
		return err
	}
	file, err := os.CreateTemp(cat.Directory, ".register-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(added)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(expires) {
		return rdad.ErrForbidden
	}
	if err := protectedfs.Publish(file.Name(), filepath.Join(cat.Directory, p.ID+".json")); err != nil {
		return err
	}
	return s.runProject(&added)
}

func (s *Server) handleRDADProjects(w http.ResponseWriter, r *http.Request, user *authUser, path string) {
	if s.projectSetupErr != nil || s.projects == nil {
		rdadFailure(w, 503, "project catalog unavailable")
		return
	}
	if path == "projects/remotes/intake" {
		s.handleIntakePreview(w, r, user)
		return
	}
	if path == "projects/remotes" || path == "projects/remotes/link" || path == "projects/remotes/unlink" ||
		strings.HasPrefix(path, "projects/remotes/") && (strings.Contains(path, "/issues/") || strings.Contains(path, "/rfc/") || strings.Contains(path, "/planning/")) {
		s.handleRemoteProjects(w, r, user, strings.TrimPrefix(path, "projects/remotes"))
		return
	}
	if path == "projects" {
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(s.listProjects(r.Context(), user))
		case http.MethodPost:
			if !rdadSameOrigin(r) || !s.projects.canRegister(user.Login) {
				rdadFailure(w, 403, "project registration denied")
				return
			}
			var input struct {
				ID string `json:"id"`
			}
			if rdadJSON(r, w, &input) != nil || !projectIDPattern.MatchString(input.ID) {
				rdadFailure(w, 400, "choose a project from the catalog")
				return
			}
			i := slices.IndexFunc(s.projects.Projects, func(p projectSpec) bool { return p.ID == input.ID })
			if i < 0 {
				rdadFailure(w, 404, "project unavailable")
				return
			}
			p := &s.projects.Projects[i]
			if p.PlanningOnly {
				rdadFailure(w, 403, "the initial planning gates control this phase")
				return
			}
			if err := s.registerProject(r.Context(), p, user.ExpiresAt); err != nil {
				status := http.StatusServiceUnavailable
				switch {
				case errors.Is(err, rdad.ErrConflict):
					status = http.StatusConflict
				case errors.Is(err, rdad.ErrForbidden):
					status = http.StatusForbidden
				}
				rdadFailure(w, status, "project registration unavailable")
				return
			}
			_ = json.NewEncoder(w).Encode(p.projectName)
		default:
			w.Header().Set("Allow", "GET, POST")
			rdadFailure(w, 405, "method not allowed")
		}
		return
	}
	route, ok := strings.CutPrefix(path, "projects/")
	id, op, found := strings.Cut(route, "/")
	i := slices.IndexFunc(s.projects.Projects, func(p projectSpec) bool { return p.ID == id })
	if !ok || !found || i < 0 {
		rdadFailure(w, 404, "project unavailable")
		return
	}
	p := &s.projects.Projects[i]
	if p.PlanningOnly && !s.initialPhaseVisible(id) {
		rdadFailure(w, 404, "project unavailable")
		return
	}
	if _, allowed := s.legacyProjectNotification(id, user); !allowed {
		rdadFailure(w, 404, "project unavailable")
		return
	}
	b, err := s.projects.registered(p)
	if err != nil {
		rdadFailure(w, 404, "project unavailable")
		return
	}
	if r.Method == http.MethodPost {
		fence := s.legacyFence(id)
		fence.Lock()
		defer fence.Unlock()
		if _, allowed := s.legacyProjectNotification(id, user); !allowed {
			rdadFailure(w, 404, "project unavailable")
			return
		}
		active, historical, err := s.legacyMapping(id)
		if err != nil || historical && (!active || op == "start") {
			rdadFailure(w, http.StatusConflict, "このプロジェクトの旧計画を開始・変更することはできません。プロジェクト一覧を更新してください。")
			return
		}
	}
	s.phaseServer(b).servePhaseOperation(w, r, user, op)
}

func (cat *projectCatalog) canRegister(actor string) bool {
	return slices.ContainsFunc(cat.Registrars, func(name string) bool { return strings.EqualFold(name, actor) })
}
