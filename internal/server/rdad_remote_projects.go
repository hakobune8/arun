// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	arungh "github.com/hakobune8/arun/internal/github"
	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/admission"
)

type remoteRequest struct {
	RepositoryID          int64  `json:"repositoryId,omitempty"`
	ProjectID             string `json:"projectId,omitempty"`
	Generation            *int64 `json:"generation"`
	OperationID           string `json:"operationId"`
	LegacyProjectID       string `json:"legacyProjectId,omitempty"`
	Name                  string `json:"name,omitempty"`
	InitialIssueOperation string `json:"initialIssueOperation,omitempty"`
}

type remoteResult struct {
	ID         string `json:"id"`
	Generation int64  `json:"generation"`
	State      string `json:"state"`
}

type remoteCandidate struct {
	RepositoryID   int64  `json:"repositoryId"`
	FullName       string `json:"fullName"`
	CanCreate      bool   `json:"canCreate"`
	CanLink        bool   `json:"canLink"`
	IntakeRequired bool   `json:"intakeRequired,omitempty"`
}

type remoteGoalView struct {
	OperationID string              `json:"operationId"`
	Issue       arungh.ProjectIssue `json:"issue"`
}

type remotePendingView struct {
	OperationID string `json:"operationId"`
	Title       string `json:"title"`
}

type remoteProjectView struct {
	ID               string               `json:"id"`
	Generation       int64                `json:"generation"`
	State            string               `json:"state"`
	Name             string               `json:"name"`
	FullName         string               `json:"fullName"`
	RepositoryID     int64                `json:"repositoryId"`
	LegacyProjectID  string               `json:"legacyProjectId,omitempty"`
	Goals            []remoteGoalView     `json:"goals"`
	Pending          *remotePendingView   `json:"pending,omitempty"`
	HoldReason       string               `json:"holdReason,omitempty"`
	RFC              *remoteRFCView       `json:"rfc,omitempty"`
	Notification     *notificationStatus  `json:"notification,omitempty"`
	Planning         *initialPlanningView `json:"planning,omitempty"`
	PlanningReviewer bool                 `json:"planningReviewer,omitempty"`
	IntakeRequired   bool                 `json:"intakeRequired,omitempty"`
}

func remoteView(p *remoteProject, canReadIssues bool) remoteProjectView {
	v := remoteProjectView{ID: p.ID, Name: p.Name, State: p.State, FullName: p.FullName, RepositoryID: p.RepositoryID, Generation: p.Generation, LegacyProjectID: p.LegacyProjectID, Goals: []remoteGoalView{}}
	// The authenticated installation and the local grant must both still permit
	// reading this repository before its private Issue snapshots are disclosed.
	if !canReadIssues {
		if p.Pending != nil {
			v.Pending = &remotePendingView{OperationID: p.Pending.OperationID}
		}
		return v
	}
	if p.Planning != nil && p.Planning.Start != nil && p.Planning.Start.StartedAt == nil {
		v.LegacyProjectID = ""
	}
	v.RFC = p.rfcView()
	for i := range p.Goals {
		g := &p.Goals[i]
		v.Goals = append(v.Goals, remoteGoalView{g.OperationID, g.Issue})
	}
	if p.Pending != nil {
		v.Pending = &remotePendingView{p.Pending.OperationID, p.Pending.Title}
	}
	return v
}

func (s *Server) legacyPhase(id, actor string) (*Server, *rdadConfig, error) {
	cat, err := s.currentRemoteCatalog()
	if err != nil {
		return nil, nil, err
	}
	i := slices.IndexFunc(cat.Projects, func(p projectSpec) bool { return p.ID == id })
	if i < 0 {
		return nil, nil, os.ErrNotExist
	}
	b, err := cat.registered(&cat.Projects[i])
	if err != nil {
		return nil, nil, err
	}
	phase := s.phaseServer(b)
	cfg, err := phase.readPhaseConfig()
	if err != nil {
		return nil, nil, err
	}
	if !strings.EqualFold(cfg.Plan.Owner, actor) {
		return nil, nil, rdad.ErrForbidden
	}
	return phase, &cfg, nil
}

func (s *Server) remoteHoldReason(p *remoteProject, actor string) string {
	if p.Planning != nil && p.Planning.Start != nil && p.Planning.Start.StartedAt == nil {
		return "実装開始の結果を照合しています。"
	}
	if p.Pending != nil {
		return "Issue 作成の結果を確認中です。所管者が起票結果を照合してください。"
	}
	if reason := p.rfcHoldReason(); reason != "" {
		return reason
	}
	if p.LegacyProjectID == "" {
		return ""
	}
	phase, cfg, err := s.legacyPhase(p.LegacyProjectID, actor)
	if err != nil {
		return "所管者が元のプロジェクトの権限と保存先を確認してください。"
	}
	c, err := phase.rdadController(*cfg)
	if err != nil {
		return "所管者が元のプロジェクトの状態と予算を確認してください。"
	}
	state, err := c.Snapshot()
	if errors.Is(err, rdad.ErrNotStarted) {
		return ""
	}
	if err != nil {
		return "所管者が元のプロジェクトの状態と予算を確認してください。"
	}
	return remotePhaseHold(&cfg.Plan, state)
}

func remotePhaseHold(plan *rdad.Plan, state *rdad.State) string {
	for i := range plan.Packages {
		wp := plan.Packages[i].ID
		w := state.Work[wp]
		if w == nil {
			return wp + " の状態を確認できません。所管者が保存先を確認してください。"
		}
		if recovery := w.RecoveryRequest; recovery.Pending() || recovery.PreparationPending() || (recovery != nil && w.State != "accepted" && recovery.Status == "proposal" && recovery.Review == nil) {
			return wp + " の再開依頼または変更案が確認待ちです。所管者が内容と結果を確認してください。"
		}
		for j := range w.Attempts {
			a := &w.Attempts[j]
			if a.Spent == nil || !a.Terminated {
				return wp + " の実行結果または予算が未照合です。所管者が終了と精算を確認してください。"
			}
		}
		for _, pub := range w.Publications {
			if pub == nil || pub.Status != "published" {
				return wp + " の公開結果を照合してから、所管者が解除してください。"
			}
		}
		switch w.State {
		case "accepted", "canceled":
		case "verified":
			if !rdad.HumanGateRequired(plan, wp) {
				continue
			}
			return wp + " の成果物について、所管者が判断を記録してください。"
		case "awaiting_acceptance":
			return wp + " の成果物について、所管者が判断を記録してください。"
		case "rejected":
			return wp + " の成果物は却下済みです。所管者が元のプロジェクトで却下理由を確認し、計画の見直しを判断してください。"
		case "awaiting_proposal":
			if !plan.Revoked && time.Now().Before(plan.Expires) {
				return wp + " は変更案を準備中です。ARUN の作業が終わってから解除してください。"
			}
			fallthrough
		case "blocked", "failed", "changes_requested", "indeterminate":
			if plan.Revoked || !time.Now().Before(plan.Expires) {
				return wp + " は停止中です。所管者が元のプロジェクトの計画と権限の有効期限を確認してください。"
			}
			return wp + " は停止中です。所管者はプロジェクトで停止理由を確認し、必要に応じて再開を依頼してください。"
		default:
			return wp + " の作業が残っています。所管者が元のプロジェクトで担当と進捗を確認してください。"
		}
	}
	return ""
}

func remoteFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errUnsupportedNativeTarget):
		rdadFailure(w, 409, "Native の対象 OS は Linux のみです。承認した実行条件を確認してください。")
	case errors.Is(err, errRemoteRecordFull):
		rdadFailure(w, http.StatusInsufficientStorage, remoteCapacityMessage)
	case errors.Is(err, rdad.ErrForbidden), errors.Is(err, arungh.ErrProjectGitHubDenied):
		rdadFailure(w, 403, "このリポジトリを操作する権限を確認できません。所管者が登録権限と Git ホストの設定を確認してください。")
	case errors.Is(err, os.ErrNotExist), errors.Is(err, arungh.ErrProjectGitHubTarget):
		rdadFailure(w, 404, "対象のプロジェクトまたはリポジトリを確認できません。プロジェクト一覧を更新してください。")
	case errors.Is(err, rdad.ErrConflict):
		rdadFailure(w, 409, "登録状態または操作の対象が変わりました。プロジェクト一覧を更新してください。")
	case errors.Is(err, rdad.ErrInvalid):
		rdadFailure(w, 400, "プロジェクト、世代、操作 ID を確認してください。")
	default:
		rdadFailure(w, 503, "プロジェクト台帳または Git ホストとの接続を確認できません。所管者が接続状態を確認してください。")
	}
}

func (s *Server) handleRemoteProjects(w http.ResponseWriter, r *http.Request, user *authUser, path string) {
	if path == "" {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			rdadFailure(w, 405, "method not allowed")
			return
		}
		s.listRemoteProjects(w, r, user)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		rdadFailure(w, 405, "method not allowed")
		return
	}
	if !rdadSameOrigin(r) || !time.Now().Before(user.ExpiresAt) {
		remoteFailure(w, rdad.ErrForbidden)
		return
	}
	if id, ok := strings.CutSuffix(strings.TrimPrefix(path, "/"), "/rfc/decide"); ok {
		s.handleRemoteRFCDecision(w, r, user, id)
		return
	}
	if id, ok := strings.CutSuffix(strings.TrimPrefix(path, "/"), "/rfc/stop"); ok {
		s.handleRemoteRFCStop(w, r, user, id)
		return
	}
	if id, ok := strings.CutSuffix(strings.TrimPrefix(path, "/"), "/rfc/restart"); ok {
		s.handleRemoteRFCRestart(w, r, user, id)
		return
	}
	if id, ok := strings.CutSuffix(strings.TrimPrefix(path, "/"), "/rfc/index/rebuild"); ok {
		s.handleRFCIndexRebuild(w, r, user, id)
		return
	}
	if id, action, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/rfc/originals/"); ok {
		s.handleRFCOriginal(w, r, user, id, action)
		return
	}
	if id, action, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/rfc/presets/"); ok {
		s.handleRFCPreset(w, r, user, id, action)
		return
	}
	if id, action, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/rfc/bundles/"); ok {
		s.handleRFCBundle(w, r, user, id, action)
		return
	}
	if id, op, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/planning/"); ok {
		if op == "contract" || op == "plan" || op == "start" {
			s.handleInitialPlanning(w, r, user, id, op)
			return
		}
		remoteFailure(w, os.ErrNotExist)
		return
	}
	if id, op, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/issues/"); ok {
		s.handleRemoteIssue(w, r, user, id, op)
		return
	}
	if path != "/link" && path != "/unlink" {
		remoteFailure(w, os.ErrNotExist)
		return
	}
	var in remoteRequest
	if rdadJSON(r, w, &in) != nil || in.Generation == nil || *in.Generation < 0 || !remoteOperationID.MatchString(in.OperationID) {
		remoteFailure(w, rdad.ErrInvalid)
		return
	}
	var result *remoteResult
	var err error
	if path == "/link" {
		in.Name = strings.TrimSpace(in.Name)
		if !validRemoteDisplayName(in.Name) || (in.LegacyProjectID != "" && in.Name != "") {
			remoteFailure(w, rdad.ErrInvalid)
			return
		}
		if in.RepositoryID <= 0 || in.ProjectID != "" || in.LegacyProjectID != "" && !projectIDPattern.MatchString(in.LegacyProjectID) ||
			in.InitialIssueOperation != "" && (in.LegacyProjectID != "" || !remoteOperationID.MatchString(in.InitialIssueOperation)) {
			remoteFailure(w, rdad.ErrInvalid)
			return
		}
		result, err = s.linkRemote(r, user, &in)
	} else {
		if in.RepositoryID != 0 || in.LegacyProjectID != "" || in.Name != "" || in.InitialIssueOperation != "" {
			remoteFailure(w, rdad.ErrInvalid)
			return
		}
		result, err = s.unlinkRemote(r, user, &in)
	}
	if err != nil {
		var hold *unlinkHold
		if errors.As(err, &hold) {
			rdadFailure(w, 409, hold.reason)
		} else {
			remoteFailure(w, err)
		}
		return
	}
	_ = json.NewEncoder(w).Encode(result)
}

func (s *Server) listRemoteProjects(w http.ResponseWriter, r *http.Request, user *authUser) {
	list := struct {
		Repositories           []remoteCandidate   `json:"repositories"`
		Projects               []remoteProjectView `json:"projects"`
		PlanningRefreshAfterMS int64               `json:"planningRefreshAfterMs,omitempty"`
	}{Repositories: []remoteCandidate{}, Projects: []remoteProjectView{}}
	var planningRefresh time.Time
	type pendingRFCReview struct {
		position int
		id       admission.Identity
		rfc      *remoteRFC
		owner    bool
	}
	var reviews []pendingRFCReview
	cat, err := s.currentRemoteCatalog()
	if err != nil {
		remoteFailure(w, err)
		return
	}
	for i := range cat.RemoteRepositories {
		g := &cat.RemoteRepositories[i]
		_, grantErr := cat.remoteGrant(user.Login, g.RepositoryID)
		canOperate := grantErr == nil
		if !canOperate && (g.Planning == nil || !g.Planning.viewer(user, time.Now().UTC())) {
			continue
		}
		repo, getErr := s.repositoryForActor(r.Context(), g, canOperate && g.AllowCreate, user.Login, user.GitHubID)
		live := getErr == nil && repo.ID == g.RepositoryID && githubRepoPathPattern.MatchString(repo.FullName)
		if s.isGitea() && !live {
			continue
		}
		rec, err := s.readRemoteRecord(g.RepositoryID)
		if errors.Is(err, rdad.ErrPending) {
			continue
		} // Do not offer relinking a held repository.
		registered := err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			remoteFailure(w, err)
			return
		}
		active := false
		if registered {
			for i := range rec.Generations {
				p := &rec.Generations[i]
				identityOK := s.notificationIdentityAllowed(p, g, user)
				if p.RFC != nil && p.RFC.SourceActorID != 0 && strings.EqualFold(p.LinkedBy, user.Login) {
					identityOK = identityOK && p.RFC.SourceActorID == user.GitHubID
				}
				view := remoteView(p, live && identityOK && canOperate)
				if live && identityOK && p.State == "active" {
					view.Notification = s.visibleProjectNotification(p, user.Login)
					view.Planning = s.planningView(p, g, user, time.Now().UTC())
					if view.Planning != nil {
						next := view.Planning.nextRefresh
						if !next.IsZero() && (planningRefresh.IsZero() || next.Before(planningRefresh)) {
							planningRefresh = next
						}
					}
				}
				if !canOperate && view.Planning == nil {
					continue
				}
				view.PlanningReviewer = !canOperate
				if view.RFC != nil {
					owner := p.State == "active" && p.RFC.InstallationID == g.InstallationID && strings.EqualFold(p.LinkedBy, user.Login)
					view.IntakeRequired = owner && live && identityOK && g.RFCPreparation != nil && g.RFCPreparation.Context != nil
					if (view.RFC.Draft != nil || view.RFC.State == "ready") && s.requiresRFCReview(p.RFC) {
						reviews = append(reviews, pendingRFCReview{position: len(list.Projects), rfc: p.RFC,
							id:    admission.Identity{Project: p.ID, Generation: p.Generation},
							owner: owner && live && identityOK && canOperate && (g.Planning == nil || initialSameIdentity(g.Planning.Owner, user.GitHubID, user.Login))})
					}
					deadline := p.RFC.Expires
					if g.RFCPreparation != nil {
						deadline = minTime(deadline, g.RFCPreparation.Expires)
					}
					view.RFC.DecisionDeadline = &deadline
					_, decisionHold := s.rfcGrant(p)
					view.RFC.CanDecide = owner && view.RFC.State == "ready" && decisionHold == ""
					view.RFC.CanStop = owner && (view.RFC.State == "queued" || view.RFC.State == "running")
					preparation := g.RFCPreparation
					if preparation != nil {
						directory := preparation.ModelBudgetDirectory
						configured := s.rfcInspect == nil || (directory != "" &&
							(p.RFC.ModelBudgetDirectory == "" || p.RFC.ModelBudgetDirectory == directory))
						view.RFC.CanRestart = owner && live && s.rfcRunner != nil && configured &&
							time.Now().Before(preparation.Expires) && preparation.Units > p.RFC.TotalUsedUnits &&
							p.RFC.ReservedUnits == 0 && (view.RFC.State == "stopped" || view.RFC.State == "canceled" || view.RFC.State == "returned")
					}
				}
				if p.State == "active" {
					active = true
					if live {
						view.FullName = repo.FullName
						if !p.CustomName {
							view.Name = repo.FullName
						}
					}
					if canOperate {
						view.HoldReason = s.remoteHoldReason(p, user.Login)
					}
				}
				list.Projects = append(list.Projects, view)
			}
		}
		if live {
			list.Repositories = append(list.Repositories, remoteCandidate{g.RepositoryID, repo.FullName, canOperate && g.AllowCreate && repo.CanCreate, canOperate && !active, g.RFCPreparation != nil && g.RFCPreparation.Context != nil})
		}
	}
	// Permissions can change while GitHub responds to a multi-repository list.
	final, err := s.currentRemoteCatalog()
	if err != nil || !time.Now().Before(user.ExpiresAt) || !slices.Equal(cat.Registrars, final.Registrars) || !reflect.DeepEqual(cat.RemoteRepositories, final.RemoteRepositories) {
		remoteFailure(w, rdad.ErrForbidden)
		return
	}
	// Read permissions cover the original versions actually used by the draft.
	// Project listing can spend time waiting on another repository's GitHub
	// metadata, so project them after the outbound checks are complete.
	for _, review := range reviews {
		view := list.Projects[review.position].RFC
		if review.owner {
			view.Provenance, _ = s.reviewRFC(review.rfc, user.Login, review.id)
		}
		if view.Provenance != nil {
			view.Accounting = review.rfc.accountingStatus(r.Context())
		} else {
			view.Draft, view.DraftRestricted, view.CanDecide = nil, true, false
			if view.Decision != nil {
				decision := *view.Decision
				decision.Reason = ""
				view.Decision = &decision
			}
		}
	}
	if !planningRefresh.IsZero() {
		// Later repositories may have taken the list past an earlier deadline.
		// Use the server's clock and refresh immediately in that case.
		remaining := max(time.Nanosecond, time.Until(planningRefresh))
		list.PlanningRefreshAfterMS = (remaining - time.Nanosecond).Milliseconds() + 1
	}
	_ = json.NewEncoder(w).Encode(&list)
}

// An empty display name follows the repository's current name.
func validRemoteDisplayName(name string) bool {
	return utf8.RuneCountInString(name) <= 80 && strings.IndexFunc(name, unicode.IsControl) == -1
}

// Replay is bound to the actor, repository, operation, generation, display name
// and explicit Beta project choice, including after a generation has been closed.
func remoteReplay(rec *remoteRecord, in *remoteRequest, actor string, link bool) (*remoteResult, error) {
	for i := range rec.Generations {
		p := &rec.Generations[i]
		if p.LinkOperation == in.OperationID {
			name := ""
			if p.CustomName {
				name = p.Name
			}
			if link && strings.EqualFold(p.LinkedBy, actor) && p.Generation-1 == *in.Generation &&
				p.LegacyProjectID == in.LegacyProjectID && name == in.Name && p.originalIssueOperation() == in.InitialIssueOperation {
				return &remoteResult{p.ID, p.Generation, "active"}, nil
			}
			return nil, rdad.ErrConflict
		}
		if p.UnlinkOperation == in.OperationID {
			if !link && strings.EqualFold(p.UnlinkedBy, actor) && p.Generation == *in.Generation {
				return &remoteResult{p.ID, p.Generation, "unlinked"}, nil
			}
			return nil, rdad.ErrConflict
		}
	}
	return nil, nil
}

func (s *Server) linkRemote(r *http.Request, user *authUser, in *remoteRequest) (*remoteResult, error) {
	cat, err := s.currentRemoteCatalog()
	if err != nil {
		return nil, err
	}
	g, err := cat.remoteGrant(user.Login, in.RepositoryID)
	if err != nil {
		return nil, err
	}
	repo, err := s.repositoryForActor(r.Context(), g, false, user.Login, user.GitHubID)
	if err != nil {
		return nil, err
	}
	if repo.ID != g.RepositoryID || !githubRepoPathPattern.MatchString(repo.FullName) {
		return nil, arungh.ErrProjectGitHubTarget
	}
	if in.LegacyProjectID != "" {
		fence := s.legacyFence(in.LegacyProjectID)
		fence.Lock()
		defer fence.Unlock()
	}
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	if !time.Now().Before(user.ExpiresAt) {
		return nil, rdad.ErrForbidden
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	cat, err = s.currentRemoteCatalog()
	if err != nil {
		return nil, err
	}
	current, err := cat.remoteGrant(user.Login, in.RepositoryID)
	if err != nil || !sameRemoteTarget(current, g) {
		return nil, rdad.ErrForbidden
	}
	rec, err := s.readRemoteRecord(repo.ID)
	if errors.Is(err, os.ErrNotExist) {
		rec = &remoteRecord{Version: 1}
	} else if err != nil {
		return nil, err
	}
	if err := s.rejectRetargetedOperation(in.RepositoryID, in.OperationID); err != nil {
		return nil, err
	}
	if result, err := remoteReplay(rec, in, user.Login, true); result != nil || err != nil {
		return result, err
	}
	if int64(len(rec.Generations)) != *in.Generation || len(rec.Generations) > 0 && rec.Generations[len(rec.Generations)-1].State == "active" {
		return nil, rdad.ErrConflict
	}
	if in.LegacyProjectID != "" {
		if spec := cat.phaseSpec(in.LegacyProjectID); spec == nil || spec.PlanningOnly || current.Planning != nil {
			return nil, rdad.ErrForbidden
		}
		if _, _, err := s.legacyPhase(in.LegacyProjectID, user.Login); err != nil {
			return nil, err
		}
		_, mapped, err := s.legacyMapping(in.LegacyProjectID)
		if err != nil {
			return nil, err
		}
		if mapped {
			return nil, rdad.ErrConflict
		}
	}
	name := in.Name
	if name == "" {
		name = repo.FullName
	}
	p := remoteProject{ID: s.remoteID(repo.ID), Host: s.remoteHost(), RepositoryID: repo.ID, Name: name, CustomName: in.Name != "", FullName: repo.FullName, State: "active", Generation: *in.Generation + 1, LinkedBy: user.Login, LinkOperation: in.OperationID, LegacyProjectID: in.LegacyProjectID, Goals: []remoteGoal{}}
	if s.isGitea() {
		p.LinkedByID = user.GitHubID
	}
	if in.InitialIssueOperation != "" {
		p.RFC = &remoteRFC{OriginalOperation: in.InitialIssueOperation, SourceOperation: in.InitialIssueOperation,
			Expires: user.ExpiresAt, InstallationID: current.InstallationID}
	}
	rec.Generations = append(rec.Generations, p)
	if s.control != nil && p.Generation == 1 {
		if in.LegacyProjectID != "" {
			return nil, rdad.ErrConflict
		}
		data, e := json.Marshal(rec)
		if e != nil {
			return nil, e
		}
		if e := p.checkRecordSize(len(data)); e != nil {
			return nil, e
		}
		err = s.control.LinkRegistry(r.Context(), p.ID, repo.ID, current.InstallationID, data, user.ExpiresAt)
	} else {
		err = s.writeRemoteRecord(repo.ID, rec)
	}
	if err != nil {
		return nil, err
	}
	return &remoteResult{p.ID, p.Generation, p.State}, nil
}

type unlinkHold struct{ reason string }

func (e *unlinkHold) Error() string { return e.reason }

func (s *Server) unlinkRemote(r *http.Request, user *authUser, in *remoteRequest) (*remoteResult, error) {
	repoID, err := s.remoteRepoID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	cat, err := s.currentRemoteCatalog()
	if err != nil {
		return nil, err
	}
	if s.isGitea() {
		grant, err := cat.remoteGrant(user.Login, repoID)
		if err != nil {
			return nil, err
		}
		if _, _, err = s.giteaRepo(r.Context(), grant, user.Login, user.GitHubID); err != nil {
			return nil, err
		}
	}
	if _, err := cat.remoteGrant(user.Login, repoID); err != nil {
		return nil, err
	}
	rec, err := s.readRemoteRecord(repoID)
	if err != nil {
		return nil, err
	}
	if *in.Generation < 1 || *in.Generation > int64(len(rec.Generations)) {
		return nil, rdad.ErrConflict
	}
	if legacy := rec.Generations[*in.Generation-1].LegacyProjectID; legacy != "" {
		fence := s.legacyFence(legacy)
		fence.Lock()
		defer fence.Unlock()
	}
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	if !time.Now().Before(user.ExpiresAt) {
		return nil, rdad.ErrForbidden
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	cat, err = s.currentRemoteCatalog()
	if err != nil {
		return nil, err
	}
	if _, err := cat.remoteGrant(user.Login, repoID); err != nil {
		return nil, err
	}
	rec, err = s.readRemoteRecord(repoID)
	if err != nil {
		return nil, err
	}
	if err := s.rejectRetargetedOperation(repoID, in.OperationID); err != nil {
		return nil, err
	}
	if result, err := remoteReplay(rec, in, user.Login, false); result != nil || err != nil {
		return result, err
	}
	p := &rec.Generations[len(rec.Generations)-1]
	if p.State != "active" || p.Generation != *in.Generation {
		return nil, rdad.ErrConflict
	}
	if reason := s.remoteHoldReason(p, user.Login); reason != "" {
		return nil, &unlinkHold{reason}
	}
	p.State, p.UnlinkedBy, p.UnlinkOperation = "unlinked", user.Login, in.OperationID
	if err := s.writeRemoteRecord(repoID, rec); err != nil {
		return nil, err
	}
	return &remoteResult{p.ID, p.Generation, p.State}, nil
}
