// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"errors"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/github"
)

type notificationIssueBinding struct {
	ID     int64 `json:"id"`
	Number int64 `json:"number"`
}

type projectNotificationGrant struct {
	Generation    int64                                 `json:"generation"`
	EnabledAt     time.Time                             `json:"enabledAt"`
	PhaseIssue    *notificationIssueBinding             `json:"phaseIssue,omitempty"`
	SourceIssueID int64                                 `json:"sourceIssueId,omitempty"`
	Recipients    []github.ProjectNotificationRecipient `json:"recipients"`
}

func (n *projectNotificationGrant) validate(allowWrite bool) error {
	if n == nil {
		return nil
	}
	if !allowWrite || n.Generation < 1 || n.EnabledAt.IsZero() || n.SourceIssueID < 0 ||
		(n.PhaseIssue == nil && n.SourceIssueID == 0) ||
		(n.PhaseIssue != nil && (n.PhaseIssue.ID < 1 || n.PhaseIssue.Number < 1)) ||
		len(n.Recipients) == 0 || len(n.Recipients) > 32 {
		return errors.New("invalid GitHub notification grant in project catalog")
	}
	ids, logins := make(map[int64]bool), make(map[string]bool)
	for _, recipient := range n.Recipients {
		login := strings.ToLower(recipient.Login)
		if !recipient.Valid() || ids[recipient.UserID] || logins[login] {
			return errors.New("invalid or repeated recipient in GitHub notification grant")
		}
		ids[recipient.UserID], logins[login] = true, true
	}
	return nil
}

func (p *remoteProject) notificationTarget(grant *remoteRepositoryGrant) (github.ProjectNotificationTarget, bool) {
	n := grant.Notifications
	if n == nil || !grant.AllowCreate || p.State != "active" || p.Generation != n.Generation || p.RepositoryID != grant.RepositoryID {
		return github.ProjectNotificationTarget{}, false
	}
	target := github.ProjectNotificationTarget{InstallationID: grant.InstallationID, RepositoryID: grant.RepositoryID}
	if n.PhaseIssue != nil {
		target.IssueID, target.Number = n.PhaseIssue.ID, n.PhaseIssue.Number
		return target, true
	}
	if p.RFC != nil && p.RFC.InstallationID != grant.InstallationID {
		return github.ProjectNotificationTarget{}, false
	}
	for i := range p.Goals {
		goal := &p.Goals[i]
		current := p.RFC == nil || (goal.OperationID == p.RFC.SourceOperation && goal.Issue.SnapshotSHA256 == p.RFC.SourceSHA)
		if current && goal.Issue.ID == n.SourceIssueID && goal.Issue.RepositoryID == p.RepositoryID {
			target.IssueID, target.Number = goal.Issue.ID, goal.Issue.Number
			return target, true
		}
	}
	return github.ProjectNotificationTarget{}, false
}
