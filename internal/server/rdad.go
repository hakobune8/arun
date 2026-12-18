// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"github.com/hakobune8/arun/internal/rdad/protectedfs"

	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/codexbridge"
	"github.com/hakobune8/arun/internal/rdad/gittool"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/publish"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

// The legacy phase binding is unique across registration history. Check
// every explicit generation pin against the same active record.
func (cfg *rdadConfig) matchesNativeProject(p *remoteProject) bool {
	scope, a := cfg.Plan.ModelScope, cfg.Archive
	return p.State == "active" && (scope == nil || scope.Project == p.ID && scope.Generation == p.Generation) &&
		(a == nil || a.RepositoryID == p.RepositoryID && a.Generation == p.Generation)
}

func (s *Server) rdadController(
	cfg rdadConfig, //nolint:gocritic // The authorization callback retains this installed configuration snapshot.
) (*rdad.Controller, error) {
	if cfg.SharedNativeQueue != nil && (s.projectBinding == nil || s.projectRegistry == nil || s.projectRegistry.control == nil) {
		return nil, errors.New("shared Native queue requires the active control plane")
	}
	if err := cfg.checkVerifier(); err != nil {
		return nil, err
	}
	store := filepath.Join(cfg.Directory, "controller")
	artifacts := filepath.Join(cfg.Directory, "evidence")
	engines := filepath.Join(cfg.Directory, "native")
	for _, dir := range []string{store, artifacts, engines, filepath.Join(cfg.Directory, "proposals")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || !protectedfs.Private(dir, info) {
			return nil, errors.New("RDAD storage path is not a private directory")
		}
	}
	adapter := &native.Adapter{SourceRepo: cfg.Repository, StoreDir: engines}
	check := func(ctx context.Context, approved verify.Contract, in verify.Request) (verify.Result, error) {
		return verify.RunWithPolicy(ctx, adapter.GitDir(), artifacts, approved, in, cfg.OutputsDirectory, cfg.EvidencePolicy)
	}
	var archive *projectEvidence
	var remote *verifylink.Client
	if cfg.IndependentVerifier != nil {
		remote = &verifylink.Client{Config: *cfg.IndependentVerifier, GitDir: adapter.GitDir(), Store: filepath.Join(artifacts, "independent"), Policy: cfg.EvidencePolicy}
		check = func(ctx context.Context, contract verify.Contract, req verify.Request) (verify.Result, error) {
			result, err := remote.Run(ctx, contract, req)
			if err != nil {
				return result, fmt.Errorf("%w: %v", rdad.ErrVerifierPending, err)
			}
			return result, nil
		}
	}
	if cfg.Archive != nil {
		if s.projectBinding == nil {
			return nil, errors.New("evidence archive requires a registered project")
		}
		archive = s.projectArchive(nil, &cfg, remote)
		check = archive.run
	}
	c, err := rdad.Open(store, &cfg.Plan, adapter.Build, check)
	if err != nil {
		return nil, err
	}
	if s.projectBinding != nil {
		c.ProjectID = s.projectBinding.ID
		c.NativeProjectCurrent = func() bool {
			if s.projectRegistry == nil || s.projectRegistry.projects == nil {
				return false
			}
			project, err := s.projectRegistry.findRemoteGeneration(func(p *remoteProject) bool { return p.LegacyProjectID == c.ProjectID })
			if err != nil {
				return false
			}
			if project == nil {
				// Static 2.0 registrations reserve their identity for life.
				return !s.projectBinding.PlanningOnly && cfg.Plan.ModelScope == nil && (cfg.Archive == nil || cfg.Archive.RepositoryID == 0 && cfg.Archive.Generation == 1)
			}
			return cfg.matchesNativeProject(project)
		}
		c.RecoveryAgent = recoveryMailbox{project: c.ProjectID, grant: s.readPhaseConfig}
		c.RevisionEnvironment = s.revisionEnvironment
	}
	c.Adapters = make(map[string]rdad.ExecutionAdapter)
	// A standalone receiver cannot read a shared assignment. Leave the
	// named adapter unavailable at preflight unless the queue is installed.
	shared := s.projectRegistry != nil && s.projectRegistry.control != nil
	if cfg.NativeDirectory != "" && (!shared || cfg.SharedNativeQueue != nil) {
		c.Adapters["native"] = codexMailbox{directory: cfg.NativeDirectory, gitDir: adapter.GitDir(), engine: "native", lifecycle: cfg.WorkerLifecycle["native"], authorize: c.CheckDispatch}
	}
	if cfg.CodexDirectory != "" {
		c.Adapters["codex"] = codexMailbox{directory: cfg.CodexDirectory, gitDir: adapter.GitDir(), lifecycle: cfg.WorkerLifecycle["codex"]}
	}
	c.Publisher = &publish.Broker{CandidateGitDir: adapter.GitDir(), RemoteRoot: filepath.Join(cfg.Directory, "remotes")}
	if cfg.ProposalDirectory != "" {
		c.Proposals = &rdad.ProposalStore{Inbox: cfg.ProposalDirectory, Directory: filepath.Join(cfg.Directory, "proposals")}
	}
	c.Reconcile = func(ctx context.Context, wp string, a rdad.Attempt) (rdad.WorkerObservation, error) {
		h, err := adapter.ObserveHandle(ctx, a.ID)
		obs := rdad.WorkerObservation{ExecutionID: a.ID, Generation: a.Generation}
		if err != nil {
			return obs, err
		}
		if !h.Started && !h.Terminal {
			return obs, rdad.ErrWorkerAbsent
		}
		obs.Terminal, obs.CandidateSHA = h.Terminal, h.CandidateSHA
		if h.Terminal && h.KnownUsage {
			units := a.Reserved
			revision := a.Revision
			if revision == 0 {
				revision = a.Number
			}
			for i := range cfg.Plan.Packages {
				pkg := &cfg.Plan.Packages[i]
				if pkg.ID == wp && revision >= 1 && revision <= len(pkg.Attempts) && pkg.Attempts[revision-1].Meter == "files" {
					units = h.ChangedFiles
				}
			}
			if h.CandidateSHA == "" {
				units = h.ChangedFiles
			}
			obs.Units = &units
		}
		return obs, nil
	}
	c.WakeEvidence = func(contract verify.Contract, req verify.Request) (string, error) {
		return verify.OutputReceiptDigest(cfg.OutputsDirectory, contract, req)
	}
	c.ReadVerification = func(ctx context.Context, contract verify.Contract, req verify.Request) (verify.Result, error) {
		return verify.ReadReceipt(ctx, artifacts, contract, req)
	}
	c.CheckEvidence = func(ctx context.Context, contract verify.Contract, in verify.Request, id string) error {
		return verify.CheckEvidence(ctx, artifacts, contract, in, id)
	}
	if remote != nil {
		c.IndependentVerifierKey = remote.Config.PublicKey
		c.IndependentVerifierOS = remote.Config.TargetOS
		c.CheckEvidence = remote.Check
		c.ReadVerification = remote.Read
	}
	if archive != nil {
		archive.controller = c
		c.EvidenceGeneration = cfg.Archive.Generation
		c.CheckEvidence = archive.check
		c.ReadVerification = func(ctx context.Context, contract verify.Contract, req verify.Request) (verify.Result, error) {
			return archive.verify(ctx, contract, req, remote.Read)
		}
	}
	c.CurrentPlan = func() (rdad.Plan, error) {
		current, err := s.readPhaseConfig()
		if err != nil {
			return rdad.Plan{}, err
		}
		if !reflect.DeepEqual(current.SharedNativeQueue, cfg.SharedNativeQueue) || !reflect.DeepEqual(current.Archive, cfg.Archive) || !reflect.DeepEqual(current.WorkerLifecycle, cfg.WorkerLifecycle) || !reflect.DeepEqual(current.IndependentVerifier, cfg.IndependentVerifier) || current.NativeDirectory != cfg.NativeDirectory || current.CodexDirectory != cfg.CodexDirectory || current.StartKey != cfg.StartKey || current.Directory != cfg.Directory || current.Repository != cfg.Repository || current.OutputsDirectory != cfg.OutputsDirectory || current.ProposalDirectory != cfg.ProposalDirectory || current.EvidencePolicy != cfg.EvidencePolicy {
			return rdad.Plan{}, errors.New("RDAD installation changed during operation")
		}
		return current.Plan, nil
	}
	if shared {
		w := s.projectRegistry.control
		regs, err := w.Registrations(context.Background())
		if err != nil {
			return nil, err
		}
		var registration *rdad.Registration
		for id := range regs {
			r := regs[id]
			if r.ControllerID() == c.ProjectID {
				if registration != nil {
					return nil, rdad.ErrConflict
				}
				registration = &r
			}
		}
		if err := c.BindRegistration(w, registration); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// The operator owns this exchange. The local broker consumes immutable jobs,
// stages candidate commits in the protected Git store, and atomically publishes
// a receipt under results/. Execution workers do not write these records.
type codexMailbox struct {
	directory, gitDir, engine string
	lifecycle                 *codexbridge.LifecycleTool
	authorize                 func(context.Context, rdad.Dispatch) error
}

func (m codexMailbox) RequiresTerminalBeforeReassign() bool { return m.lifecycle != nil }

// The terminal marker is published before updating the phase. This also closes
// the dispatch window if the controller stops between those two writes.
func (m codexMailbox) CheckProcessFence(id string) error {
	if m.lifecycle == nil {
		return nil
	}
	_, err := os.Lstat(filepath.Join(m.directory, "broker", id, "process-end.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		return errors.New("registered process already ended")
	}
	return err
}

func (m codexMailbox) engineName() string {
	if m.engine == "" {
		return "codex"
	}
	return m.engine
}

type codexRegistration struct {
	Worker       string    `json:"worker"`
	BinarySHA256 string    `json:"binarySHA256,omitempty"`
	Engine       string    `json:"engine"`
	Protocol     int       `json:"protocol"`
	OS           string    `json:"os"`
	Capabilities []string  `json:"capabilities"`
	Expires      time.Time `json:"expires"`
}

func (m codexMailbox) path(subdir, name string) (string, error) {
	dir := m.directory
	if subdir != "" {
		dir = filepath.Join(dir, subdir)
	}
	for _, p := range []string{m.directory, dir} {
		info, err := os.Lstat(p)
		if err != nil || !info.IsDir() || !protectedfs.Private(p, info) {
			return "", errors.New("registered exchange directory unavailable or not private")
		}
	}
	if filepath.Base(name) != name || name == "." || name == ".." {
		return "", errors.New("invalid worker record name")
	}
	return filepath.Join(dir, name), nil
}

func isWorkerDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && hex.EncodeToString(b) == s
}

func readWorkerRecord(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !protectedfs.WriteProtected(path, info) || info.Size() > limit {
		return nil, errors.New("invalid worker record")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("worker record changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("worker record exceeds limit")
	}
	return data, err
}

func (m codexMailbox) Check(
	wp rdad.Package, //nolint:gocritic // ExecutionAdapter passes this snapshot by value.
	contract verify.Contract,
) error {
	if slices.Contains(wp.Capabilities, codexbridge.UpstreamMeter) && !slices.Contains(wp.Capabilities, "meter:tokens") {
		return errors.New("upstream Codex worker requires a token reservation")
	}
	path, err := m.path("", "worker.json")
	if err != nil {
		return err
	}
	data, err := readWorkerRecord(path, 64<<10)
	if err != nil {
		return errors.New("registered worker registration unavailable")
	}
	var r codexRegistration
	if json.Unmarshal(data, &r) != nil || r.Protocol != 1 || r.Engine != m.engineName() || r.Worker == "" || !time.Now().Before(r.Expires) {
		return errors.New("registered worker registration invalid or expired")
	}
	if m.engineName() == "native" {
		if !isWorkerDigest(r.BinarySHA256) || !slices.Contains(wp.Capabilities, "binary:"+r.BinarySHA256) || slices.Contains(wp.Capabilities, "meter:tokens") {
			return errors.New("invalid Native worker binary pin or meter")
		}
	}
	if r.OS != contract.TargetOS {
		return errors.New("registered worker OS differs from required OS")
	}
	if !slices.Contains(wp.Capabilities, "worker:"+r.Worker) {
		return errors.New("registered worker identity differs from grant")
	}
	if !slices.Contains(r.Capabilities, "isolated") {
		return errors.New("registered worker isolation unavailable")
	}
	for _, cap := range wp.Capabilities {
		switch {
		case m.engineName() == "native" && cap == "binary:"+r.BinarySHA256:
		case cap == "engine:"+m.engineName(), cap == "worker:"+r.Worker, cap == "os:"+r.OS, strings.HasPrefix(cap, "verifier:"):
		case strings.HasPrefix(cap, "binary:"), strings.HasPrefix(cap, "worker:"), strings.HasPrefix(cap, "os:"), !slices.Contains(r.Capabilities, cap):
			return fmt.Errorf("registered worker lacks %s", cap)
		}
	}
	for _, dir := range []string{"jobs", "results"} {
		if _, err := m.path(dir, "check"); err != nil {
			return err
		}
	}
	return nil
}

// Publish the complete envelope once. A concurrent replay may observe the
// same bytes, but can never replace a job already visible to the broker.
func (m codexMailbox) Start(
	ctx context.Context,
	job rdad.Dispatch, //nolint:gocritic // ExecutionAdapter passes this snapshot by value.
) error {
	if job.Engine != m.engineName() {
		return errors.New("worker exchange engine differs from job")
	}
	dest, err := m.path("jobs", job.Request.ExecutionID+".json")
	if err != nil {
		return err
	}
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	return publishWorkerJob(ctx, dest, data, func() error {
		if m.authorize != nil {
			if err := m.authorize(ctx, job); err != nil {
				return err
			}
		}
		if err := m.Check(rdad.Package{Capabilities: job.Capabilities}, verify.Contract{TargetOS: job.TargetOS}); err != nil {
			return err
		}
		if !time.Now().Before(job.Expires) {
			return errors.New("registered dispatch grant expired")
		}
		return nil
	})
}

func publishWorkerJob(ctx context.Context, dest string, data []byte, validate func() error) error {
	if len(data) > maxDispatchBytes {
		return errors.New("registered dispatch exceeds limit")
	}
	checkExisting := func() error {
		saved, err := readWorkerRecord(dest, maxDispatchBytes)
		if err != nil {
			return err
		}
		if !bytes.Equal(data, saved) {
			return errors.New("registered execution ID already binds another input")
		}
		return nil
	}
	if err := checkExisting(); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(dest)
	tmp, err := os.CreateTemp(dir, ".job-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	err = errors.Join(err, tmp.Close())
	if err != nil {
		return err
	}
	if err := validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err = protectedfs.Publish(tmp.Name(), dest); errors.Is(err, os.ErrExist) {
		return checkExisting()
	}
	return err
}

const maxDispatchBytes = 16 << 20

// The receipt identifies an object, but only the protected repository can
// establish its parent and the paths modified by the worker.
func (m codexMailbox) checkCandidate(ctx context.Context, req native.Request, candidate string, boundRef bool) (int64, error) {
	if len(candidate) != 40 {
		return 0, errors.New("invalid registered candidate SHA")
	}
	if _, err := hex.DecodeString(candidate); err != nil {
		return 0, errors.New("invalid registered candidate SHA")
	}
	git := func(limit int, args ...string) ([]byte, error) {
		// #nosec G204 -- Git operations are fixed here; object IDs are checked and worker paths come from the owner grant.
		cmd := exec.CommandContext(ctx, gittool.CommandName(), append([]string{"--no-replace-objects", "--git-dir", m.gitDir}, args...)...)
		cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1"}
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		buf, readErr := io.ReadAll(io.LimitReader(out, int64(limit)+1))
		out.Close()
		if err := errors.Join(readErr, cmd.Wait()); err != nil {
			return nil, err
		}
		if len(buf) > limit {
			return nil, errors.New("registered candidate exceeds its approved scope")
		}
		return buf, nil
	}
	if boundRef {
		ref, err := git(41, "rev-parse", "--verify", "refs/arun/"+m.engineName()+"/"+req.ExecutionID)
		if err != nil || string(ref) != candidate+"\n" {
			return 0, errors.New("registered candidate differs from the recorded execution ref")
		}
	}
	parents, err := git(82, "rev-list", "--parents", "-1", candidate, "--")
	if err != nil || string(parents) != candidate+" "+req.BaseSHA+"\n" {
		return 0, errors.New("registered candidate is not a direct child of the assigned base")
	}
	allowed := map[string]bool{}
	limit := 0
	for _, edit := range req.Edits {
		allowed[edit.Path] = true
		limit += len(edit.Path) + 1
	}
	paths, err := git(limit, "diff-tree", "--no-commit-id", "--no-renames", "-r", "--name-only", "-z", req.BaseSHA, candidate, "--")
	if err != nil {
		return 0, err
	}
	for _, path := range bytes.Split(bytes.TrimSuffix(paths, []byte{0}), []byte{0}) {
		if len(path) > 0 && !allowed[string(path)] {
			return 0, errors.New("registered candidate changed an unapproved path")
		}
	}
	return int64(bytes.Count(paths, []byte{0})), nil
}

func (m codexMailbox) Observe(
	ctx context.Context, wp string,
	a rdad.Attempt, //nolint:gocritic // ExecutionAdapter passes this snapshot by value.
) (rdad.WorkerObservation, error) {
	obs := rdad.WorkerObservation{ExecutionID: a.ID, Generation: a.Generation}
	if err := ctx.Err(); err != nil {
		return obs, err
	}
	jobPath, err := m.path("jobs", a.ID+".json")
	if err != nil {
		return obs, err
	}
	jobBytes, err := readWorkerRecord(jobPath, maxDispatchBytes)
	if err != nil {
		return obs, err
	}
	var job rdad.Dispatch
	if json.Unmarshal(jobBytes, &job) != nil || job.Engine != m.engineName() || job.WP != wp || job.Request.ExecutionID != a.ID || job.Request.Attempt != a.Number || job.Request.BaseSHA != a.BaseSHA || job.Generation != a.Generation || job.Reserved != a.Reserved {
		return obs, errors.New("registered dispatch differs from saved attempt")
	}
	if m.lifecycle != nil && m.CheckProcessFence(a.ID) != nil {
		return m.lifecycle.Observe(ctx, m.directory, &job, jobBytes, a.State == "cancel_requested")
	}
	path, err := m.path("results", a.ID+".json")
	if err != nil {
		return obs, err
	}
	data, err := readWorkerRecord(path, 64<<10)
	if errors.Is(err, os.ErrNotExist) {
		if m.lifecycle != nil {
			return m.lifecycle.Observe(ctx, m.directory, &job, jobBytes, a.State == "cancel_requested")
		}
		return obs, nil
	}
	if err != nil {
		return obs, err
	}
	var receipt struct {
		MeasurementSHA256 string `json:"measurementSHA256"`
		JobSHA256         string `json:"jobSHA256"`
		Terminal          bool   `json:"terminal"`
		CandidateSHA      string `json:"candidateSHA"`
		Units             *int64 `json:"units"`
	}
	if json.Unmarshal(data, &receipt) != nil || receipt.JobSHA256 != fmt.Sprintf("%x", sha256.Sum256(jobBytes)) || (receipt.Units != nil && *receipt.Units < 0) {
		return obs, errors.New("registered result does not match its dispatch")
	}
	if m.engineName() == "native" && (receipt.MeasurementSHA256 == "" || receipt.Units == nil || !receipt.Terminal || receipt.CandidateSHA == "") {
		return obs, errors.New("incomplete Native worker measurement")
	}
	if slices.Contains(job.Capabilities, codexbridge.UpstreamMeter) && (receipt.Units == nil || !receipt.Terminal || receipt.MeasurementSHA256 == "") {
		return obs, errors.New("upstream Codex execution has no settled measurement")
	}
	if slices.Contains(job.Capabilities, "meter:tokens") && receipt.Units != nil {
		measured, err := codexbridge.ReadTokenMeasurement(m.directory, a.ID, receipt.JobSHA256, receipt.MeasurementSHA256)
		if err != nil || measured != *receipt.Units {
			return obs, errors.New("registered token meter differs from the protected observation")
		}
	}
	if receipt.Terminal && receipt.CandidateSHA != "" {
		files, err := m.checkCandidate(ctx, job.Request, receipt.CandidateSHA, receipt.MeasurementSHA256 != "")
		if err != nil {
			return obs, err
		}
		if m.engineName() == "native" {
			if err := codexbridge.CheckNativeMeasurement(m.directory, &job, receipt.JobSHA256, receipt.MeasurementSHA256); err != nil {
				return obs, err
			}
			want := job.Reserved
			if job.Meter == "files" {
				want = files
			}
			if files == 0 || *receipt.Units != want {
				return obs, errors.New("registered Native receipt differs from measured changes or reservation")
			}
		}
	}
	if a.CandidateSHA != "" && receipt.CandidateSHA != "" && receipt.CandidateSHA != a.CandidateSHA {
		return obs, errors.New("registered terminal candidate changed")
	}
	obs.Terminal, obs.CandidateSHA, obs.Units = receipt.Terminal, receipt.CandidateSHA, receipt.Units
	return obs, nil
}

// CodexReceiver resolves the installed broker paths from the same owner grant
// as the ordinary server. The downstream transport never receives these paths.
func CodexReceiver(grantPath, worker, version, cliSHA string) (codexbridge.Receiver, error) {
	cfg, err := readRDADConfig(grantPath)
	if err != nil {
		return codexbridge.Receiver{}, err
	}
	if cfg.CodexDirectory == "" {
		return codexbridge.Receiver{}, errors.New("registered Codex exchange unavailable")
	}
	s := &Server{rdadPath: grantPath}
	c, err := s.rdadController(cfg)
	if err != nil {
		return codexbridge.Receiver{}, err
	}
	adapter := native.Adapter{SourceRepo: cfg.Repository, StoreDir: filepath.Join(cfg.Directory, "native")}
	var fence codexbridge.DispatchFence
	if cfg.WorkerLifecycle["codex"] != nil {
		fence = c.WithDispatchFence
	}
	return codexbridge.Receiver{Fence: fence, Exchange: cfg.CodexDirectory, GitDir: adapter.GitDir(), SourceRepo: cfg.Repository, Worker: worker, CLIVersion: version, CLISHA256: cliSHA, Authorize: c.CheckDispatch}, nil
}

// NativeReceiver selects the worker and binary installed for the Native exchange.
func NativeReceiver(grantPath, worker, binarySHA string) (codexbridge.Receiver, error) {
	phase, err := receiverPhaseServer(grantPath)
	if err != nil {
		return codexbridge.Receiver{}, err
	}
	cfg, err := phase.readPhaseConfig()
	if err != nil {
		return codexbridge.Receiver{}, err
	}
	if cfg.SharedNativeQueue != nil {
		return codexbridge.Receiver{}, rdad.ErrForbidden
	}
	return phase.nativeReceiver(&cfg, worker, binarySHA)
}

func (phase *Server) nativeReceiver(cfg *rdadConfig, worker, binarySHA string) (codexbridge.Receiver, error) {
	if cfg.NativeDirectory == "" {
		return codexbridge.Receiver{}, errors.New("registered Native exchange unavailable")
	}
	m := codexMailbox{directory: cfg.NativeDirectory, engine: "native"}
	path, err := m.path("", "worker.json")
	if err != nil {
		return codexbridge.Receiver{}, err
	}
	raw, err := readWorkerRecord(path, 64<<10)
	if err != nil {
		return codexbridge.Receiver{}, err
	}
	var r codexRegistration
	if json.Unmarshal(raw, &r) != nil || r.Engine != "native" || r.Worker != worker || !isWorkerDigest(binarySHA) || binarySHA != r.BinarySHA256 {
		return codexbridge.Receiver{}, errors.New("registered Native worker identity or binary pin differs")
	}
	c, err := phase.rdadController(*cfg)
	if err != nil {
		return codexbridge.Receiver{}, err
	}
	adapter := native.Adapter{SourceRepo: cfg.Repository, StoreDir: filepath.Join(cfg.Directory, "native")}
	var fence codexbridge.DispatchFence
	if cfg.WorkerLifecycle["native"] != nil || phase.projectBinding != nil {
		fence = c.WithDispatchFence
	}
	return codexbridge.Receiver{Fence: fence, Engine: "native", Exchange: cfg.NativeDirectory, GitDir: adapter.GitDir(), SourceRepo: cfg.Repository, Worker: worker, CLISHA256: binarySHA, Authorize: func(ctx context.Context, job rdad.Dispatch) error {
		current, err := readWorkerRecord(path, 64<<10)
		if err != nil || !bytes.Equal(raw, current) {
			return errors.New("registered Native identity changed before dispatch")
		}
		if _, err = c.EffectivePlanForDispatch(job); err != nil {
			return err
		}
		return c.CheckDispatch(ctx, job)
	}}, nil
}

// RunRegisteredNativeQueue can start with the control plane, before a human
// authorizes the first project binding. Missing registration is an idle state.
func RunRegisteredNativeQueue(ctx context.Context, grant, worker, binarySHA, socket string, timeout time.Duration) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		receiver, err := NativeReceiver(grant, worker, binarySHA)
		if err == nil {
			return receiver.RunNativeQueue(ctx, socket, timeout)
		}
		if !errors.Is(err, errProjectNotRegistered) {
			return err
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return nil
}

// Only an unopened phase may initialize its native handle store. After a restart
// an unreadable store leaves outstanding work indeterminate.
func startRDAD(ctx context.Context, cfg *rdadConfig, c *rdad.Controller, key string) (*rdad.State, error) {
	if _, err := c.Snapshot(); errors.Is(err, rdad.ErrNotStarted) {
		if cfg.Plan.Revoked || !time.Now().Before(cfg.Plan.Expires) {
			return nil, rdad.ErrForbidden
		}
		adapter := native.Adapter{SourceRepo: cfg.Repository, StoreDir: filepath.Join(cfg.Directory, "native")}
		if err := adapter.Prepare(ctx); err != nil {
			return nil, err
		}
	}
	return c.Start(ctx, key)
}

func (s *Server) recoverRDAD(ctx context.Context) error {
	cfg, err := s.readPhaseConfig()
	if err != nil {
		return err
	}
	c, err := s.rdadController(cfg)
	if err != nil {
		return err
	}
	// Only the elected controller has the live writer. The isolated
	// worker receives a bounded job over IPC, never database credentials.
	if q := cfg.SharedNativeQueue; q != nil {
		receiver, e := s.nativeReceiver(&cfg, q.Worker, q.BinarySHA256)
		if e != nil {
			return e
		}
		if s.recoveryWorkers != nil {
			s.recoveryWorkers.Add(1)
		}
		go func() {
			if s.recoveryWorkers != nil {
				defer s.recoveryWorkers.Done()
			}
			if err := receiver.RunNativeQueue(ctx, q.Socket, 2*time.Minute); err != nil && ctx.Err() == nil {
				slog.Warn("shared Native queue stopped", "project", s.projectBinding.ID, "error", err)
			}
		}()
	}
	if s.recoveryWorkers != nil {
		s.recoveryWorkers.Add(1)
	}
	go func() {
		if s.recoveryWorkers != nil {
			defer s.recoveryWorkers.Done()
		}
		err := s.withLegacyDriver(func(allowStart bool) error {
			_, err := c.Snapshot()
			if errors.Is(err, rdad.ErrNotStarted) && cfg.StartKey != "" && allowStart {
				_, err = startRDAD(ctx, &cfg, c, cfg.StartKey)
			} else if err == nil && c.ProjectID != "" {
				if err = c.DriveRecovery(ctx); err == nil {
					err = c.DriveGranted(ctx)
				}
			} else {
				_, err = c.Pump(ctx)
			}
			return err
		})
		if err != nil && !errors.Is(err, rdad.ErrNotStarted) && !errors.Is(err, rdad.ErrBusy) && ctx.Err() == nil {
			slog.Warn("RDAD recovery held", "error", err)
		}
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		last := ""
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				err := s.withLegacyDriver(func(_ bool) error {
					var recoveryErr error
					if c.ProjectID != "" {
						recoveryErr = c.DriveRecovery(ctx)
					}
					if err := c.DriveGranted(ctx); err != nil {
						return err
					}
					return recoveryErr
				})
				if err == nil || errors.Is(err, rdad.ErrNotStarted) || errors.Is(err, rdad.ErrBusy) {
					last = ""
					continue
				}
				if ctx.Err() == nil && last != err.Error() {
					last = err.Error()
					slog.Warn("RDAD phase is waiting", "reason", last)
				}
			}
		}
	}()
	return nil
}

func rdadFailure(w http.ResponseWriter, status int, reason string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
}

func rdadStateResponse(w http.ResponseWriter, state *rdad.State, err error) {
	if err != nil {
		status := http.StatusServiceUnavailable
		switch {
		case errors.Is(err, rdad.ErrForbidden):
			status = http.StatusForbidden
		case errors.Is(err, rdad.ErrConflict), errors.Is(err, rdad.ErrBusy):
			status = http.StatusConflict
		case errors.Is(err, rdad.ErrNotStarted):
			status = http.StatusNotFound
		case errors.Is(err, rdad.ErrInvalid):
			status = http.StatusBadRequest
		}
		rdadFailure(w, status, err.Error())
		return
	}
	_ = json.NewEncoder(w).Encode(state)
}

func rdadSameOrigin(r *http.Request) bool {
	raw := r.Header.Get("Origin")
	if raw == "" {
		return r.Header.Get("Sec-Fetch-Site") != "cross-site"
	}
	origin, err := url.Parse(raw)
	if err != nil || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" {
		return false
	}
	if r.TLS != nil {
		return origin.Scheme == "https" && sameHTTPSAuthority(origin.Host, r.Host)
	}
	return origin.Scheme == "http" && strings.EqualFold(origin.Host, r.Host)
}

func rdadJSON(r *http.Request, w http.ResponseWriter, body any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(body); err != nil {
		return err
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return errors.New("unexpected trailing data")
	}
	return nil
}

func (s *Server) handleRDAD(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if s.rdadPath == "" && s.rdadProjectsPath == "" {
		rdadFailure(w, 404, "RDAD is disabled")
		return
	}
	user, err := s.userFromRequest(r)
	if err != nil || user == nil || s.auth.SessionSecret == "" {
		rdadFailure(w, 401, "sign in to view this phase")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/rdad/")
	if s.rdadProjectsPath != "" {
		s.handleRDADProjects(w, r, user, path)
		return
	}
	s.servePhaseOperation(w, r, user, path)
}

func (s *Server) servePhaseOperation(w http.ResponseWriter, r *http.Request, user *authUser, path string) {
	cfg, err := s.readPhaseConfig()
	if s.projectBinding != nil && (err != nil || countVisiblePackages(&cfg.Plan, user.Login) == 0) {
		rdadFailure(w, http.StatusNotFound, "project unavailable")
		return
	}
	if err != nil {
		rdadFailure(w, 503, "RDAD grant unavailable")
		return
	}
	method := http.MethodPost
	switch path {
	case "state", "overview":
		method = http.MethodGet
	case "recovery", "recovery/decision", "recovery/plan/approve":
		if s.projectBinding == nil {
			rdadFailure(w, 404, "unknown RDAD operation")
			return
		}
	case "evidence/restore", "evidence/delete":
		if s.projectBinding == nil || cfg.Archive == nil {
			rdadFailure(w, 404, "evidence unavailable")
			return
		}
	case "artifact", "evidence":
		if s.projectBinding == nil {
			rdadFailure(w, 404, "unknown RDAD operation")
			return
		}
		method = http.MethodGet
	case "decide", "start", "retry", "revise", "reverify", "publish", "cancel", "reassign", "resume", "pump", "cleanup":
	default:
		rdadFailure(w, 404, "unknown RDAD operation")
		return
	}
	isOwner := strings.EqualFold(cfg.Plan.Owner, user.Login)
	if !isOwner && (path != "state" && path != "overview" && path != "decide" && path != "artifact" && path != "evidence" && path != "evidence/restore" && path != "evidence/delete") {
		rdadFailure(w, 403, "phase owner required")
		return
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		rdadFailure(w, 405, "method not allowed")
		return
	}
	if method == http.MethodPost && !rdadSameOrigin(r) {
		rdadFailure(w, 403, "origin does not match")
		return
	}
	c, err := s.rdadController(cfg)
	if err != nil {
		rdadStateResponse(w, nil, err)
		return
	}
	var state *rdad.State
	switch path {
	case "recovery":
		var input struct {
			WP     string `json:"wp"`
			StopID string `json:"stopId"`
		}
		if rdadJSON(r, w, &input) != nil || input.WP == "" || input.StopID == "" {
			rdadFailure(w, 400, "select a current stop and work package")
			return
		}
		var request *rdad.RecoveryRequest
		request, err = c.RequestRecovery(r.Context(), user.Login, input.WP, input.StopID, user.ExpiresAt)
		if err == nil {
			_ = json.NewEncoder(w).Encode(request)
			return
		}
	case "recovery/plan/approve":
		var input struct {
			WP             string `json:"wp"`
			StopID         string `json:"stopId"`
			RequestID      string `json:"requestId"`
			ProposalDigest string `json:"proposalDigest"`
			RevisionDigest string `json:"revisionDigest"`
		}
		if rdadJSON(r, w, &input) != nil {
			rdadFailure(w, http.StatusBadRequest, "invalid revised plan approval")
			return
		}
		var revision *rdad.PlanRevision
		revision, err = c.ApprovePlanRevision(r.Context(), user.Login, input.WP, input.StopID, input.RequestID, input.ProposalDigest, input.RevisionDigest, user.ExpiresAt)
		if err == nil {
			_ = json.NewEncoder(w).Encode(revision)
			return
		}
	case "recovery/decision":
		var input struct {
			WP             string `json:"wp"`
			StopID         string `json:"stopId"`
			RequestID      string `json:"requestId"`
			ProposalDigest string `json:"proposalDigest"`
			Action         string `json:"action"`
			Reason         string `json:"reason"`
		}
		if rdadJSON(r, w, &input) != nil {
			rdadFailure(w, http.StatusBadRequest, "invalid recovery proposal decision")
			return
		}
		var review *rdad.RecoveryRequest
		review, err = c.DecideRecoveryProposal(r.Context(), user.Login, input.WP, input.StopID,
			input.RequestID, input.ProposalDigest, input.Action, input.Reason, user.ExpiresAt)
		if err == nil {
			_ = json.NewEncoder(w).Encode(review)
			return
		}
	case "evidence", "evidence/restore", "evidence/delete":
		s.serveArchivedEvidence(w, r, c, &cfg, user, path)
		return
	case "artifact":
		s.serveProjectArtifact(w, r, c, &cfg, user)
		return
	case "overview":
		var overview rdadOverview
		overview, err = rdadOverviewFor(r.Context(), c, &cfg.Plan, user.Login)
		if err == nil {
			_ = json.NewEncoder(w).Encode(overview)
			return
		}
	case "state":
		state, err = c.View(r.Context(), user.Login)
		if err == nil {
			_ = json.NewEncoder(w).Encode(comparisonState{State: state, Comparisons: browserComparisons(s.rdadPath, &cfg, state), EvidenceArchived: cfg.Archive != nil})
			return
		}
	case "decide":
		var answer rdad.Answer
		if err := rdadJSON(r, w, &answer); err != nil {
			rdadFailure(w, 400, "invalid gate decision")
			return
		}
		state, err = c.DecideBefore(s.rdadContext, user.Login, answer, user.ExpiresAt)
	case "pump":
		if err := rdadJSON(r, w, &struct{}{}); err != nil {
			rdadFailure(w, 400, "expected an empty object")
			return
		}
		state, err = c.Pump(s.rdadContext)
	case "cancel", "reassign", "resume":
		var body struct {
			Key         string `json:"key"`
			WP          string `json:"wp"`
			ExecutionID string `json:"executionId,omitempty"`
			Generation  int    `json:"generation,omitempty"`
			Reason      string `json:"reason"`
			ActiveOnly  bool   `json:"activeOnly,omitempty"`
		}
		if err := rdadJSON(r, w, &body); err != nil || body.Key == "" || body.WP == "" || strings.TrimSpace(body.Reason) == "" ||
			(path != "resume" && (body.ExecutionID == "" || body.Generation < 1)) ||
			(path == "resume" && (body.ExecutionID != "" || body.Generation != 0)) || (path != "cancel" && body.ActiveOnly) {
			rdadFailure(w, 400, "invalid execution control request")
			return
		}
		switch path {
		case "cancel":
			if body.ActiveOnly {
				state, err = c.CancelActiveExecution(s.rdadContext, body.Key, body.WP, body.ExecutionID, body.Generation, body.Reason)
			} else {
				state, err = c.CancelExecution(s.rdadContext, body.Key, body.WP, body.ExecutionID, body.Generation, body.Reason)
			}
		case "reassign":
			state, err = c.Reassign(s.rdadContext, body.Key, body.WP, body.ExecutionID, body.Generation, body.Reason)
		case "resume":
			state, err = c.Resume(s.rdadContext, body.Key, body.WP, body.Reason)
		}
	case "cleanup":
		if !slices.Contains(cfg.Plan.Operations, "maintain_evidence") || cfg.Plan.Revoked || !time.Now().Before(cfg.Plan.Expires) {
			rdadFailure(w, 403, "evidence maintenance not granted")
			return
		}
		var body struct {
			Plan string `json:"plan,omitempty"`
		}
		if err := rdadJSON(r, w, &body); err != nil {
			rdadFailure(w, 400, "invalid evidence cleanup request")
			return
		}
		res, e := verify.Cleanup(filepath.Join(cfg.Directory, "evidence"), body.Plan)
		if errors.Is(e, verify.ErrCleanupChanged) {
			rdadFailure(w, 409, e.Error())
			return
		}
		if e != nil {
			rdadFailure(w, 503, e.Error())
			return
		}
		_ = json.NewEncoder(w).Encode(res)
		return
	default:
		var body struct {
			Key string `json:"key"`
			WP  string `json:"wp,omitempty"`
		}
		if err := rdadJSON(r, w, &body); err != nil || body.Key == "" || len(body.Key) > 128 || (path != "start") != (body.WP != "") {
			rdadFailure(w, 400, "provide an operation key and the work package for a revision")
			return
		}
		switch path {
		case "start":
			state, err = startRDAD(s.rdadContext, &cfg, c, body.Key)
		case "publish":
			state, err = c.Publish(s.rdadContext, body.Key, body.WP)
		case "retry":
			state, err = c.Retry(s.rdadContext, body.Key, body.WP)
		case "revise":
			state, err = c.Revise(s.rdadContext, body.Key, body.WP)
		case "reverify":
			state, err = c.Reverify(s.rdadContext, body.Key, body.WP)
		}
	}
	rdadStateResponse(w, state, err)
}
