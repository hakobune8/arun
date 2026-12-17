// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

const notificationFileLimit = 8 << 20

var errNotificationChanged = errors.New("notification request or authority changed")

type projectNotificationClient interface {
	CreateProjectNotification(context.Context, github.ProjectNotificationTarget, github.ProjectNotificationRecipient, string, string, func(int64) error) (github.ProjectNotificationComment, error)
	FindProjectNotification(context.Context, github.ProjectNotificationTarget, string, int64) (github.ProjectNotificationComment, bool, error)
}

func (s *Server) notificationGitHub() projectNotificationClient {
	if s.decisionGitHub != nil {
		return s.decisionGitHub
	}
	return github.ProjectGitHub{}
}

type notificationDelivery struct {
	Request    notificationRequest                 `json:"request"`
	Recipient  github.ProjectNotificationRecipient `json:"recipient"`
	Target     github.ProjectNotificationTarget    `json:"target"`
	Generation int64                               `json:"generation"`
	Owner      string                              `json:"owner"`
	Marker     string                              `json:"marker"`
	Status     string                              `json:"status"`
	Reason     string                              `json:"reason,omitempty"`
	BotID      int64                               `json:"botId,omitempty"`
	Comment    github.ProjectNotificationComment   `json:"comment,omitempty"`
	Attempts   int                                 `json:"attempts,omitempty"`
	NextCheck  *time.Time                          `json:"nextCheck,omitempty"`
	UpdatedAt  time.Time                           `json:"updatedAt"`
}

type notificationLedger struct {
	sharedInput []byte
	Version     int                    `json:"version"`
	Deliveries  []notificationDelivery `json:"deliveries"`
}

type notificationStatus struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

func notificationMarker(repo, generation, recipient int64, requestID string) string {
	return notificationHash([]string{strconv.FormatInt(repo, 10), strconv.FormatInt(generation, 10), requestID, strconv.FormatInt(recipient, 10)})
}

func isNotificationDigest(value string) bool {
	if len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (s *Server) notificationPath(repoID int64, create bool) (string, error) {
	dir := filepath.Join(s.projects.Directory, "github-notifications")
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
		return "", errors.New("GitHub notification ledger is not private")
	}
	return filepath.Join(dir, remoteID(repoID)+".json"), nil
}

func (s *Server) readNotificationLedger(repoID int64) (*notificationLedger, error) {
	ledger := &notificationLedger{Version: 1, Deliveries: []notificationDelivery{}}
	if s.control != nil {
		r, err := s.sharedRegistration(repoID)
		if err != nil {
			return nil, err
		}
		if len(r.Outbox) == 0 {
			return ledger, nil
		}
		if len(r.Outbox) > notificationFileLimit || json.Unmarshal(r.Outbox, ledger) != nil {
			return nil, rdad.ErrInvalid
		}
		ledger.sharedInput = r.Outbox
	} else {
		path, err := s.notificationPath(repoID, false)
		if err == nil {
			err = decodeProtectedRecord(path, notificationFileLimit, ledger)
		}
		if errors.Is(err, os.ErrNotExist) {
			return ledger, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if ledger.Version != 1 {
		return nil, errors.New("invalid GitHub notification ledger version")
	}
	seen := make(map[string]bool, len(ledger.Deliveries))
	for i := range ledger.Deliveries {
		n := &ledger.Deliveries[i]
		if n.Marker != notificationMarker(repoID, n.Generation, n.Recipient.UserID, n.Request.ID) ||
			seen[n.Marker] || n.Generation < 1 || n.Owner == "" || !n.Recipient.Valid() ||
			n.Target.RepositoryID != repoID || n.Target.InstallationID < 1 || n.Target.IssueID < 1 || n.Target.Number < 1 ||
			n.Request.At.IsZero() || n.Request.Expires.IsZero() || n.Request.Version == "" ||
			n.Request.Fragment == "" || projectReturnFragment(n.Request.Fragment) != n.Request.Fragment ||
			!slices.Contains([]string{"pending", "checking", "sent", "blocked", "canceled"}, n.Status) ||
			(n.Status == "checking" || n.Status == "sent") && n.BotID < 1 ||
			n.Status == "sent" && n.Comment.ID < 1 || n.UpdatedAt.IsZero() {
			return nil, errors.New("invalid GitHub notification entry")
		}
		seen[n.Marker] = true
	}
	return ledger, nil
}

func (s *Server) writeNotificationLedger(repoID int64, ledger *notificationLedger) error {
	raw, err := json.Marshal(ledger)
	if err != nil {
		return err
	}
	if len(raw) > notificationFileLimit {
		return errors.New("GitHub notification ledger capacity reached")
	}
	if s.control != nil {
		r, err := s.sharedRegistration(repoID)
		if err != nil {
			return err
		}
		if err := s.control.SaveOutbox(context.Background(), r.ID, r.Generation, ledger.sharedInput, raw); err != nil {
			return err
		}
		ledger.sharedInput = raw
		return nil
	}
	path, err := s.notificationPath(repoID, true)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".github-notifications-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(raw)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return protectedfs.SyncParent(path)
}

func (s *Server) projectNotificationGrant(repoID int64) (*remoteProject, *remoteRepositoryGrant, error) {
	record, err := s.readRemoteRecord(repoID)
	if err != nil {
		return nil, nil, err
	}
	project := &record.Generations[len(record.Generations)-1]
	catalog, err := s.currentRemoteCatalog()
	if err != nil {
		return nil, nil, err
	}
	grant, err := catalog.remoteGrant(project.LinkedBy, repoID)
	return project, grant, err
}

func (p *remoteProject) newNotification(grant *remoteRepositoryGrant, recipient github.ProjectNotificationRecipient, request *notificationRequest, now time.Time) *notificationDelivery {
	target, ok := p.notificationTarget(grant)
	if !ok || request.Fragment == "" || request.At.IsZero() || request.At.Before(grant.Notifications.EnabledAt) ||
		!now.Before(request.Expires) {
		return nil
	}
	return &notificationDelivery{Request: *request, Recipient: recipient, Target: target, Generation: p.Generation,
		Owner: p.LinkedBy, Marker: notificationMarker(p.RepositoryID, p.Generation, recipient.UserID, request.ID), Status: "pending", UpdatedAt: now}
}

func (s *Server) notificationCurrent(ctx context.Context, notice *notificationDelivery) (*remoteProject, bool, error) {
	project, grant, err := s.projectNotificationGrant(notice.Target.RepositoryID)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, rdad.ErrForbidden) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if project.Generation != notice.Generation || !strings.EqualFold(project.LinkedBy, notice.Owner) {
		return project, false, nil
	}
	target, ok := project.notificationTarget(grant)
	if !ok || target != notice.Target || !slices.Contains(grant.Notifications.Recipients, notice.Recipient) {
		return project, false, nil
	}
	now := time.Now().UTC()
	requests, err := s.notificationRequests(ctx, project, grant, notice.Recipient, now)
	if err != nil {
		return nil, false, err
	}
	for _, request := range requests {
		if request.ID == notice.Request.ID && request.Version == notice.Request.Version && request.Fragment == notice.Request.Fragment &&
			!request.At.Before(grant.Notifications.EnabledAt) && now.Before(request.Expires) && now.Before(notice.Request.Expires) {
			return project, true, nil
		}
	}
	return project, false, nil
}

// The control plane uses its configured HTTPS origin and a validated
// application fragment. The comment never interpolates Issue or draft text.
func (s *Server) notificationBody(project *remoteProject, notice *notificationDelivery) (string, error) {
	origin, ok := strings.CutSuffix(s.auth.RedirectURL, "/auth/callback")
	configured := strings.TrimSpace(os.Getenv("ARUN_PUBLIC_URL"))
	parsed, err := url.Parse(origin)
	if !ok || err != nil || !s.auth.oauthConfigured() || configured != origin || parsed.Scheme != "https" ||
		parsed.Hostname() == "" || origin != "https://"+parsed.Host {
		return "", errors.New("GitHub notifications require the configured authenticated HTTPS origin")
	}
	var action string
	switch notice.Request.Kind {
	case "rfc":
		action = "RFC 案を確認してください。"
	case "initial_contract":
		action = "予備設計を確認してください。"
	case "initial_plan":
		action = "実装計画を確認してください。"
	case "artifact":
		action = "成果物を確認してください。"
	case "recovery_proposal":
		action = "変更案を確認してください。"
	case "restart_plan":
		action = "再開計画を確認してください。"
	case "stop", "rfc_stop":
		action = "停止した作業を確認してください。"
	default:
		return "", errors.New("unsupported GitHub notification request")
	}
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		switch r {
		case '@':
			return '＠'
		case '[', ']', '(', ')', '<', '>', '`', '*', '_', '~', '\\':
			return ' '
		default:
			return r
		}
	}, project.Name)
	return "@" + notice.Recipient.Login + " " + strings.Join(strings.Fields(name), " ") + " — " + action +
		" [ARUN で確認](" + origin + "/" + notice.Request.Fragment + ")", nil
}

func (s *Server) processNotification(ctx context.Context, ledger *notificationLedger, notice *notificationDelivery) error {
	commit := func(status string, delay time.Duration) error {
		now := time.Now().UTC()
		notice.Status, notice.UpdatedAt, notice.NextCheck = status, now, nil
		if delay != 0 {
			next := now.Add(delay)
			notice.NextCheck = &next
		}
		return s.writeNotificationLedger(notice.Target.RepositoryID, ledger)
	}
	if notice.Status == "checking" {
		_, grant, err := s.projectNotificationGrant(notice.Target.RepositoryID)
		if err != nil || grant.InstallationID != notice.Target.InstallationID {
			notice.Reason = "review"
			return commit("checking", time.Minute)
		}
		comment, found, err := s.notificationGitHub().FindProjectNotification(ctx, notice.Target, notice.Marker, notice.BotID)
		if err != nil || !found {
			notice.Reason = "review"
			return commit("checking", time.Minute)
		}
		notice.Comment, notice.Reason = comment, ""
		return commit("sent", 0)
	}
	project, current, err := s.notificationCurrent(ctx, notice)
	if err != nil {
		return err
	}
	if !current {
		return commit("canceled", 0)
	}
	body, err := s.notificationBody(project, notice)
	if err != nil {
		notice.Reason = "origin"
		return commit("blocked", 0)
	}
	comment, err := s.notificationGitHub().CreateProjectNotification(ctx, notice.Target, notice.Recipient, body, notice.Marker, func(botID int64) error {
		// Hold the same fences as interactive decisions while claiming the POST.
		var fence *sync.Mutex
		if project.LegacyProjectID != "" {
			fence = s.legacyFence(project.LegacyProjectID)
			fence.Lock()
			defer fence.Unlock()
		}
		s.remoteMu.Lock()
		defer s.remoteMu.Unlock()
		p, current, err := s.notificationCurrent(ctx, notice)
		if err != nil {
			return err
		}
		if !current || p.Name != project.Name || ctx.Err() != nil || botID < 1 {
			return errNotificationChanged
		}
		notice.BotID = botID
		return commit("checking", 0)
	})
	var rateLimit *github.ProjectCommentRateLimit
	switch {
	case err == nil:
		notice.Comment, notice.Reason = comment, ""
		return commit("sent", 0)
	case errors.Is(err, github.ErrProjectCommentRejected):
		notice.BotID, notice.Reason = 0, "rejected"
		if errors.Is(err, github.ErrProjectGitHubDenied) {
			notice.Reason = "access"
		}
		return commit("blocked", 0)
	case errors.As(err, &rateLimit):
		notice.BotID, notice.Reason = 0, ""
		return commit("pending", rateLimit.RetryAfter)
	case notice.Status == "checking":
		return commit("checking", time.Minute)
	case errors.Is(err, errNotificationChanged):
		return commit("canceled", 0)
	case errors.Is(err, github.ErrProjectCommentNotSent):
		notice.Attempts++
		switch {
		case errors.Is(err, github.ErrProjectGitHubDenied):
			notice.Reason = "access"
		case errors.Is(err, github.ErrProjectGitHubTarget):
			notice.Reason = "target"
		case notice.Attempts >= 3:
			notice.Reason = "preflight"
		}
		if notice.Reason != "" {
			return commit("blocked", 0)
		}
		return commit("pending", time.Duration(notice.Attempts)*15*time.Second)
	default:
		return err
	}
}

func (s *Server) syncProjectNotifications(ctx context.Context, repoID int64) error {
	ledger, err := s.readNotificationLedger(repoID)
	if err != nil {
		return err
	}
	// A stale or unavailable workflow must not prevent readback of a
	// possible post. Reconcile before reading authoritative requests.
	now := time.Now().UTC()
	for i := range ledger.Deliveries {
		notice := &ledger.Deliveries[i]
		if notice.Status == "checking" && (notice.NextCheck == nil || !now.Before(*notice.NextCheck)) {
			if err := s.processNotification(ctx, ledger, notice); err != nil {
				return err
			}
		}
	}
	project, grant, grantErr := s.projectNotificationGrant(repoID)
	if grantErr != nil && !errors.Is(grantErr, os.ErrNotExist) && !errors.Is(grantErr, rdad.ErrForbidden) {
		return grantErr
	}
	if grantErr == nil && grant.Notifications != nil {
		for _, recipient := range grant.Notifications.Recipients {
			requests, err := s.notificationRequests(ctx, project, grant, recipient, now)
			if err != nil {
				return err
			}
			for _, request := range requests {
				notice := project.newNotification(grant, recipient, &request, now)
				if notice == nil || slices.ContainsFunc(ledger.Deliveries, func(row notificationDelivery) bool { return notice.Marker == row.Marker }) {
					continue
				}
				ledger.Deliveries = append(ledger.Deliveries, *notice)
				if err := s.writeNotificationLedger(repoID, ledger); err != nil {
					return err
				}
			}
		}
	}
	for i := range ledger.Deliveries {
		notice := &ledger.Deliveries[i]
		if notice.Status != "pending" {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// An unresolved comment stays bound to its original Issue. Allow
		// independent requests to the same Issue without switching targets.
		if notice.NextCheck != nil && now.Before(*notice.NextCheck) ||
			slices.ContainsFunc(ledger.Deliveries, func(row notificationDelivery) bool {
				return row.Status == "checking" && row.Target != notice.Target
			}) {
			_, current, err := s.notificationCurrent(ctx, notice)
			if err != nil {
				return err
			}
			if !current {
				notice.Status, notice.UpdatedAt, notice.NextCheck = "canceled", now, nil
				if err := s.writeNotificationLedger(repoID, ledger); err != nil {
					return err
				}
			}
			continue
		}
		if err := s.processNotification(ctx, ledger, notice); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) runProjectNotifications(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var workers sync.WaitGroup
	defer workers.Wait()
	var active sync.Map
	for ctx.Err() == nil {
		catalog, err := s.currentRemoteCatalog()
		if err == nil {
			for i := range catalog.RemoteRepositories {
				grant := &catalog.RemoteRepositories[i]
				if grant.Notifications == nil {
					path, err := s.notificationPath(grant.RepositoryID, false)
					if err != nil {
						continue
					}
					if _, err := os.Lstat(path); err != nil {
						continue
					}
				}
				if _, busy := active.LoadOrStore(grant.RepositoryID, struct{}{}); busy {
					continue
				}
				workers.Add(1)
				go func(repoID int64) {
					defer workers.Done()
					defer active.Delete(repoID)
					run, cancel := context.WithTimeout(ctx, 60*time.Second)
					defer cancel()
					if err := s.syncProjectNotifications(run, repoID); err != nil && !errors.Is(err, context.Canceled) {
						slog.Warn("GitHub decision notifications unavailable", "repository", repoID, "error", err)
					}
				}(grant.RepositoryID)
			}
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

func (s *Server) visibleProjectNotification(p *remoteProject, actor string) *notificationStatus {
	ledger, err := s.readNotificationLedger(p.RepositoryID)
	if err != nil {
		return nil
	}
	var newest *notificationDelivery
	for i := range ledger.Deliveries {
		notice := &ledger.Deliveries[i]
		if p.Generation != notice.Generation || (!strings.EqualFold(notice.Owner, actor) && !strings.EqualFold(notice.Recipient.Login, actor)) ||
			notice.Status == "canceled" {
			continue
		}
		if newest == nil || notice.Status == "checking" || (newest.Status != "checking" && notice.UpdatedAt.After(newest.UpdatedAt)) {
			newest = notice
		}
	}
	if newest == nil {
		return nil
	}
	return &notificationStatus{Status: newest.Status, Reason: newest.Reason}
}

// A login may be reused by a different GitHub account. A configured
// recipient and a previously notified login remain bound to their numeric ID
// for this generation, including on the existing decision endpoints.
func (s *Server) notificationIdentityAllowed(project *remoteProject, grant *remoteRepositoryGrant, user *authUser) bool {
	if grant != nil && grant.Notifications != nil && grant.Notifications.Generation == project.Generation {
		for _, recipient := range grant.Notifications.Recipients {
			if strings.EqualFold(recipient.Login, user.Login) {
				return user.GitHubID == recipient.UserID
			}
		}
	}
	ledger, err := s.readNotificationLedger(project.RepositoryID)
	if err != nil {
		return false
	}
	for i := range ledger.Deliveries {
		delivery := &ledger.Deliveries[i]
		if delivery.Generation == project.Generation && strings.EqualFold(delivery.Recipient.Login, user.Login) &&
			delivery.Recipient.UserID != user.GitHubID {
			return false
		}
	}
	return true
}

func (s *Server) legacyProjectNotification(id string, user *authUser) (*notificationStatus, bool) {
	project, err := s.findRemoteGeneration(func(p *remoteProject) bool { return p.LegacyProjectID == id })
	if err != nil {
		return nil, false
	}
	if project == nil {
		return nil, !s.isGitea()
	}
	catalog, err := s.currentRemoteCatalog()
	if err != nil {
		return nil, false
	}
	grant, _ := catalog.remoteGrant(project.LinkedBy, project.RepositoryID)
	if s.isGitea() {
		if grant == nil || project.State != "active" || user.GitHubID <= 0 || !grant.hasActor(user.Login) {
			return nil, false
		}
		ctx, cancel := context.WithTimeout(context.Background(), rfcHostCheckTimeout)
		defer cancel()
		_, _, err := s.giteaRepo(ctx, grant, user.Login, user.GitHubID)
		return nil, err == nil
	}
	if project.Planning != nil && project.Planning.Start != nil &&
		strings.EqualFold(project.LinkedBy, user.Login) && project.Planning.Start.GitHubID != user.GitHubID {
		return nil, false
	}
	if !s.notificationIdentityAllowed(project, grant, user) {
		return nil, false
	}
	if project.State != "active" {
		return nil, true
	}
	return s.visibleProjectNotification(project, user.Login), true
}
