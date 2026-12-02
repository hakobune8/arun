// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

// Package codexbridge consumes one ARUN job via an operator-owned stdio worker.
// The worker receives only the dispatch. Git and result publication stay local.
package codexbridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/gittool"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

const maxRecord = 16 << 20

var executionID = regexp.MustCompile(`^exec-[0-9a-f]{32}$`)

type Usage struct {
	Input  int64 `json:"inputTokens"`
	Output int64 `json:"outputTokens"`
	Cached int64 `json:"cachedInputTokens"`
}

// A missing counter must remain unknown. In particular, an omitted output or
// cache count must not silently become a measured zero during JSON decoding.
func (u *Usage) UnmarshalJSON(data []byte) error {
	var fields struct {
		Input  *int64 `json:"inputTokens"`
		Output *int64 `json:"outputTokens"`
		Cached *int64 `json:"cachedInputTokens"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if fields.Input == nil || fields.Output == nil || fields.Cached == nil {
		return errors.New("incomplete Codex usage counters")
	}
	*u = Usage{*fields.Input, *fields.Output, *fields.Cached}
	return nil
}

type Output struct {
	Native                *NativeIdentity `json:"native,omitempty"`
	JobSHA256             string          `json:"jobSHA256"`
	ExecutionID           string          `json:"executionID"`
	Edits                 []native.Edit   `json:"edits"`
	Usage                 Usage           `json:"usage"`
	ProviderUsage         Usage           `json:"providerUsage"`
	ProviderRequests      int             `json:"providerRequests"`
	CLIVersion            string          `json:"cliVersion"`
	CLISHA256             string          `json:"cliSHA256"`
	ResponseID            string          `json:"responseID"`
	CLIOutputSHA256       string          `json:"cliOutputSHA256"`
	ProviderRequestSHA256 string          `json:"providerRequestSHA256"`
}

// NativeIdentity identifies the executable and worker returning a deterministic edit.
type NativeIdentity struct {
	Worker       string `json:"worker"`
	OS           string `json:"os"`
	BinarySHA256 string `json:"binarySHA256"`
}
type Receipt struct {
	JobSHA256         string `json:"jobSHA256"`
	Terminal          bool   `json:"terminal"`
	Candidate         string `json:"candidateSHA"`
	Units             int64  `json:"units"`
	MeasurementSHA256 string `json:"measurementSHA256"`
}

type DispatchFence func(context.Context, rdad.Dispatch, func() error) error

type Receiver struct {
	Fence      DispatchFence
	Finance    func(context.Context, SendReservation) (FinanceReceipt, error)
	Engine     string
	Authorize  func(context.Context, rdad.Dispatch) error
	SourceRepo string
	Exchange   string
	GitDir     string
	Worker     string
	CLISHA256  string
	CLIVersion string
}

type savedOutput struct {
	ReceivedAt time.Time `json:"receivedAt"`
	Output     Output    `json:"output"`
}

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func validDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && hex.EncodeToString(b) == s
}

func readRecord(path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || !protectedfs.WriteProtected(path, st) || st.Size() > maxRecord {
		return nil, errors.New("unsafe or oversized bridge record")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return nil, errors.New("bridge record changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxRecord+1))
	if len(raw) > maxRecord {
		return nil, errors.New("oversized bridge record")
	}
	return raw, err
}

func privateDir(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() || !protectedfs.Private(path, st) {
		return fmt.Errorf("bridge directory is not private: %s", filepath.Base(path))
	}
	return nil
}

// A record is visible only after all bytes have been written. Identical replays
// observe the existing record. A different payload cannot replace it.
func publish(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = protectedfs.Publish(f.Name(), path); errors.Is(err, os.ErrExist) {
		old, err := readRecord(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(old, data) {
			return errors.New("different record at the same job key")
		}
		return protectedfs.SyncParent(path)
	}
	return err
}

// TokenUnits checks the CLI's completed turn against the provider observation.
// Cached input is included in input tokens.
func (o *Output) TokenUnits() (int64, error) {
	u := o.Usage
	if o.ProviderRequests != 1 || o.ResponseID == "" || !validDigest(o.ProviderRequestSHA256) || !validDigest(o.CLIOutputSHA256) || !validDigest(o.CLISHA256) || o.CLIVersion == "" || u != o.ProviderUsage || u.Input <= 0 || u.Output < 0 || u.Cached < 0 || u.Cached > u.Input || u.Output > math.MaxInt64-u.Input {
		return 0, errors.New("unmatched Codex usage evidence")
	}
	return u.Input + u.Output, nil
}

func (r *Receiver) engine() string {
	if r.Engine == "" {
		return "codex"
	}
	return r.Engine
}

func validateNative(job *rdad.Dispatch, jobSHA string, o *Output) error {
	n := o.Native
	if n == nil || job.Engine != "native" || !validDigest(n.BinarySHA256) || n.OS != job.TargetOS || !slices.Contains(job.Capabilities, "binary:"+n.BinarySHA256) || !slices.Contains(job.Capabilities, "worker:"+n.Worker) || o.ExecutionID != job.Request.ExecutionID || o.JobSHA256 != jobSHA || !slices.Equal(job.Request.Edits, o.Edits) {
		return errors.New("native result differs from assigned worker, job, or edits")
	}
	return nil
}

func (r *Receiver) validate(job *rdad.Dispatch, sha string, o *Output) error {
	if r.engine() == "native" {
		if err := validateNative(job, sha, o); err != nil {
			return err
		}
		if o.Native.Worker != r.Worker || o.Native.BinarySHA256 != r.CLISHA256 {
			return errors.New("native worker pin differs")
		}
		return nil
	}
	if o.Native != nil || o.ExecutionID != job.Request.ExecutionID || o.JobSHA256 != sha || o.CLISHA256 != r.CLISHA256 || o.CLIVersion != r.CLIVersion {
		return errors.New("CLI output differs from assigned job or pinned executable")
	}
	if slices.Contains(job.Capabilities, UpstreamMeter) {
		if !slices.Contains(job.Capabilities, "meter:tokens") || !validDigest(o.CLIOutputSHA256) || o.Usage.Input <= 0 || o.Usage.Output < 0 || o.Usage.Cached < 0 || o.Usage.Cached > o.Usage.Input {
			return errors.New("invalid CLI measurement for upstream job")
		}
	} else if _, err := o.TokenUnits(); err != nil {
		return err
	}
	if err := native.ValidateInput(job.Request.BaseSHA, o.Edits); err != nil {
		return err
	}
	allowed := map[string]native.Edit{}
	for _, edit := range job.Request.Edits {
		allowed[edit.Path] = edit
	}
	for _, edit := range o.Edits {
		grant, ok := allowed[edit.Path]
		if !ok || grant.Delete != edit.Delete {
			return errors.New("CLI returned an unassigned path or operation")
		}
	}
	return nil
}

// Existing installations use their original retained-result semantics. With a
// lifecycle observer, the writer lock covers lease validation and the effect.
func (r *Receiver) fenced(ctx context.Context, job *rdad.Dispatch, fn func() error) error {
	if r.Fence == nil {
		return fn()
	}
	return r.Fence(ctx, *job, func() error {
		path := filepath.Join(r.Exchange, "broker", job.Request.ExecutionID, "process-end.json")
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: worker already ended or unavailable", rdad.ErrConflict)
		}
		return fn()
	})
}

func (r *Receiver) retainOutput(ctx context.Context, job *rdad.Dispatch, dir string, out *Output) error {
	err := r.fenced(ctx, job, func() error { return saveObservation(filepath.Join(dir, "observation.json"), out) })
	if (errors.Is(err, rdad.ErrConflict) || errors.Is(err, rdad.ErrForbidden)) && r.canRetainCost(job) {
		// This path is never read by Receive or by the candidate publication code.
		// The CLI has already been validated against the original immutable job.
		if costErr := saveObservation(filepath.Join(dir, "cost-observation.json"), out); costErr != nil {
			return errors.Join(err, costErr)
		}
	}
	return err
}
func (r *Receiver) canRetainCost(job *rdad.Dispatch) bool {
	return r.Fence != nil && job.Engine == "codex" && slices.Contains(job.Capabilities, UpstreamMeter)
}

// Receive durably claims the execution before invoking deliver. Once a complete
// output is recorded, retries can finish publication even after the grant ends.
// A claim with no output represents an uncertain call and is never reissued.
func (r *Receiver) Receive(ctx context.Context, id string, deliver func(context.Context, []byte) ([]byte, error)) (Receipt, error) {
	return r.receive(ctx, id, nil, deliver)
}

func (r *Receiver) receive(ctx context.Context, id string, ready func() error, deliver func(context.Context, []byte) ([]byte, error)) (Receipt, error) {
	var empty Receipt
	if !executionID.MatchString(id) || !validDigest(r.CLISHA256) || (r.engine() != "native" && (r.engine() != "codex" || r.CLIVersion == "")) || r.Worker == "" || !filepath.IsAbs(r.Exchange) || !filepath.IsAbs(r.GitDir) || !filepath.IsAbs(r.SourceRepo) {
		return empty, errors.New("invalid bridge installation or execution ID")
	}
	for _, d := range []string{r.Exchange, filepath.Join(r.Exchange, "jobs"), filepath.Join(r.Exchange, "results")} {
		if err := privateDir(d); err != nil {
			return empty, err
		}
	}
	raw, err := readRecord(filepath.Join(r.Exchange, "jobs", id+".json"))
	if err != nil {
		return empty, err
	}
	var job rdad.Dispatch
	if json.Unmarshal(raw, &job) != nil || job.Protocol != 1 || job.Engine != r.engine() || job.Request.ExecutionID != id || job.Generation < 1 || job.Request.Attempt < 1 || !validDigest(job.PlanSHA256) || !validDigest(job.ContractSHA256) || job.Reserved <= 0 || !slices.Contains(job.Capabilities, "worker:"+r.Worker) || !slices.Contains(job.Capabilities, "engine:"+r.engine()) && r.engine() != "native" {
		return empty, errors.New("invalid job binding")
	}
	if r.engine() == "native" && (!slices.Contains(job.Capabilities, "binary:"+r.CLISHA256) || slices.Contains(job.Capabilities, "meter:tokens")) {
		return empty, errors.New("invalid Native executable pin or meter")
	}
	if err := native.ValidateInput(job.Request.BaseSHA, job.Request.Edits); err != nil {
		return empty, err
	}
	if job.Meter != "" && job.Meter != "files" || job.Meter != "" && slices.Contains(job.Capabilities, "meter:tokens") {
		return empty, errors.New("conflicting or unsupported job meter")
	}
	if slices.Contains(job.Capabilities, UpstreamMeter) && !slices.Contains(job.Capabilities, "meter:tokens") {
		return empty, errors.New("upstream meter requires token reservation")
	}
	sha := digest(raw)
	root := filepath.Join(r.Exchange, "broker")
	if err = protectedfs.ClaimDirectory(root); err != nil && !errors.Is(err, os.ErrExist) {
		return empty, err
	}
	if err := privateDir(root); err != nil {
		return empty, err
	}
	state := filepath.Join(root, id)
	if _, err = os.Lstat(state); errors.Is(err, os.ErrNotExist) {
		if !time.Now().Before(job.Expires) {
			return empty, errors.New("job grant expired")
		}
		if r.Authorize == nil || deliver == nil {
			return empty, errors.New("missing dispatch authority or worker transport")
		}
		if err := r.Authorize(ctx, job); err != nil {
			return empty, err
		}
		if ready != nil {
			if err := ready(); err != nil {
				return empty, err
			}
		}
	} else if err != nil {
		return empty, err
	}
	claimErr := protectedfs.ClaimDirectory(state)
	if claimErr != nil && !errors.Is(claimErr, os.ErrExist) {
		return empty, claimErr
	}
	if err := privateDir(state); err != nil {
		return empty, err
	}
	observation := filepath.Join(state, "observation.json")
	claim := filepath.Join(state, "job.sha256")
	if claimErr == nil {
		if err := publish(claim, []byte(sha)); err != nil {
			return empty, err
		}
		var delivery *os.File
		if r.Fence != nil {
			delivery, err = rdad.TryWorkerDelivery(state)
			if err != nil {
				return empty, err
			}
			// Keep the output in flight until it is durably recorded, across any
			// process-exit observation and the writer fence used by retainOutput.
			defer delivery.Close()
			if err := recordJSON(filepath.Join(state, "worker-identity.json"), receiverIdentity{Worker: r.Worker, ExecutableSHA256: r.CLISHA256, CLIVersion: r.CLIVersion}); err != nil {
				return empty, err
			}
		}
		if !time.Now().Before(job.Expires) {
			return empty, errors.New("job grant expired")
		}
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		if deliver == nil || r.Authorize == nil {
			return empty, errors.New("missing dispatch authority or worker transport")
		}
		if err := r.Authorize(ctx, job); err != nil {
			return empty, err
		}
		reply, err := deliver(ctx, raw)
		if err != nil {
			return empty, err
		}
		var o Output
		if len(reply) > maxRecord || json.Unmarshal(reply, &o) != nil {
			return empty, errors.New("invalid CLI result")
		}
		if err := r.validate(&job, sha, &o); err != nil {
			return empty, err
		}
		if err := r.retainOutput(ctx, &job, state, &o); err != nil {
			return empty, err
		}
	} else {
		bound, err := readRecord(claim)
		if err != nil || string(bound) != sha {
			return empty, errors.New("existing invocation has a different or incomplete claim")
		}
	}
	saved, err := readRecord(observation)
	if errors.Is(err, os.ErrNotExist) {
		return empty, errors.New("CLI invocation still pending or indeterminate; reconcile the original execution")
	}
	if err != nil {
		return empty, err
	}
	var result savedOutput
	if json.Unmarshal(saved, &result) != nil || result.ReceivedAt.IsZero() {
		return empty, errors.New("invalid saved observation")
	}
	if err := r.validate(&job, sha, &result.Output); err != nil {
		return empty, err
	}
	if slices.Contains(job.Capabilities, UpstreamMeter) {
		result.Output, err = r.reconciled(id, sha, &result.Output)
		if err != nil {
			return empty, fmt.Errorf("waiting for upstream usage reconciliation: %w", err)
		}
	}
	if r.Fence != nil {
		var previous Receipt
		err = loadJSON(filepath.Join(r.Exchange, "results", id+".json"), &previous)
		if err == nil {
			if previous.JobSHA256 != sha || !previous.Terminal || previous.MeasurementSHA256 != digest(saved) {
				return empty, errors.New("inconsistent prior worker receipt")
			}
			return previous, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return empty, err
		}
	}
	var receipt Receipt
	err = r.fenced(ctx, &job, func() error {
		var err error
		receipt, err = r.finish(ctx, id, sha, state, &job, &result, saved)
		return err
	})
	return receipt, err
}
func (r *Receiver) finish(ctx context.Context, id, sha, state string, job *rdad.Dispatch, result *savedOutput, saved []byte) (Receipt, error) {
	var empty Receipt
	candidate, files, err := r.stage(ctx, state, job, result)
	if err != nil {
		return empty, err
	}
	units := job.Reserved
	if slices.Contains(job.Capabilities, "meter:tokens") {
		units, err = result.Output.TokenUnits()
	} else if job.Meter == "files" {
		units = files
	}
	if err != nil {
		return empty, err
	}
	receipt := Receipt{sha, true, candidate, units, digest(saved)}
	b, err := json.Marshal(receipt)
	if err != nil {
		return empty, err
	}
	if err := publish(filepath.Join(r.Exchange, "results", id+".json"), b); err != nil {
		return empty, err
	}
	return receipt, nil
}

// ReadTokenMeasurement binds the ledger update to both independently collected
// counters, the pinned job and the exact durable observation used for staging.
func ReadTokenMeasurement(exchange, id, jobSHA, measurementSHA string) (int64, error) {
	if !executionID.MatchString(id) || !validDigest(measurementSHA) {
		return 0, errors.New("invalid token measurement reference")
	}
	dir := filepath.Join(exchange, "broker", id)
	for _, p := range []string{filepath.Dir(dir), dir} {
		if err := privateDir(p); err != nil {
			return 0, err
		}
	}
	raw, err := readRecord(filepath.Join(dir, "observation.json"))
	if err != nil {
		return 0, err
	}
	var rec savedOutput
	if digest(raw) != measurementSHA || json.Unmarshal(raw, &rec) != nil || rec.Output.ExecutionID != id || rec.Output.JobSHA256 != jobSHA || rec.ReceivedAt.IsZero() {
		return 0, errors.New("unbound token measurement")
	}
	// The job determines whether independent egress evidence is required. The
	// worker cannot select a cheaper measurement source in its return value.
	jobRaw, err := readRecord(filepath.Join(exchange, "jobs", id+".json"))
	if err != nil {
		return 0, err
	}
	var job rdad.Dispatch
	if json.Unmarshal(jobRaw, &job) != nil || digest(jobRaw) != jobSHA {
		return 0, errors.New("meter job changed")
	}
	if slices.Contains(job.Capabilities, UpstreamMeter) {
		rec.Output, err = (&Receiver{Exchange: exchange}).reconciled(id, jobSHA, &rec.Output)
		if err != nil {
			return 0, err
		}
	}
	return rec.Output.TokenUnits()
}

func (r *Receiver) stage(ctx context.Context, state string, job *rdad.Dispatch, o *savedOutput) (candidateSHA string, changedFiles int64, err error) {
	tmp, err := os.MkdirTemp(state, "index-")
	if err != nil {
		return "", 0, err
	}
	defer os.RemoveAll(tmp)
	label := "Codex"
	if r.engine() == "native" {
		label = "Native"
	}
	stamp := o.ReceivedAt.Format(time.RFC3339)
	env := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=file", "GIT_TERMINAL_PROMPT=0", "GIT_INDEX_FILE=" + filepath.Join(tmp, "index"), "GIT_AUTHOR_NAME=ARUN " + label + " Bridge", "GIT_COMMITTER_NAME=ARUN " + label + " Bridge", "GIT_AUTHOR_EMAIL=bridge@arun.invalid", "GIT_COMMITTER_EMAIL=bridge@arun.invalid", "GIT_AUTHOR_DATE=" + stamp, "GIT_COMMITTER_DATE=" + stamp, "GIT_LITERAL_PATHSPECS=1"}
	git := func(input string, args ...string) (string, error) {
		// #nosec G204 -- This function constructs the Git plumbing calls below; transport is local and pathspecs are literal.
		cmd := exec.CommandContext(ctx, gittool.CommandName(), append([]string{"--git-dir", r.GitDir, "-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(input)
		buf, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %w", args[0], err)
		}
		return strings.TrimSuffix(string(buf), "\n"), nil
	}
	base := job.Request.BaseSHA
	// A phase may initialize an empty protected store before its first external
	// attempt. Import only the exact approved commit, from the local installation.
	if _, err = git("", "cat-file", "-e", base+"^{commit}"); err != nil {
		if _, err = git("", "-c", "protocol.allow=never", "-c", "protocol.file.allow=always", "fetch", "--no-recurse-submodules", "--no-tags", "--no-write-fetch-head", "--", r.SourceRepo, base); err != nil {
			return "", 0, err
		}
	}
	if _, err = git("", "read-tree", base); err != nil {
		return "", 0, err
	}
	for _, e := range o.Output.Edits {
		row, err := git("", "ls-tree", "-z", base, "--", e.Path)
		if err != nil {
			return "", 0, err
		}
		mode := "100644"
		if row != "" {
			head, path, ok := strings.Cut(row, "\t")
			fields := strings.Fields(head)
			if !ok || strings.TrimSuffix(path, "\x00") != e.Path || len(fields) != 3 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
				return "", 0, errors.New("unsupported candidate entry")
			}
			mode = fields[0]
		}
		if e.Delete {
			_, err = git("0 "+strings.Repeat("0", 40)+"\t"+e.Path+"\x00", "update-index", "-z", "--index-info")
		} else {
			var blob string
			blob, err = git(e.Content, "hash-object", "-w", "--stdin")
			if err == nil {
				_, err = git("", "update-index", "--add", "--cacheinfo", mode, blob, e.Path)
			}
		}
		if err != nil {
			return "", 0, err
		}
	}
	tree, err := git("", "write-tree")
	if err != nil {
		return "", 0, err
	}
	candidate, err := git("ARUN "+label+" "+job.Request.ExecutionID+"\n", "commit-tree", tree, "-p", base)
	if err != nil {
		return "", 0, err
	}
	paths, err := git("", "diff-tree", "--no-commit-id", "--no-renames", "-r", "--name-only", "-z", base, candidate)
	if err != nil {
		return "", 0, err
	}
	allowed := map[string]bool{}
	for _, edit := range job.Request.Edits {
		allowed[edit.Path] = true
	}
	for _, path := range strings.Split(strings.TrimSuffix(paths, "\x00"), "\x00") {
		if path != "" && !allowed[path] {
			return "", 0, errors.New("candidate tree exceeds approved paths")
		}
	}
	count := strings.Count(paths, "\x00")
	if r.engine() == "native" && count == 0 {
		return "", 0, errors.New("native candidate has no changes")
	}
	ref := "refs/arun/" + r.engine() + "/" + job.Request.ExecutionID
	if _, err = git("", "update-ref", ref, candidate, strings.Repeat("0", 40)); err != nil {
		existing, readErr := git("", "rev-parse", "--verify", ref)
		if readErr != nil || existing != candidate {
			return "", 0, errors.New("candidate ref already differs or is unavailable")
		}
	}
	return candidate, int64(count), nil
}
