// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	arungh "github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

type projectGitHubClient interface {
	Repository(context.Context, int64, int64, bool) (arungh.ProjectRepository, error)
	RepositoryForActors(context.Context, int64, int64, bool, ...arungh.ProjectActor) (arungh.ProjectRepository, error)
	ReadIssue(context.Context, int64, int64, int64) (arungh.ProjectIssue, error)
	CreateProjectIssue(context.Context, int64, int64, string, string, string) (arungh.ProjectIssue, error)
	FindProjectIssue(context.Context, int64, int64, string) (arungh.ProjectIssue, bool, error)
}

func (s *Server) remoteGitHub() projectGitHubClient {
	if s.projectGitHub != nil {
		return s.projectGitHub
	}
	return arungh.ProjectGitHub{}
}

func (s *Server) repositoryForActor(ctx context.Context, grant *remoteRepositoryGrant, wantWrite bool, actor string, actorID int64) (arungh.ProjectRepository, error) {
	if s.isGitea() {
		repo, _, err := s.giteaRepo(ctx, grant, actor, actorID)
		return repo, err
	}
	client := s.remoteGitHub()
	if grant.RFCPreparation == nil || grant.RFCPreparation.Context == nil {
		return client.Repository(ctx, grant.InstallationID, grant.RepositoryID, wantWrite)
	}
	return client.RepositoryForActors(ctx, grant.InstallationID, grant.RepositoryID, wantWrite, arungh.ProjectActor{Login: actor, ID: actorID})
}

type remoteRepositoryGrant struct {
	Gitea          *giteaGrant               `json:"gitea,omitempty"`
	RepositoryID   int64                     `json:"repositoryId"`
	InstallationID int64                     `json:"installationId"`
	Actors         []string                  `json:"actors"`
	AllowCreate    bool                      `json:"allowCreate"`
	RFCPreparation *rfcPreparationGrant      `json:"rfcPreparation,omitempty"`
	Notifications  *projectNotificationGrant `json:"notifications,omitempty"`
	Planning       *initialPlanningGrant     `json:"initialPlanning,omitempty"`
}

func validateRemoteGrants(grants []remoteRepositoryGrant) error {
	ids := make(map[int64]bool)
	for _, g := range grants {
		if g.RepositoryID <= 0 || ids[g.RepositoryID] || (g.Gitea == nil && g.InstallationID <= 0) || len(g.Actors) == 0 {
			return errors.New("invalid Git repository grant in project catalog")
		}
		for _, a := range g.Actors {
			if a == "" || strings.TrimSpace(a) != a {
				return errors.New("invalid registrar in Git repository grant")
			}
		}
		if prep := g.RFCPreparation; prep != nil && prep.ModelBudgetDirectory != "" &&
			(!filepath.IsAbs(prep.ModelBudgetDirectory) || filepath.Clean(prep.ModelBudgetDirectory) != prep.ModelBudgetDirectory) {
			return errors.New("RFC model budget directory must be an absolute canonical path")
		}
		if err := g.Planning.validate(); err != nil {
			return err
		}
		if err := g.Notifications.validate(g.AllowCreate); err != nil {
			return err
		}
		ids[g.RepositoryID] = true
	}
	return nil
}

func (s *Server) currentRemoteCatalog() (*projectCatalog, error) {
	if s.projects.path == "" {
		return s.projects, nil
	}
	// Grant revocation applies on the next operation without moving the writer's lease.
	cat, err := readProjectCatalog(s.projects.path)
	if err != nil || cat.Directory != s.projects.Directory || cat.path != s.projects.path || !s.sameHost(cat) {
		return nil, rdad.ErrForbidden
	}
	return cat, nil
}

func (cat *projectCatalog) remoteGrant(actor string, repoID int64) (*remoteRepositoryGrant, error) {
	if !cat.canRegister(actor) {
		return nil, rdad.ErrForbidden
	}
	for i := range cat.RemoteRepositories {
		g := &cat.RemoteRepositories[i]
		if g.RepositoryID == repoID && g.hasActor(actor) {
			return g, nil
		}
	}
	return nil, rdad.ErrForbidden
}

func (g *remoteRepositoryGrant) hasActor(actor string) bool {
	return slices.ContainsFunc(g.Actors, func(a string) bool { return strings.EqualFold(actor, a) })
}

type remoteProject struct {
	CanceledIssueOperations []string              `json:"canceledIssueOperations,omitempty"`
	ID                      string                `json:"id"`
	Host                    string                `json:"host"`
	Name                    string                `json:"name"`
	CustomName              bool                  `json:"customName,omitempty"`
	FullName                string                `json:"fullName"`
	RepositoryID            int64                 `json:"repositoryId"`
	Generation              int64                 `json:"generation"`
	State                   string                `json:"state"`
	LegacyProjectID         string                `json:"legacyProjectId,omitempty"`
	Goals                   []remoteGoal          `json:"goals"`
	Pending                 *remotePending        `json:"pending,omitempty"`
	RFC                     *remoteRFC            `json:"rfc,omitempty"`
	Planning                *initialPlanningState `json:"planning,omitempty"`
	LinkedByID              int64                 `json:"linkedById,omitempty"`
	LinkedBy                string                `json:"linkedBy"`
	LinkOperation           string                `json:"linkOperation"`
	UnlinkedBy              string                `json:"unlinkedBy,omitempty"`
	UnlinkOperation         string                `json:"unlinkOperation,omitempty"`
}

type remoteRecord struct {
	sharedInput []byte
	Version     int             `json:"version"`
	Generations []remoteProject `json:"generations"`
}

var remoteOperationID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func remoteID(repoID int64) string { return "github-" + strconv.FormatInt(repoID, 10) }

func remoteRepoID(id string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimPrefix(id, "github-"), 10, 64)
	if err != nil || n <= 0 || id != remoteID(n) {
		return 0, rdad.ErrInvalid
	}
	return n, nil
}

const remoteRecordLimit = 64 << 20

var errRemoteRecordFull = errors.New("remote project registry capacity reached")

const remoteCapacityMessage = "プロジェクト台帳の保存上限に達しました。運用担当者に台帳の容量を確認してください。"

// Reserve room to record an unlink and, while a POST is outstanding, the
// largest admissible Issue plus its operation metadata. Concurrent activity
// must leave these bytes available even when it arrives after the POST.
func (p *remoteProject) checkRecordSize(size int) error {
	limit := remoteRecordLimit
	if p.State == "active" {
		limit -= 4096
		if p.Pending != nil {
			limit -= arungh.MaxProjectIssueJSON + 1024
		}
		if p.RFC != nil && p.RFC.Draft == nil {
			limit -= rdad.MaxRFCDraftBytes + 2048
		}
	}
	if size > limit {
		return errRemoteRecordFull
	}
	return nil
}

func (s *Server) remoteDir(create bool) (string, error) {
	dir := filepath.Join(s.projects.Directory, "remote-projects")
	if create {
		if err := os.Mkdir(dir, 0o700); err == nil {
			if err := protectedfs.SyncParent(dir); err != nil {
				return "", err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || !protectedfs.Private(dir, info) {
		return "", errors.New("remote project registry is not a private directory")
	}
	return dir, nil
}

func (s *Server) readRemoteRecord(repoID int64) (*remoteRecord, error) {
	var record remoteRecord
	if s.control != nil {
		r, found, err := s.control.Registry(context.Background(), repoID)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, os.ErrNotExist
		}
		if len(r.Registry) > remoteRecordLimit || json.Unmarshal(r.Registry, &record) != nil {
			return nil, rdad.ErrConflict
		}
		record.sharedInput = r.Registry
	} else {
		dir, err := s.remoteDir(false)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(dir, s.remoteID(repoID)+".json")
		if err := decodeProtectedRecord(path, remoteRecordLimit, &record); err != nil {
			return nil, err
		}
	}
	if record.Version != 1 || len(record.Generations) == 0 {
		return nil, errors.New("invalid remote project registry version or generation")
	}
	for i := range record.Generations {
		p := &record.Generations[i]
		if s.isGitea() && (p.LinkedByID <= 0 || s.projects.GiteaUsers[strings.ToLower(p.LinkedBy)] != p.LinkedByID) {
			return nil, errors.New("registered Gitea identity changed")
		}
		if p.ID != s.remoteID(repoID) || p.Host != s.remoteHost() || p.RepositoryID != repoID || p.Generation != int64(i)+1 ||
			p.Name == "" || !githubRepoPathPattern.MatchString(p.FullName) || p.LinkedBy == "" || !remoteOperationID.MatchString(p.LinkOperation) ||
			p.LegacyProjectID != "" && !projectIDPattern.MatchString(p.LegacyProjectID) {
			return nil, errors.New("invalid remote project identity")
		}
		if p.Pending != nil && p.Pending.Admission != nil && !p.Pending.Admission.validFor(p) {
			return nil, errors.New("invalid RFC context on pending Issue")
		}
		switch p.State {
		case "active":
			if i != len(record.Generations)-1 || p.UnlinkOperation != "" || p.UnlinkedBy != "" {
				return nil, errors.New("invalid active remote generation")
			}
		case "unlinked":
			if p.Pending != nil || p.UnlinkedBy == "" || !remoteOperationID.MatchString(p.UnlinkOperation) {
				return nil, errors.New("invalid unlinked remote generation")
			}
		default:
			return nil, errors.New("invalid remote project state")
		}
	}
	return &record, nil
}

// The serving catalog writer lease and remoteMu serialize the complete transaction.
// A single rename commits the generation and its operation identity together.
func (s *Server) writeRemoteRecord(repoID int64, record *remoteRecord) error {
	return s.commitRemoteRecord(repoID, record, nil)
}

func (s *Server) commitRemoteRecord(repoID int64, record *remoteRecord, grant *rdad.InitialGrant) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := record.Generations[len(record.Generations)-1].checkRecordSize(len(data)); err != nil {
		return err
	}
	if s.control != nil {
		r, err := s.sharedRegistration(repoID)
		if err != nil {
			return err
		}
		return s.control.SaveStart(context.Background(), r.ID, r.Generation, record.sharedInput, data, grant)
	}
	dir, err := s.remoteDir(true)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".project-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	target := filepath.Join(dir, s.remoteID(repoID)+".json")
	if err := os.Rename(f.Name(), target); err != nil {
		return err
	}
	return protectedfs.SyncParent(target)
}

func (s *Server) remoteProjectForOperation(actor, id string, generation int64) (*remoteProject, *remoteRepositoryGrant, error) {
	repoID, err := s.remoteRepoID(id)
	if err != nil {
		return nil, nil, err
	}
	cat, err := s.currentRemoteCatalog()
	if err != nil {
		return nil, nil, err
	}
	grant, err := cat.remoteGrant(actor, repoID)
	if err != nil {
		return nil, nil, err
	}
	p, err := s.activeRemoteProject(repoID, generation)
	if err != nil {
		return nil, nil, err
	}
	return p, grant, nil
}

func (s *Server) activeRemoteProject(repoID, generation int64) (*remoteProject, error) {
	rec, err := s.readRemoteRecord(repoID)
	if err != nil {
		return nil, err
	}
	p := &rec.Generations[len(rec.Generations)-1]
	if p.Generation != generation || p.State != "active" {
		return nil, rdad.ErrConflict
	}
	return p, nil
}

// Call with remoteMu held, using a freshly read active generation.
func (s *Server) saveRemoteProject(p *remoteProject) error {
	return s.saveRemoteStart(p, nil)
}
func (s *Server) saveRemoteStart(p *remoteProject, grant *rdad.InitialGrant) error {
	rec, err := s.readRemoteRecord(p.RepositoryID)
	if err != nil {
		return err
	}
	i := len(rec.Generations) - 1
	if old := &rec.Generations[i]; old.State != "active" || old.ID != p.ID || old.Generation != p.Generation || old.LinkOperation != p.LinkOperation {
		return rdad.ErrConflict
	}
	rec.Generations[i] = *p
	return s.commitRemoteRecord(p.RepositoryID, rec, grant)
}

func (s *Server) legacyFence(id string) *sync.Mutex {
	fence, _ := s.legacyFences.LoadOrStore(id, new(sync.Mutex))
	return fence.(*sync.Mutex)
}

// The historical binding survives grant removal and remote re-registration.
func (s *Server) legacyMapping(id string) (active, historical bool, err error) {
	p, err := s.findRemoteGeneration(func(p *remoteProject) bool { return p.LegacyProjectID == id })
	if err != nil || p == nil {
		return false, false, err
	}
	return p.State == "active", true, nil
}

func (s *Server) rejectRetargetedOperation(id int64, op string) error {
	p, err := s.findRemoteGeneration(func(p *remoteProject) bool {
		return id != p.RepositoryID && (p.LinkOperation == op || p.UnlinkOperation == op)
	})
	if err != nil {
		return err
	}
	if p != nil {
		return rdad.ErrConflict
	}
	return nil
}

func (s *Server) findRemoteGeneration(matches func(*remoteProject) bool) (*remoteProject, error) {
	if s.control != nil {
		regs, err := s.control.Registrations(context.Background())
		if err != nil {
			return nil, err
		}
		for id := range regs {
			rec, err := s.readRemoteRecord(id)
			if err != nil {
				return nil, err
			}
			for i := range rec.Generations {
				if matches(&rec.Generations[i]) {
					return &rec.Generations[i], nil
				}
			}
		}
		return nil, nil
	}
	dir, err := s.remoteDir(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		id, err := s.remoteRepoID(strings.TrimSuffix(f.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		record, err := s.readRemoteRecord(id)
		if err != nil {
			return nil, err
		}
		for i := range record.Generations {
			if p := &record.Generations[i]; matches(p) {
				return p, nil
			}
		}
	}
	return nil, nil
}

// Startup, background work and HTTP mutations use the same per-project fence
// as unlink. An existing Beta phase may finish under its original grant.
// Mapping its history never grants a new start from an old browser or startKey.
func (s *Server) withLegacyDriver(run func(allowStart bool) error) error {
	reg := s.projectRegistry
	if reg == nil || reg.projects == nil || s.projectBinding == nil {
		return run(true)
	}
	id := s.projectBinding.ID
	lock := reg.legacyFence(id)
	lock.Lock()
	defer lock.Unlock()
	active, mapped, err := reg.legacyMapping(id)
	if err != nil || mapped && !active {
		return err
	}
	return run(!mapped)
}
