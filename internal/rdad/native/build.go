package native

import (
	"github.com/hakobune8/arun/internal/rdad/protectedfs"

	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var ErrIsolation = errors.New("native worker isolation unavailable")

func scopeContains(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func (a Adapter) Build(ctx context.Context, req Request) (candidate string, buildErr error) {
	if !platformAvailable() {
		return "", ErrIsolation
	}
	if req.ExecutionID == "" || len(req.ExecutionID) > 256 || req.Attempt < 1 {
		return "", errors.New("invalid native request identity")
	}
	if err := ValidateInput(req.BaseSHA, req.Edits); err != nil {
		return "", err
	}
	if !filepath.IsAbs(a.StoreDir) || !filepath.IsAbs(a.SourceRepo) {
		return "", errors.New("absolute private store and source directories required")
	}
	// The store and source are trusted server configuration; neither comes from the worker.
	if scopeContains(a.SourceRepo, a.StoreDir) || scopeContains(a.StoreDir, a.SourceRepo) {
		return "", errors.New("candidate store must be separate from source")
	}
	info, err := os.Lstat(a.StoreDir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || !protectedfs.Private(a.StoreDir, info) {
		return "", errors.New("native store must be a private directory")
	}
	store, err := filepath.EvalSymlinks(a.StoreDir)
	if err != nil {
		return "", err
	}
	source, err := filepath.EvalSymlinks(a.SourceRepo)
	if err != nil {
		return "", err
	}
	if scopeContains(source, store) || scopeContains(store, source) {
		return "", errors.New("resolved store overlaps source")
	}
	a.StoreDir, a.SourceRepo = store, source
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := a.healthy(ctx); err != nil {
		return "", err
	}
	want := recordFor(req)
	// Check older immutable execution refs against this approved binding before
	// creating a handle. A conflicting replay must not consume the original ID.
	if _, err := a.inspect(ctx, want); err != nil {
		return "", err
	}
	h, oid, err := a.acceptHandle(ctx, want)
	if err != nil {
		return "", err
	}
	seen, err := a.inspect(ctx, &h)
	if err != nil {
		return "", err
	}
	if seen.CandidateSHA != "" {
		if h.State == "accepted" {
			h.State, h.Candidate = "stopped", seen.CandidateSHA
			if _, err = a.saveHandle(ctx, &h, oid); err != nil {
				return "", err
			}
		}
		return seen.CandidateSHA, nil
	}
	if seen.Started {
		return "", errors.New("native execution already dispatched; reconcile existing handle")
	}
	msg := "ARUN Native " + h.Binding
	if err := a.ensureBase(ctx, req.BaseSHA); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(a.StoreDir, "transaction-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	// Everything under scratch belongs to one ephemeral worker. Never place control
	// files, the source repository, or the broker's index inside this subtree.
	scratch, err := os.MkdirTemp("", "arun-rdad-worker-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch)
	scratch, err = filepath.EvalSymlinks(scratch)
	if err != nil {
		return "", err
	}
	if scopeContains(store, scratch) || scopeContains(source, scratch) {
		return "", errors.New("worker scratch overlaps protected data")
	}
	tree := filepath.Join(scratch, "files")
	if err := os.Mkdir(tree, 0o700); err != nil {
		return "", err
	}
	modes, err := a.project(ctx, tree, req.BaseSHA, req.Edits)
	if err != nil {
		return "", err
	}
	canary := filepath.Join(stage, "worker-boundary")
	if err := os.WriteFile(canary, []byte("protected\n"), 0o600); err != nil {
		return "", err
	}
	// The CAS is the dispatch fence for duplicate processes. Until the synchronous
	// subprocess wait returns, a restarted broker can only observe this handle.
	h.State = "started"
	startID, err := a.saveHandle(ctx, &h, oid)
	if err != nil {
		return "", err
	}
	// A returned worker call has reaped its child. A killed broker never executes
	// this cleanup; the unresolved "started" state is deliberately retained.
	defer func() {
		if buildErr != nil {
			stopCtx, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer stopCancel()
			h.State = "stopped"
			if _, err := a.saveHandle(stopCtx, &h, startID); err != nil {
				buildErr = errors.Join(buildErr, err)
			}
		}
	}()
	var writes []Edit
	for _, edit := range req.Edits {
		if !edit.Delete {
			writes = append(writes, edit)
		}
	}
	// Deletion-only revisions still run the isolation probe, with no extra worker tool.
	if err := runWorker(ctx, scratch, tree, canary, writes); err != nil {
		return "", err
	}
	index := filepath.Join(stage, "index")
	if _, err := a.git(ctx, index, nil, "read-tree", req.BaseSHA); err != nil {
		return "", err
	}
	for i, edit := range req.Edits {
		if edit.Delete {
			entry := "0 " + strings.Repeat("0", 40) + "\t" + edit.Path + "\x00"
			if _, err := a.git(ctx, index, strings.NewReader(entry), "update-index", "-z", "--index-info"); err != nil {
				return "", err
			}
			continue
		}
		data, err := readOutput(tree, edit)
		if err != nil {
			return "", err
		}
		oid, err := a.git(ctx, "", bytes.NewReader(data), "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		if _, err := a.git(ctx, index, nil, "update-index", "--add", "--cacheinfo", modes[i], strings.TrimSpace(string(oid)), edit.Path); err != nil {
			return "", err
		}
	}
	newTree, err := a.git(ctx, index, nil, "write-tree")
	if err != nil {
		return "", err
	}
	oldTree, err := a.git(ctx, "", nil, "rev-parse", req.BaseSHA+"^{tree}")
	if err != nil {
		return "", err
	}
	if bytes.Equal(newTree, oldTree) {
		return "", errors.New("candidate has no changes")
	}
	commit, err := a.git(ctx, "", nil, "commit-tree", strings.TrimSpace(string(newTree)), "-p", req.BaseSHA, "-m", msg)
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(commit))
	if !fullSHA.MatchString(sha) {
		return "", errors.New("invalid candidate object id")
	}
	if err := a.completeHandle(ctx, &h, startID, sha); err != nil {
		return "", err
	}
	return sha, nil
}
