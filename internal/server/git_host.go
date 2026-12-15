// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

type gitHost struct {
	Version  int    `json:"version"`
	Provider string `json:"provider"`
	BaseURL  string `json:"baseUrl"`
}

func sameRemoteTarget(a, b *remoteRepositoryGrant) bool {
	return a.InstallationID == b.InstallationID && reflect.DeepEqual(a.Gitea, b.Gitea)
}

type giteaGrant struct {
	FullName string `json:"fullName"`
	BotID    int64  `json:"botId,omitempty"`
}

func (cat *projectCatalog) validateHost() error {
	h := &cat.Host
	if *h == (gitHost{}) {
		*h = gitHost{1, "github", "https://github.com"}
	}
	bad := errors.New("invalid Git host or repository binding")
	if h.Version != 1 {
		return bad
	}
	if h.Provider == "github" {
		if h.BaseURL != "https://github.com" || len(cat.GiteaUsers) != 0 {
			return bad
		}
		for _, g := range cat.RemoteRepositories {
			if g.Gitea != nil || g.InstallationID <= 0 {
				return bad
			}
		}
		return nil
	}
	u, err := url.Parse(h.BaseURL)
	if h.Provider != "gitea" || err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(h.BaseURL, "#%\\") || u.RawPath != "" {
		return bad
	}
	u.Host = strings.TrimSuffix(strings.ToLower(u.Host), ":443")
	u.Path = strings.TrimSuffix(u.Path, "/")
	if u.Path != "" && path.Clean(u.Path) != u.Path {
		return bad
	}
	h.BaseURL = u.String()
	ids := map[int64]bool{}
	for name, id := range cat.GiteaUsers {
		if name == "" || name != strings.ToLower(strings.TrimSpace(name)) || id <= 0 || ids[id] {
			return bad
		}
		ids[id] = true
	}
	for _, spec := range cat.Projects {
		if !spec.PlanningOnly {
			return bad
		}
	}
	if len(ids) == 0 {
		return bad
	}
	for _, g := range cat.RemoteRepositories {
		if g.InstallationID != 0 || g.Notifications != nil || g.Gitea == nil || !githubRepoPathPattern.MatchString(g.Gitea.FullName) || path.Clean(g.Gitea.FullName) != g.Gitea.FullName || (g.AllowCreate && g.Gitea.BotID <= 0) {
			return bad
		}
		for _, actor := range g.Actors {
			if cat.GiteaUsers[strings.ToLower(actor)] == 0 {
				return bad
			}
		}
	}
	return nil
}

// Only the catalog writer may initialize this file. A partially written
// binding is an error on restart, never permission to choose another host.
func (cat *projectCatalog) pinHost() error {
	target := filepath.Join(cat.Directory, ".git-host-v1")
	var old gitHost
	err := decodeProjectFile(target, &old)
	if err == nil {
		if old != cat.Host {
			return errors.New("configured Git host differs from registry")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if cat.Host.Provider == "gitea" {
		entries, err := os.ReadDir(cat.Directory)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.Name() != "catalog.lock" {
				return errors.New("selecting Gitea requires an empty registry on first startup")
			}
		}
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := json.NewEncoder(f).Encode(cat.Host); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return protectedfs.SyncParent(target)
}

func (s *Server) sameHost(cat *projectCatalog) bool {
	return cat.Host == s.projects.Host && reflect.DeepEqual(cat.GiteaUsers, s.projects.GiteaUsers)
}

func (s *Server) isGitea() bool { return s.projects != nil && s.projects.Host.Provider == "gitea" }

func (s *Server) remoteHost() string {
	if s.isGitea() {
		return s.projects.Host.BaseURL
	}
	return "github.com"
}

func (s *Server) remoteID(id int64) string {
	if !s.isGitea() {
		return remoteID(id)
	}
	sum := sha256.Sum256([]byte(s.remoteHost()))
	return fmt.Sprintf("gitea-%x-%d", sum[:16], id)
}

func (s *Server) remoteRepoID(id string) (int64, error) {
	if !s.isGitea() {
		return remoteRepoID(id)
	}
	n, err := strconv.ParseInt(id[strings.LastIndexByte(id, '-')+1:], 10, 64)
	if err != nil || n < 1 || id != s.remoteID(n) {
		return 0, rdad.ErrInvalid
	}
	return n, nil
}
