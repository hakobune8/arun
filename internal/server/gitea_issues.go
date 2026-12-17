// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
)

func (s *Server) giteaRepo(ctx context.Context, grant *remoteRepositoryGrant, login string, id int64) (github.ProjectRepository, string, error) {
	var empty github.ProjectRepository
	if s.gitea == nil || grant.Gitea == nil {
		return empty, "", rdad.ErrForbidden
	}
	login = strings.ToLower(login)
	g := s.gitea
	g.mu.Lock()
	session := g.sessions[login]
	g.mu.Unlock()
	if session.token == "" || !time.Now().Before(session.user.ExpiresAt) || (id != 0 && session.user.GitHubID != id) {
		return empty, "", rdad.ErrForbidden
	}
	actor, err := s.giteaIdentity(ctx, session.token)
	if err != nil || actor.Login != login || actor.GitHubID != session.user.GitHubID {
		return empty, "", rdad.ErrForbidden
	}
	var repo struct {
		ID          int64
		Name        string          `json:"full_name"`
		Issues      bool            `json:"has_issues"`
		External    json.RawMessage `json:"external_tracker"`
		Archived    bool
		Permissions struct{ Pull bool }
	}
	endpoint := "/repos/" + grant.Gitea.FullName
	if err := g.get(ctx, session.token, endpoint, &repo); err != nil {
		return empty, "", err
	}
	if repo.ID != grant.RepositoryID || repo.Name != grant.Gitea.FullName || !repo.Permissions.Pull || !repo.Issues || (len(repo.External) != 0 && string(repo.External) != "null") {
		return empty, "", rdad.ErrForbidden
	}
	// Issue unit access can be narrower than code access.
	var probe []json.RawMessage
	if g.get(ctx, session.token, endpoint+"/issues?type=issues&state=all&limit=1", &probe) != nil || probe == nil {
		return empty, "", rdad.ErrForbidden
	}
	g.mu.Lock()
	current := g.sessions[login]
	g.mu.Unlock()
	if current.key != session.key || !time.Now().Before(session.user.ExpiresAt) {
		return empty, "", rdad.ErrForbidden
	}
	return github.ProjectRepository{ID: repo.ID, FullName: repo.Name, CanCreate: grant.AllowCreate && !repo.Archived && giteaWriteToken(repo.ID) != ""}, session.token, nil
}

func giteaWriteToken(id int64) string {
	return os.Getenv("GITEA_ISSUE_TOKEN_" + strconv.FormatInt(id, 10))
}

type giteaIntent struct {
	ActorID  int64  `json:"actorId"`
	BotID    int64  `json:"botId"`
	BodyHash string `json:"bodySha256"`
}

func digestGitea(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

func bindGiteaIntent(p *remotePending, grant *remoteRepositoryGrant, op *issueOperation) {
	p.Gitea = &giteaIntent{op.githubID, grant.Gitea.BotID, digestGitea(op.input.Body)}
	p.Marker = digestGitea(p.OperationID + "\x00" + p.Marker)
}

func giteaFooter(p *remotePending) string { return "\n\n<!-- arun-issue:" + p.Marker + " -->" }

type giteaIssue struct {
	ID         int64
	Number     int64
	URL        string `json:"html_url"`
	Title      string
	Body       *string
	Updated    time.Time        `json:"updated_at"`
	PR         *json.RawMessage `json:"pull_request"`
	User       struct{ ID int64 }
	Repository struct{ ID int64 }
}

func (i *giteaIssue) snapshot(base string, repo github.ProjectRepository, n int64, p *remotePending) (*github.ProjectIssue, error) {
	if i.ID <= 0 || n <= 0 || n != i.Number || i.PR != nil || i.Repository.ID != repo.ID || i.Title == "" || i.Body == nil || i.Updated.IsZero() ||
		i.URL != fmt.Sprintf("%s/%s/issues/%d", base, repo.FullName, n) {
		return nil, rdad.ErrInvalid
	}
	body := *i.Body
	if p != nil {
		var found bool
		body, found = strings.CutSuffix(body, giteaFooter(p))
		if !found || p.Gitea == nil || i.User.ID != p.Gitea.BotID || i.Title != p.Title || digestGitea(body) != p.Gitea.BodyHash {
			return nil, rdad.ErrConflict
		}
	}
	out := &github.ProjectIssue{ID: i.ID, RepositoryID: repo.ID, Number: n, URL: i.URL, Title: i.Title, Body: body, UpdatedAt: i.Updated.UTC()}
	data, err := json.Marshal(struct {
		Schema string `json:"schema"`
		*github.ProjectIssue
	}{"arun.gitea.issue.v1", out})
	if err != nil || len(data)+64 > github.MaxProjectIssueJSON {
		return nil, rdad.ErrInvalid
	}
	out.SnapshotSHA256 = digestGitea(string(data))
	return out, nil
}

func (g *giteaClient) lookup(ctx context.Context, token string, repo github.ProjectRepository, p *remotePending) (*github.ProjectIssue, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var found *github.ProjectIssue
	// Continue even after the first match. Incomplete scans never settle a POST.
	for page := 1; page <= 1000; page++ {
		var items []giteaIssue
		endpoint := fmt.Sprintf("/repos/%s/issues?state=all&type=issues&limit=50&page=%d", repo.FullName, page)
		if err := g.get(ctx, token, endpoint, &items); err != nil || items == nil {
			return nil, rdad.ErrConflict
		}
		if len(items) == 0 {
			return found, nil
		}
		for index := range items {
			i := &items[index]
			if i.Body == nil {
				return nil, rdad.ErrConflict
			}
			if !strings.Contains(*i.Body, p.Marker) {
				continue
			}
			if found != nil {
				return nil, rdad.ErrConflict
			}
			match, err := i.snapshot(g.base.String(), repo, i.Number, p)
			if err != nil {
				return nil, err
			}
			found = match
		}
	}
	return nil, rdad.ErrConflict
}

func (op *issueOperation) runGitea(ctx context.Context, s *Server, grant *remoteRepositoryGrant, p *remotePending, send bool) (*github.ProjectIssue, error) {
	repo, token, err := s.giteaRepo(ctx, grant, op.actor, op.githubID)
	if err != nil {
		return nil, err
	}
	g := s.gitea
	endpoint := "/repos/" + repo.FullName + "/issues"
	var issue *github.ProjectIssue
	if op.action == "read" {
		value := strings.TrimSpace(op.input.Issue)
		value = strings.TrimPrefix(value, g.base.String()+"/"+repo.FullName+"/issues/")
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n <= 0 || strconv.FormatInt(n, 10) != value {
			return nil, rdad.ErrInvalid
		}
		var record giteaIssue
		if err := g.get(ctx, token, endpoint+"/"+value, &record); err != nil {
			return nil, err
		}
		issue, err = record.snapshot(g.base.String(), repo, n, nil)
		if err != nil {
			return nil, err
		}
	} else {
		if p == nil || p.Gitea == nil || p.Gitea.ActorID != op.githubID || p.Gitea.BotID != grant.Gitea.BotID {
			return nil, rdad.ErrConflict
		}
		if send {
			cat, err := s.currentRemoteCatalog()
			if err != nil {
				return nil, err
			}
			live, err := cat.remoteGrant(op.actor, repo.ID)
			writer := giteaWriteToken(repo.ID)
			if err != nil || !live.AllowCreate || *live.Gitea != *grant.Gitea || !repo.CanCreate || writer == "" || !time.Now().Before(op.expires) {
				return nil, rdad.ErrForbidden
			}
			data, err := json.Marshal(map[string]string{"title": p.Title, "body": op.input.Body + giteaFooter(p)})
			if err != nil {
				return nil, err
			}
			var record giteaIssue
			if err := op.sharedIssue(ctx, s, grant, p, ""); err != nil {
				return nil, err
			}
			if g.request(ctx, giteaRequest{route: "/api/v1" + endpoint, authorization: "token " + writer, body: bytes.NewReader(data), contentType: "application/json", status: http.StatusCreated}, &record) != nil {
				return nil, nil
			}
			issue, err = record.snapshot(g.base.String(), repo, record.Number, p)
			if err != nil {
				return nil, nil
			}
		} else {
			issue, err = g.lookup(ctx, token, repo, p)
			if err != nil || issue == nil {
				return nil, nil
			}
		}
	}
	if _, _, err = s.giteaRepo(ctx, grant, op.actor, op.githubID); err != nil {
		return nil, err
	}
	return op.finish(s, grant, issue, p)
}
