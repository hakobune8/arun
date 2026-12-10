// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Errors for the project's authorization, source selection and reconciliation gates.
var (
	ErrProjectGitHubDenied   = errors.New("GitHub App access to this repository operation is unavailable")
	ErrProjectGitHubTarget   = errors.New("the requested GitHub repository or issue could not be confirmed")
	ErrProjectIssueNotSent   = errors.New("no issue creation request was sent to GitHub")
	ErrProjectIssueUncertain = errors.New("the result of this GitHub issue creation requires reconciliation")
)

type githubIssueHTTPError struct {
	method, path       string
	status             int
	retryAfter         string
	rateReset          string
	secondaryRateLimit bool
}

func (e *githubIssueHTTPError) Error() string {
	return fmt.Sprintf("GitHub %s %s returned HTTP %d", e.method, e.path, e.status)
}

func (e *githubIssueHTTPError) Unwrap() error {
	switch e.status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrProjectGitHubDenied
	case http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity:
		return ErrProjectGitHubTarget
	default:
		return nil
	}
}

// ProjectRepository identifies a currently accessible repository. CanCreate
// is true only after an issues:write token has been confirmed for this ID.
type ProjectRepository struct {
	ID        int64  `json:"id"`
	FullName  string `json:"fullName"`
	CanCreate bool   `json:"canCreate"`
}

// MaxProjectIssueJSON bounds a durable source snapshot. The registry reserves
// this much space before it allows the single outbound creation request.
const MaxProjectIssueJSON = 2 << 20

// ProjectIssue is the observed GitHub input, including its source and immutable digest.
type ProjectIssue struct {
	ID             int64     `json:"id"`
	RepositoryID   int64     `json:"repositoryId"`
	Number         int64     `json:"number"`
	URL            string    `json:"url"`
	Title          string    `json:"title"`
	Body           string    `json:"body"`
	UpdatedAt      time.Time `json:"updatedAt"`
	SnapshotSHA256 string    `json:"snapshotSHA256"`
}

type githubBot struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Type  string `json:"type"`
}

type githubIssueRecord struct {
	ID            int64           `json:"id"`
	Number        int64           `json:"number"`
	Title         *string         `json:"title"`
	Body          json.RawMessage `json:"body"`
	State         string          `json:"state"`
	URL           string          `json:"url"`
	HTMLURL       string          `json:"html_url"`
	RepositoryURL string          `json:"repository_url"`
	UpdatedAt     time.Time       `json:"updated_at"`
	PullRequest   json.RawMessage `json:"pull_request"`
	User          githubBot       `json:"user"`
}

func (i *githubIssueRecord) snapshot(repo *RepositorySummary, number int64) (ProjectIssue, error) {
	repoPath := "/repos/" + repo.FullName
	issuePath := "/issues/" + strconv.FormatInt(number, 10)
	if number <= 0 || i.ID <= 0 || i.Number != number || i.PullRequest != nil ||
		i.RepositoryURL != issueProbeAPI+repoPath || i.URL != issueProbeAPI+repoPath+issuePath ||
		i.HTMLURL != "https://github.com/"+repo.FullName+issuePath {
		return ProjectIssue{}, ErrProjectGitHubTarget
	}
	var body *string
	if i.Title == nil || *i.Title == "" || json.Unmarshal(i.Body, &body) != nil || i.UpdatedAt.IsZero() || (i.State != "open" && i.State != "closed") {
		return ProjectIssue{}, ErrProjectGitHubTarget
	}
	// Preserve the versioned byte representation used by issue-preflight,
	// including the distinction between null and empty issue bodies.
	snapshot := struct {
		Schema       string    `json:"schema"`
		RepositoryID int64     `json:"repositoryId"`
		IssueID      int64     `json:"issueId"`
		Number       int64     `json:"number"`
		Title        string    `json:"title"`
		Body         *string   `json:"body"`
		State        string    `json:"state"`
		UpdatedAt    time.Time `json:"updatedAt"`
	}{"arun.github.issue.v1", repo.ID, i.ID, number, *i.Title, body, i.State, i.UpdatedAt.UTC()}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return ProjectIssue{}, ErrProjectGitHubTarget
	}
	sum := sha256.Sum256(raw)
	issue := ProjectIssue{ID: i.ID, RepositoryID: repo.ID, Number: number, URL: i.HTMLURL, Title: *i.Title, UpdatedAt: snapshot.UpdatedAt, SnapshotSHA256: hex.EncodeToString(sum[:])}
	if body != nil {
		issue.Body = *body
	}
	encoded, err := json.Marshal(&issue)
	if err != nil || len(encoded) > MaxProjectIssueJSON {
		return ProjectIssue{}, ErrProjectGitHubTarget
	}
	return issue, nil
}

// ProjectGitHub uses the configured GitHub App identity with a freshly scoped
// installation token. Its zero value connects exclusively to api.github.com.
type ProjectGitHub struct {
	transport http.RoundTripper
}

var projectTransport = &http.Transport{}
var projectMarker = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
var projectAppSlug = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)

type projectGitHubSession struct {
	client          *http.Client
	repo            RepositorySummary
	botLogin, token string
	expires         time.Time
	canCreate       bool
}

func (p ProjectGitHub) open(ctx context.Context, installationID, repoID int64, wantWrite bool) (*projectGitHubSession, error) {
	if installationID < 1 || repoID < 1 {
		return nil, ErrProjectGitHubTarget
	}
	issuer := os.Getenv("GITHUB_APP_ID")
	appID, err := strconv.ParseInt(issuer, 10, 64)
	if err != nil || appID < 1 || strconv.FormatInt(appID, 10) != issuer {
		return nil, ErrProjectGitHubDenied
	}
	id := strconv.FormatInt(installationID, 10)
	jwt, err := preflightAppJWT(issuer, id, nil, time.Now())
	if err != nil {
		return nil, ErrProjectGitHubDenied
	}
	transport := p.transport
	if transport == nil {
		transport = projectTransport
	}
	s := &projectGitHubSession{client: &http.Client{Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	var install struct {
		ID          int64             `json:"id"`
		AppID       int64             `json:"app_id"`
		AppSlug     string            `json:"app_slug"`
		SuspendedAt *time.Time        `json:"suspended_at"`
		Permissions map[string]string `json:"permissions"`
	}
	if err := probeAPIRequest(ctx, s.client, http.MethodGet, "/app/installations/"+id, jwt, nil, http.StatusOK, &install); err != nil {
		return nil, err
	}
	perms := install.Permissions["issues"]
	if install.ID != installationID || install.AppID != appID || install.SuspendedAt != nil || install.Permissions["metadata"] != "read" || (perms != "read" && perms != "write") {
		return nil, ErrProjectGitHubDenied
	}
	// Some installation responses omit the App slug. Only the App's own
	// authenticated identity can supply the name used for bot resolution.
	if install.AppSlug == "" {
		var app struct {
			ID   int64  `json:"id"`
			Slug string `json:"slug"`
		}
		if err := probeAPIRequest(ctx, s.client, http.MethodGet, "/app", jwt, nil, http.StatusOK, &app); err != nil {
			return nil, err
		}
		if app.ID != appID {
			return nil, ErrProjectGitHubDenied
		}
		install.AppSlug = app.Slug
	}
	if !projectAppSlug.MatchString(install.AppSlug) {
		return nil, ErrProjectGitHubDenied
	}
	s.botLogin = install.AppSlug + "[bot]"
	access := "read"
	if wantWrite && perms == "write" {
		access = "write"
	}
	s.token, s.expires, err = scopedIssueToken(ctx, s.client, id, repoID, jwt, access)
	if err != nil {
		return nil, err
	}
	s.canCreate = access == "write"
	if err := probeAPIRequest(ctx, s.client, http.MethodGet, "/repositories/"+strconv.FormatInt(repoID, 10), s.token, nil, http.StatusOK, &s.repo); err != nil {
		return nil, err
	}
	_, name, _ := strings.Cut(s.repo.FullName, "/")
	if s.repo.ID != repoID || !probeRepository.MatchString(s.repo.FullName) || name == "." || name == ".." {
		return nil, ErrProjectGitHubTarget
	}
	return s, nil
}

// Name-based issue endpoints can survive a repository transfer or name reuse.
// Recheck the immutable identity before exporting any data from the read.
func (s *projectGitHubSession) confirmSource(ctx context.Context) error {
	var current RepositorySummary
	if err := probeAPIRequest(ctx, s.client, http.MethodGet, "/repos/"+s.repo.FullName, s.token, nil, http.StatusOK, &current); err != nil {
		return err
	}
	if current.ID != s.repo.ID || !strings.EqualFold(current.FullName, s.repo.FullName) {
		return ErrProjectGitHubTarget
	}
	return nil
}

func (s *projectGitHubSession) bot(ctx context.Context) (githubBot, error) {
	if s.botLogin == "" || !time.Now().Before(s.expires) {
		return githubBot{}, ErrProjectGitHubDenied
	}
	var bot githubBot
	if err := probeAPIRequest(ctx, s.client, http.MethodGet, "/users/"+url.PathEscape(s.botLogin), s.token, nil, http.StatusOK, &bot); err != nil {
		return githubBot{}, err
	}
	if bot.ID < 1 || bot.Type != "Bot" || !strings.EqualFold(bot.Login, s.botLogin) {
		return githubBot{}, ErrProjectGitHubDenied
	}
	return bot, nil
}

func sameProjectBot(actor, bot githubBot) bool {
	return actor.ID == bot.ID && actor.Type == "Bot" && strings.EqualFold(actor.Login, bot.Login)
}

// Repository resolves the current name from the immutable ID. Requesting the
// create capability still permits a repository granted read-only access.
func (p ProjectGitHub) Repository(ctx context.Context, installationID, repoID int64, wantWrite bool) (ProjectRepository, error) {
	s, err := p.open(ctx, installationID, repoID, wantWrite)
	if err != nil {
		return ProjectRepository{}, err
	}
	return ProjectRepository{ID: s.repo.ID, FullName: s.repo.FullName, CanCreate: s.canCreate}, nil
}

// ProjectActor identifies an authorized login, with its stable account ID when known.
type ProjectActor struct {
	Login string
	ID    int64
}

// RepositoryForActors verifies the current repository access of each actor
// using the same repository-scoped installation token.
func (p ProjectGitHub) RepositoryForActors(ctx context.Context, installationID, repoID int64, wantWrite bool, actors ...ProjectActor) (ProjectRepository, error) {
	if len(actors) == 0 {
		return ProjectRepository{}, ErrProjectGitHubDenied
	}
	for _, actor := range actors {
		if !projectGitHubLogin.MatchString(actor.Login) || actor.ID < 0 {
			return ProjectRepository{}, ErrProjectGitHubDenied
		}
	}
	s, err := p.open(ctx, installationID, repoID, wantWrite)
	if err != nil {
		return ProjectRepository{}, err
	}
	for _, actor := range actors {
		if err := s.requireRepositoryAccess(ctx, actor.Login, actor.ID); err != nil {
			if errors.Is(err, ErrProjectGitHubTarget) {
				return ProjectRepository{}, ErrProjectGitHubDenied
			}
			return ProjectRepository{}, err
		}
	}
	if err := s.confirmSource(ctx); err != nil {
		return ProjectRepository{}, err
	}
	return ProjectRepository{ID: s.repo.ID, FullName: s.repo.FullName, CanCreate: s.canCreate}, nil
}

var projectGitHubLogin = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

func (s *projectGitHubSession) requireRepositoryAccess(ctx context.Context, actor string, actorID int64) error {
	var access struct {
		Permission string    `json:"permission"`
		User       githubBot `json:"user"`
	}
	path := "/repos/" + s.repo.FullName + "/collaborators/" + url.PathEscape(actor) + "/permission"
	if err := probeAPIRequest(ctx, s.client, http.MethodGet, path, s.token, nil, http.StatusOK, &access); err != nil {
		return err
	}
	if access.User.ID < 1 || actorID != 0 && access.User.ID != actorID || !strings.EqualFold(access.User.Login, actor) {
		return ErrProjectGitHubDenied
	}
	switch access.Permission {
	case "read", "write", "admin":
		return nil
	default:
		return ErrProjectGitHubDenied
	}
}

// ReadIssue accepts issue numbers only within the repository covered by the grant.
func (p ProjectGitHub) ReadIssue(ctx context.Context, installationID, repoID, number int64) (ProjectIssue, error) {
	if number < 1 {
		return ProjectIssue{}, ErrProjectGitHubTarget
	}
	s, err := p.open(ctx, installationID, repoID, false)
	if err != nil {
		return ProjectIssue{}, err
	}
	var i githubIssueRecord
	path := "/repos/" + s.repo.FullName + "/issues/" + strconv.FormatInt(number, 10)
	if err := probeAPIRequest(ctx, s.client, http.MethodGet, path, s.token, nil, http.StatusOK, &i); err != nil {
		return ProjectIssue{}, err
	}
	issue, err := i.snapshot(&s.repo, number)
	if err != nil {
		return ProjectIssue{}, err
	}
	if err := s.confirmSource(ctx); err != nil {
		return ProjectIssue{}, err
	}
	return issue, nil
}

func issueFooter(marker string) string { return "<!-- arun:issue-operation=" + marker + " -->" }

// CreateProjectIssue makes at most one issue POST. Its caller owns the
// durable pre-send reservation and never replays an uncertain submission.
func (p ProjectGitHub) CreateProjectIssue(ctx context.Context, installationID, repoID int64, title, body, marker string) (ProjectIssue, error) {
	notSent := func(err error) (ProjectIssue, error) {
		return ProjectIssue{}, errors.Join(ErrProjectIssueNotSent, err)
	}
	if !projectMarker.MatchString(marker) || strings.TrimSpace(title) == "" {
		return notSent(ErrProjectGitHubTarget)
	}
	s, err := p.open(ctx, installationID, repoID, true)
	if err != nil {
		return notSent(err)
	}
	if !s.canCreate {
		return notSent(ErrProjectGitHubDenied)
	}
	bot, err := s.bot(ctx)
	if err != nil {
		return notSent(err)
	}
	body += "\n\n" + issueFooter(marker)
	payload, err := json.Marshal(CreateIssueRequest{Title: title, Body: body})
	if err != nil {
		return notSent(ErrProjectGitHubTarget)
	}
	if !time.Now().Before(s.expires) {
		return notSent(ErrProjectGitHubDenied)
	}
	var i githubIssueRecord
	err = probeAPIRequest(ctx, s.client, http.MethodPost, "/repos/"+s.repo.FullName+"/issues", s.token, bytes.NewReader(payload), http.StatusCreated, &i)
	if err != nil {
		if errors.Is(err, ErrProjectGitHubDenied) || errors.Is(err, ErrProjectGitHubTarget) {
			return ProjectIssue{}, err
		}
		return ProjectIssue{}, ErrProjectIssueUncertain
	}
	issue, err := i.snapshot(&s.repo, i.Number)
	if err != nil || !sameProjectBot(i.User, bot) || issue.Title != title || strings.ReplaceAll(issue.Body, "\r\n", "\n") != strings.ReplaceAll(body, "\r\n", "\n") {
		return ProjectIssue{}, ErrProjectIssueUncertain
	}
	if err := s.confirmSource(ctx); err != nil {
		return ProjectIssue{}, ErrProjectIssueUncertain
	}
	return issue, nil
}

// FindProjectIssue checks all issues created by the authenticated App bot,
// including closed issues. A partial scan cannot establish uniqueness.
func (p ProjectGitHub) FindProjectIssue(ctx context.Context, installationID, repoID int64, marker string) (ProjectIssue, bool, error) {
	if !projectMarker.MatchString(marker) {
		return ProjectIssue{}, false, ErrProjectGitHubTarget
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s, err := p.open(ctx, installationID, repoID, false)
	if err != nil {
		return ProjectIssue{}, false, err
	}
	bot, err := s.bot(ctx)
	if err != nil {
		return ProjectIssue{}, false, err
	}
	const pageSize = 10
	query := url.Values{"state": {"all"}, "creator": {bot.Login}, "sort": {"created"}, "direction": {"asc"}, "per_page": {strconv.Itoa(pageSize)}}
	var found ProjectIssue
	for page := 1; page <= 1000; page++ {
		if !time.Now().Before(s.expires) {
			return ProjectIssue{}, false, ErrProjectGitHubDenied
		}
		query.Set("page", strconv.Itoa(page))
		var items []githubIssueRecord
		link, err := probeAPIResponse(ctx, s.client, http.MethodGet, "/repos/"+s.repo.FullName+"/issues?"+query.Encode(), s.token, nil, http.StatusOK, &items)
		if err != nil {
			return ProjectIssue{}, false, err
		}
		if items == nil {
			return ProjectIssue{}, false, ErrProjectIssueUncertain
		}
		for n := range items {
			i := &items[n]
			if i.PullRequest != nil || !sameProjectBot(i.User, bot) {
				continue
			}
			var body string
			if len(i.Body) == 0 || json.Unmarshal(i.Body, &body) != nil {
				return ProjectIssue{}, false, ErrProjectIssueUncertain
			}
			if !strings.HasSuffix(body, "\n\n"+issueFooter(marker)) && !strings.HasSuffix(body, "\r\n\r\n"+issueFooter(marker)) {
				continue
			}
			issue, err := i.snapshot(&s.repo, i.Number)
			if err != nil || found.ID != 0 && found.ID != issue.ID {
				return ProjectIssue{}, false, ErrProjectIssueUncertain
			}
			found = issue
		}
		// Only construct requests to this repository. Never dereference a
		// URL or send credentials to an authority supplied by a Link header.
		if !strings.Contains(link, `rel="next"`) && len(items) < pageSize {
			if err := s.confirmSource(ctx); err != nil {
				return ProjectIssue{}, false, err
			}
			return found, found.ID != 0, nil
		}
	}
	return ProjectIssue{}, false, ErrProjectIssueUncertain
}
