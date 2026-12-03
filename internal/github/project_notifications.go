// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	ErrProjectCommentNotSent  = errors.New("no notification comment was sent")
	ErrProjectCommentRejected = errors.New("GitHub rejected the notification comment")
	ErrProjectCommentUnknown  = errors.New("notification comment must be reconciled")
)

// ProjectCommentRateLimit indicates a refused POST that may be retried after RetryAfter.
type ProjectCommentRateLimit struct{ RetryAfter time.Duration }

func (*ProjectCommentRateLimit) Error() string { return "GitHub rate limited the notification comment" }

func notificationRetryDelay(resp *githubIssueHTTPError, now time.Time) time.Duration {
	var delay time.Duration
	if seconds, err := strconv.ParseUint(resp.retryAfter, 10, 32); err == nil {
		delay = time.Duration(seconds) * time.Second
	}
	if epoch, err := strconv.ParseInt(resp.rateReset, 10, 64); err == nil {
		delay = max(delay, time.Unix(epoch, 0).Sub(now))
	}
	if delay <= 0 {
		return time.Minute
	}
	return delay
}

type ProjectNotificationRecipient struct {
	UserID int64  `json:"userId"`
	Login  string `json:"login"`
}

var notificationLogin = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

func (r ProjectNotificationRecipient) Valid() bool {
	return r.UserID > 0 && notificationLogin.MatchString(r.Login)
}

type ProjectNotificationTarget struct {
	InstallationID int64 `json:"installationId"`
	RepositoryID   int64 `json:"repositoryId"`
	IssueID        int64 `json:"issueId"`
	Number         int64 `json:"number"`
}

type ProjectNotificationComment struct {
	ID  int64  `json:"id"`
	URL string `json:"url"`
}

type githubNotificationComment struct {
	ProjectNotificationComment
	HTMLURL  string    `json:"html_url"`
	IssueURL string    `json:"issue_url"`
	Body     string    `json:"body"`
	User     githubBot `json:"user"`
}

func notificationFooter(marker string) string {
	return "<!-- arun:decision-notification=" + marker + " -->"
}

func (s *projectGitHubSession) notificationIssue(ctx context.Context, target ProjectNotificationTarget) (string, error) {
	if s.repo.ID != target.RepositoryID || target.IssueID < 1 || target.Number < 1 {
		return "", ErrProjectGitHubTarget
	}
	path := "/repos/" + s.repo.FullName + "/issues/" + strconv.FormatInt(target.Number, 10)
	var issue githubIssueRecord
	if err := probeAPIRequest(ctx, s.client, http.MethodGet, path, s.token, nil, http.StatusOK, &issue); err != nil {
		return "", err
	}
	if _, err := issue.snapshot(&s.repo, target.Number); err != nil || issue.ID != target.IssueID {
		return "", ErrProjectGitHubTarget
	}
	return path, s.confirmSource(ctx)
}

func (s *projectGitHubSession) notificationRecipient(ctx context.Context, recipient ProjectNotificationRecipient) error {
	var current githubBot
	if err := probeAPIRequest(ctx, s.client, http.MethodGet, "/user/"+strconv.FormatInt(recipient.UserID, 10), s.token, nil, http.StatusOK, &current); err != nil {
		return err
	}
	if current.ID != recipient.UserID || current.Type != "User" || !strings.EqualFold(current.Login, recipient.Login) {
		return ErrProjectGitHubDenied
	}
	var access struct {
		Permission string    `json:"permission"`
		User       githubBot `json:"user"`
	}
	path := "/repos/" + s.repo.FullName + "/collaborators/" + url.PathEscape(current.Login) + "/permission"
	if err := probeAPIRequest(ctx, s.client, http.MethodGet, path, s.token, nil, http.StatusOK, &access); err != nil {
		return err
	}
	if access.User.ID != recipient.UserID || !strings.EqualFold(access.User.Login, current.Login) ||
		!slices.Contains([]string{"read", "write", "admin"}, access.Permission) {
		return ErrProjectGitHubDenied
	}
	return nil
}

func (c *githubNotificationComment) matches(path, marker string, bot githubBot) bool {
	issueLink := "https://github.com/" + strings.TrimPrefix(path, "/repos/")
	return c.ID > 0 && c.IssueURL == issueProbeAPI+path &&
		c.HTMLURL == issueLink+"#issuecomment-"+strconv.FormatInt(c.ID, 10) &&
		sameProjectBot(c.User, bot) && strings.HasSuffix(strings.ReplaceAll(c.Body, "\r\n", "\n"), "\n\n"+notificationFooter(marker))
}

// CreateProjectNotification admits a single POST after the caller durably
// records the bot ID and rechecks the Controller's request and authority.
func (p ProjectGitHub) CreateProjectNotification(ctx context.Context, target ProjectNotificationTarget, recipient ProjectNotificationRecipient,
	body, marker string, beforeSend func(botID int64) error) (ProjectNotificationComment, error) {
	notSent := func(err error) (ProjectNotificationComment, error) {
		return ProjectNotificationComment{}, errors.Join(ErrProjectCommentNotSent, err)
	}
	if !recipient.Valid() || !projectMarker.MatchString(marker) || strings.TrimSpace(body) == "" || beforeSend == nil {
		return notSent(ErrProjectGitHubTarget)
	}
	session, err := p.open(ctx, target.InstallationID, target.RepositoryID, true)
	if err != nil {
		return notSent(err)
	}
	if !session.canCreate {
		return notSent(ErrProjectGitHubDenied)
	}
	bot, err := session.bot(ctx)
	if err != nil {
		return notSent(err)
	}
	path, err := session.notificationIssue(ctx, target)
	if err != nil {
		return notSent(err)
	}
	if err := session.notificationRecipient(ctx, recipient); err != nil {
		return notSent(err)
	}
	commentFound, found, err := session.findNotification(ctx, path, marker, bot)
	if err != nil {
		return notSent(err)
	}
	if !time.Now().Before(session.expires) || ctx.Err() != nil {
		return notSent(ErrProjectGitHubDenied)
	}
	body = body + "\n\n" + notificationFooter(marker)
	payload, err := json.Marshal(struct {
		Body string `json:"body"`
	}{body})
	if err != nil {
		return notSent(err)
	}
	if err := beforeSend(bot.ID); err != nil {
		return notSent(err)
	}
	if found {
		return commentFound, nil
	}
	var comment githubNotificationComment
	if err := probeAPIRequest(ctx, session.client, http.MethodPost, path+"/comments", session.token, bytes.NewReader(payload), http.StatusCreated, &comment); err != nil {
		var response *githubIssueHTTPError
		if errors.As(err, &response) {
			rateLimitIndicated := response.retryAfter != "" || response.rateReset != "" || response.secondaryRateLimit
			switch {
			case response.status == http.StatusTooManyRequests || response.status == http.StatusForbidden && rateLimitIndicated:
				return ProjectNotificationComment{}, &ProjectCommentRateLimit{RetryAfter: notificationRetryDelay(response, time.Now())}
			case response.status == http.StatusForbidden:
				return ProjectNotificationComment{}, errors.Join(ErrProjectCommentRejected, ErrProjectGitHubDenied)
			case response.status == http.StatusUnprocessableEntity:
				return ProjectNotificationComment{}, ErrProjectCommentRejected
			}
		}
		return ProjectNotificationComment{}, ErrProjectCommentUnknown
	}
	if !comment.matches(path, marker, bot) || strings.ReplaceAll(comment.Body, "\r\n", "\n") != body || session.confirmSource(ctx) != nil {
		return ProjectNotificationComment{}, ErrProjectCommentUnknown
	}
	return ProjectNotificationComment{ID: comment.ID, URL: comment.HTMLURL}, nil
}

// FindProjectNotification only reads the original target. Discovery of
// multiple matching comments or an incomplete scan cannot authorize a resend.
func (p ProjectGitHub) FindProjectNotification(ctx context.Context, target ProjectNotificationTarget, marker string, botID int64) (ProjectNotificationComment, bool, error) {
	if botID < 1 || !projectMarker.MatchString(marker) {
		return ProjectNotificationComment{}, false, ErrProjectGitHubTarget
	}
	session, err := p.open(ctx, target.InstallationID, target.RepositoryID, false)
	if err != nil {
		return ProjectNotificationComment{}, false, err
	}
	bot, err := session.bot(ctx)
	if err != nil {
		return ProjectNotificationComment{}, false, err
	}
	if bot.ID != botID {
		return ProjectNotificationComment{}, false, ErrProjectGitHubDenied
	}
	path, err := session.notificationIssue(ctx, target)
	if err != nil {
		return ProjectNotificationComment{}, false, err
	}
	return session.findNotification(ctx, path, marker, bot)
}

func (session *projectGitHubSession) findNotification(ctx context.Context, path, marker string, bot githubBot) (ProjectNotificationComment, bool, error) {
	const pageSize = 10
	query := url.Values{"per_page": {strconv.Itoa(pageSize)}}
	var found ProjectNotificationComment
	for page := 1; page <= 1000; page++ {
		query.Set("page", strconv.Itoa(page))
		var comments []githubNotificationComment
		link, err := probeAPIResponse(ctx, session.client, http.MethodGet, path+"/comments?"+query.Encode(), session.token, nil, http.StatusOK, &comments)
		if err != nil {
			return ProjectNotificationComment{}, false, err
		}
		if comments == nil {
			return ProjectNotificationComment{}, false, ErrProjectCommentUnknown
		}
		for _, comment := range comments {
			if comment.matches(path, marker, bot) {
				if found.ID != 0 && found.ID != comment.ID {
					return ProjectNotificationComment{}, false, ErrProjectCommentUnknown
				}
				found = ProjectNotificationComment{ID: comment.ID, URL: comment.HTMLURL}
			}
		}
		if !strings.Contains(link, `rel="next"`) && len(comments) < pageSize {
			if err := session.confirmSource(ctx); err != nil {
				return ProjectNotificationComment{}, false, err
			}
			return found, found.ID > 0, nil
		}
	}
	return ProjectNotificationComment{}, false, ErrProjectCommentUnknown
}
