// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
)

type remoteGoal struct {
	OperationID   string              `json:"operationId"`
	RequestSHA256 string              `json:"requestSha256"`
	Issue         github.ProjectIssue `json:"issue"`
}

// Persist the intent before the one outbound POST. The marker is server-generated
// and scoped by repository and App identity when looking for a lost response.
type remotePending struct {
	Gitea          *giteaIntent      `json:"gitea,omitempty"`
	Admission      *rfcIntakeBinding `json:"admission,omitempty"`
	InstallationID int64             `json:"installationId"`
	OperationID    string            `json:"operationId"`
	Title          string            `json:"title"`
	Marker         string            `json:"marker"`
	RequestSHA256  string            `json:"requestSha256"`
}

type issueInput struct {
	Generation              int64            `json:"generation"`
	OperationID             string           `json:"operationId"`
	Issue                   string           `json:"issue,omitempty"`
	Title                   string           `json:"title,omitempty"`
	Body                    string           `json:"body,omitempty"`
	PreviousSourceOperation string           `json:"previousSourceOperation,omitempty"`
	Intake                  *intakeSelection `json:"selection,omitempty"`
}

func (i *issueInput) valid(action string) bool {
	if i.Generation < 1 || !remoteOperationID.MatchString(i.OperationID) ||
		i.Intake != nil && (action == "reconcile" || !i.Intake.valid()) ||
		i.PreviousSourceOperation != "" && (!remoteOperationID.MatchString(i.PreviousSourceOperation) ||
			i.PreviousSourceOperation == i.OperationID || action == "reconcile") {
		return false
	}
	switch action {
	case "read":
		return strings.TrimSpace(i.Issue) != "" && i.Title == "" && i.Body == ""
	case "create":
		return i.Issue == "" && strings.TrimSpace(i.Title) != "" && utf8.RuneCountInString(i.Title) <= 256 && !strings.ContainsAny(i.Title, "\r\n")
	case "reconcile":
		return i.Issue == "" && i.Title == "" && i.Body == ""
	default:
		return false
	}
}

// A supplied URL is an identifier, never a request destination.
func projectIssueNumber(raw, fullName string) (int64, error) {
	value := strings.TrimSpace(raw)
	if strings.HasPrefix(value, "https://") {
		prefix := "https://github.com/" + fullName + "/issues/"
		if len(value) <= len(prefix) || !strings.EqualFold(value[:len(prefix)], prefix) {
			return 0, rdad.ErrInvalid
		}
		value = value[len(prefix):]
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != value {
		return 0, rdad.ErrInvalid
	}
	return n, nil
}

// An explicit lookup can arrive before a delayed create. A durable cancellation
// of that ID is required before telling the user it is safe to use a new one.
var errIssueNotSubmitted = errors.New("issue creation never submitted")

type issueOperation struct {
	admission                        *rfcIntakeBinding
	input                            issueInput
	action, projectID, actor, digest string
	expires                          time.Time
	githubID                         int64
}

func (op *issueOperation) current(s *Server) (*remoteProject, *remoteRepositoryGrant, error) {
	if !time.Now().Before(op.expires) {
		return nil, nil, rdad.ErrForbidden
	}
	p, grant, err := s.remoteProjectForOperation(op.actor, op.projectID, op.input.Generation)
	if err != nil {
		return nil, nil, err
	}
	if !s.notificationIdentityAllowed(p, grant, &authUser{Login: op.actor, GitHubID: op.githubID}) {
		return nil, nil, rdad.ErrForbidden
	}
	return p, grant, nil
}

func (op *issueOperation) completed(p *remoteProject) (*github.ProjectIssue, error) {
	for i := range p.Goals {
		goal := &p.Goals[i]
		if goal.OperationID == op.input.OperationID {
			if op.action != "reconcile" && goal.RequestSHA256 != op.digest {
				return nil, rdad.ErrConflict
			}
			return &goal.Issue, nil
		}
	}
	return nil, nil
}

// prepare runs under the registry lock. A returned fresh intent belongs to the
// only caller allowed to send it. A replay can only search for an existing Issue.
func (op *issueOperation) prepare(s *Server, grant *remoteRepositoryGrant, canCreate bool) (done *github.ProjectIssue, pending *remotePending, send bool, err error) {
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	p, liveGrant, err := op.current(s)
	if err != nil {
		return nil, nil, false, err
	}
	if !sameRemoteTarget(liveGrant, grant) {
		return nil, nil, false, rdad.ErrConflict
	}
	if p.RFC != nil && p.RFC.SourceOperation == op.input.OperationID && !strings.EqualFold(p.LinkedBy, op.actor) {
		return nil, nil, false, rdad.ErrForbidden
	}
	if done, err := op.completed(p); done != nil || err != nil {
		return done, nil, false, err
	}
	if p.Pending != nil && p.Pending.OperationID == op.input.OperationID {
		if p.Pending.InstallationID != grant.InstallationID || (op.action != "reconcile" && p.Pending.RequestSHA256 != op.digest) {
			return nil, nil, false, rdad.ErrConflict
		}
		return nil, p.Pending, false, nil
	}
	if slices.Contains(p.CanceledIssueOperations, op.input.OperationID) {
		if op.action == "reconcile" {
			return nil, nil, false, errIssueNotSubmitted
		}
		return nil, nil, false, rdad.ErrConflict
	}
	if op.action == "reconcile" {
		p.CanceledIssueOperations = append(p.CanceledIssueOperations, op.input.OperationID)
		if err := s.saveRemoteProject(p); err != nil {
			return nil, nil, false, err
		}
		return nil, nil, false, errIssueNotSubmitted
	}
	if p.Pending != nil && op.action == "create" {
		return nil, nil, false, rdad.ErrConflict
	}
	if op.action == "create" && (!canCreate || !liveGrant.AllowCreate) {
		return nil, nil, false, rdad.ErrForbidden
	}
	if p.RFC != nil && p.RFC.State == "" &&
		(p.RFC.SourceOperation == op.input.OperationID || op.input.PreviousSourceOperation != "") {
		preparation := liveGrant.RFCPreparation
		if preparation != nil && preparation.Context != nil && !s.rfcAdmission.servesContext(p, preparation.Context) {
			return nil, nil, false, rdad.ErrForbidden
		}
		if s.rfcAdmission.applies(p) && s.rfcAdmission.required != nil {
			if !strings.EqualFold(p.LinkedBy, op.actor) {
				return nil, nil, false, rdad.ErrForbidden
			}
			op.admission, err = s.rfcAdmission.bindIntake(p)
			if err != nil {
				return nil, nil, false, errors.Join(rdad.ErrForbidden, err)
			}
		}
	}
	// A fresh scoped intake must match the caller's selection before changing the source or saving an intent.
	if op.admission != nil || op.input.Intake != nil {
		if op.admission == nil || op.input.Intake == nil {
			return nil, nil, false, errIntakeChanged
		}
		view, err := intakeView(&op.admission.Selection)
		if err != nil || view.intakeSelection != *op.input.Intake {
			return nil, nil, false, errIntakeChanged
		}
	}
	if err := s.replaceRFCSource(p, op); err != nil {
		return nil, nil, false, err
	}
	if op.action == "read" {
		return nil, nil, false, nil
	}
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, nil, false, err
	}
	p.Pending = &remotePending{Admission: op.admission, InstallationID: grant.InstallationID, OperationID: op.input.OperationID, Title: op.input.Title, Marker: hex.EncodeToString(nonce[:]), RequestSHA256: op.digest}
	if s.isGitea() {
		bindGiteaIntent(p.Pending, grant, op)
	}
	if err := s.saveRemoteProject(p); err != nil {
		return nil, nil, false, err
	}
	return nil, p.Pending, true, nil
}

// A definitive rejection can release the intent. Transport errors and invalid
// success bodies keep the original intent and are reconciled without a POST.
func (op *issueOperation) reject(s *Server, repoID int64, pending *remotePending, reason error) error {
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	// This callback records the fate of the exact intent sent by the server,
	// even if its user's session expired while waiting for GitHub.
	record, err := s.readRemoteRecord(repoID)
	if err != nil {
		return err
	}
	p := &record.Generations[len(record.Generations)-1]
	if p.State != "active" || p.Generation != op.input.Generation || p.Pending == nil || p.Pending.Marker != pending.Marker {
		return rdad.ErrConflict
	}
	p.CanceledIssueOperations = append(p.CanceledIssueOperations, p.Pending.OperationID)
	p.Pending = nil
	if err := s.saveRemoteProject(p); err != nil {
		return err
	}
	return reason
}

func (op *issueOperation) finish(s *Server, grant *remoteRepositoryGrant, issue *github.ProjectIssue, pending *remotePending) (*github.ProjectIssue, error) {
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	p, liveGrant, err := op.current(s)
	if err != nil {
		return nil, err
	}
	if !sameRemoteTarget(liveGrant, grant) || issue.RepositoryID != p.RepositoryID || issue.ID < 1 || issue.Number < 1 || issue.URL == "" || issue.SnapshotSHA256 == "" {
		return nil, rdad.ErrConflict
	}
	if done, err := op.completed(p); done != nil || err != nil {
		return done, err
	}
	digest := op.digest
	if pending != nil {
		if p.Pending == nil || p.Pending.Marker != pending.Marker {
			return nil, rdad.ErrConflict
		}
		if err := op.sharedIssue(context.Background(), s, grant, pending, issue.SnapshotSHA256); err != nil {
			return nil, err
		}
		digest = p.Pending.RequestSHA256
		op.admission = p.Pending.Admission
		p.Pending = nil
	} else if slices.Contains(p.CanceledIssueOperations, op.input.OperationID) || (p.Pending != nil && p.Pending.OperationID == op.input.OperationID) {
		return nil, rdad.ErrConflict
	}
	p.Goals = append(p.Goals, remoteGoal{OperationID: op.input.OperationID, RequestSHA256: digest, Issue: *issue})
	if err := s.acceptRFCSource(p, op, issue); err != nil {
		return nil, err
	}
	if err := s.saveRemoteProject(p); err != nil {
		return nil, err
	}
	return issue, nil
}

func (op *issueOperation) run(ctx context.Context, s *Server) (*github.ProjectIssue, error) {
	s.remoteMu.Lock()
	_, liveGrant, err := op.current(s)
	var grant remoteRepositoryGrant
	if err == nil {
		grant = *liveGrant
	}
	s.remoteMu.Unlock()
	if err != nil {
		return nil, err
	}
	client := s.remoteGitHub()
	// Replays only need read access. Check the write scope again before the
	// first send; the GitHub client also scopes the POST's installation token.
	wantWrite := op.action == "create" && grant.AllowCreate
	repo, err := s.repositoryForActor(ctx, &grant, wantWrite, op.actor, op.githubID)
	if err != nil {
		return nil, err
	}
	if repo.ID != grant.RepositoryID {
		return nil, github.ErrProjectGitHubTarget
	}
	done, pending, send, err := op.prepare(s, &grant, wantWrite && repo.CanCreate)
	if done != nil || err != nil {
		return done, err
	}
	if s.isGitea() {
		return op.runGitea(ctx, s, &grant, pending, send)
	}
	if op.action == "read" {
		n, err := projectIssueNumber(op.input.Issue, repo.FullName)
		if err != nil {
			return nil, err
		}
		issue, err := client.ReadIssue(ctx, grant.InstallationID, grant.RepositoryID, n)
		if err != nil {
			return nil, err
		}
		if issue.Number != n {
			return nil, github.ErrProjectGitHubTarget
		}
		return op.finish(s, &grant, &issue, nil)
	}
	var issue github.ProjectIssue
	if send {
		if err := op.sharedIssue(ctx, s, &grant, pending, ""); err != nil {
			return nil, err
		}
		issue, err = client.CreateProjectIssue(ctx, grant.InstallationID, grant.RepositoryID, op.input.Title, op.input.Body, pending.Marker)
	} else {
		var found bool
		issue, found, err = client.FindProjectIssue(ctx, grant.InstallationID, grant.RepositoryID, pending.Marker)
		if err == nil && !found {
			return nil, nil
		}
	}
	if err != nil {
		if send && (errors.Is(err, github.ErrProjectIssueNotSent) || errors.Is(err, github.ErrProjectGitHubDenied) || errors.Is(err, github.ErrProjectGitHubTarget)) {
			return nil, op.reject(s, grant.RepositoryID, pending, err)
		}
		if send || errors.Is(err, github.ErrProjectIssueUncertain) {
			return nil, nil // Durable intent remains open; every subsequent attempt is a lookup.
		}
		return nil, err
	}
	return op.finish(s, &grant, &issue, pending)
}

func issueFailure(w http.ResponseWriter, err error) {
	status, msg := http.StatusServiceUnavailable, "Git ホストまたはプロジェクト台帳に接続できません。プロジェクトを開き直して状態を確認してください。"
	switch {
	case errors.Is(err, errIntakeChanged):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"code": "intake_selection_rejected", "error": "資料とモデルの選択肢を再取得し、版を確認し直してください。",
		})
		return
	case errors.Is(err, errRemoteRecordFull):
		status, msg = http.StatusInsufficientStorage, remoteCapacityMessage
	case errors.Is(err, rdad.ErrForbidden), errors.Is(err, github.ErrProjectGitHubDenied):
		status, msg = http.StatusForbidden, "このプロジェクトまたは Issue を操作する権限がありません。"
	case errors.Is(err, rdad.ErrConflict):
		status, msg = http.StatusConflict, "プロジェクトの登録世代または操作が変わりました。プロジェクトを開き直してください。"
	case errors.Is(err, rdad.ErrInvalid), errors.Is(err, github.ErrProjectGitHubTarget):
		status, msg = http.StatusBadRequest, "このプロジェクトのリポジトリにある Issue 番号または URL を確認してください。"
	case errors.Is(err, os.ErrNotExist):
		status, msg = http.StatusNotFound, "プロジェクトが見つかりません。"
	}
	rdadFailure(w, status, msg)
}

func (s *Server) handleRemoteIssue(w http.ResponseWriter, r *http.Request, user *authUser, projectID, action string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		rdadFailure(w, 405, "POST が必要です。")
		return
	}
	if user == nil || !rdadSameOrigin(r) {
		rdadFailure(w, 403, "ログインした ARUN の画面から操作してください。")
		return
	}
	var input issueInput
	if rdadJSON(r, w, &input) != nil || !input.valid(action) {
		rdadFailure(w, 400, "Issue 操作の入力を確認してください。")
		return
	}
	actor := strings.ToLower(user.Login)
	data, _ := json.Marshal(input)
	op := issueOperation{input: input, action: action, projectID: projectID, actor: actor, expires: user.ExpiresAt, githubID: user.GitHubID,
		digest: fmt.Sprintf("%x", sha256.Sum256([]byte(action+"\x00"+actor+"\x00"+string(data))))}
	issue, err := op.run(r.Context(), s)
	if errors.Is(err, errIssueNotSubmitted) {
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "not_submitted", "operationId": input.OperationID})
		return
	}
	if err != nil {
		issueFailure(w, err)
		return
	}
	if issue == nil {
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "pending", "operationId": input.OperationID})
		return
	}
	_ = json.NewEncoder(w).Encode(struct {
		OperationID string               `json:"operationId"`
		Issue       *github.ProjectIssue `json:"issue"`
	}{input.OperationID, issue})
}
