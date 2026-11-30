package native

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

type Observation struct {
	Accepted     bool
	Started      bool
	Terminal     bool
	CandidateSHA string
	ChangedFiles int64
	KnownUsage   bool
}

type handleRecord struct {
	ID        string `json:"id"`
	Binding   string `json:"binding"`
	Base      string `json:"base"`
	Attempt   int    `json:"attempt"`
	State     string `json:"state"`
	Candidate string `json:"candidate,omitempty"`
}

func handleRefs(id string) (handle, execution string) {
	sum := sha256.Sum256([]byte(id))
	key := hex.EncodeToString(sum[:])
	return "refs/rdad/handles/" + key, "refs/rdad/executions/" + key
}

func recordFor(req Request) *handleRecord {
	data, _ := json.Marshal(req)
	sum := sha256.Sum256(data)
	return &handleRecord{ID: req.ExecutionID, Binding: hex.EncodeToString(sum[:]), Base: req.BaseSHA, Attempt: req.Attempt, State: "accepted"}
}

// Prepare initializes the dedicated store before accepting the first phase. An
// observer never implicitly recreates a missing store or treats failed Git I/O as absence.
func (a Adapter) Prepare(ctx context.Context) error {
	if !filepath.IsAbs(a.StoreDir) {
		return errors.New("absolute native store required")
	}
	if err := os.MkdirAll(a.StoreDir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(a.StoreDir)
	if err != nil {
		return err
	}
	if !info.IsDir() || !protectedfs.Private(a.StoreDir, info) {
		return errors.New("native store must be a private directory")
	}
	_, err = os.Lstat(a.GitDir())
	if os.IsNotExist(err) {
		if _, err = gitOutput(gitCommand(ctx, nil, "init", "--bare", "--template=", "--initial-branch=main", a.GitDir()), nil); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return a.healthy(ctx)
}

func (a Adapter) healthy(ctx context.Context) error {
	if !filepath.IsAbs(a.StoreDir) {
		return errors.New("absolute native store required")
	}
	for _, path := range []string{a.StoreDir, a.GitDir(), filepath.Join(a.GitDir(), "objects"), filepath.Join(a.GitDir(), "refs")} {
		f, err := os.Lstat(path)
		if err != nil {
			return err
		}
		checkAccess := protectedfs.WriteProtected
		if path == a.StoreDir {
			checkAccess = protectedfs.Private
		}
		if !f.IsDir() || !checkAccess(path, f) {
			return errors.New("invalid native store")
		}
	}
	bare, err := a.git(ctx, "", nil, "rev-parse", "--is-bare-repository")
	if err != nil {
		return err
	}
	if string(bare) != "true\n" {
		return errors.New("invalid native Git store")
	}
	return nil
}

func (a Adapter) readRef(ctx context.Context, ref string) (string, error) {
	// A quiet rev-parse error is ambiguous. Enumerate the precise ref and reject
	// warnings (for example a broken ref), as well as unexpected descendants.
	cmd := gitCommand(ctx, nil, "--git-dir", a.GitDir(), "for-each-ref", "--format=%(refname) %(objectname)", ref)
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	if diagnostic.Len() != 0 {
		return "", errors.New("native ref could not be read reliably")
	}
	if len(out) == 0 {
		return "", nil
	}
	name, oid, ok := strings.Cut(strings.TrimSuffix(string(out), "\n"), " ")
	if !ok || name != ref || !fullSHA.MatchString(oid) {
		return "", errors.New("invalid native ref")
	}
	return oid, nil
}

func (a Adapter) readHandle(ctx context.Context, id string) (handleRecord, string, error) {
	ref, _ := handleRefs(id)
	oid, err := a.readRef(ctx, ref)
	if err != nil || oid == "" {
		return handleRecord{}, oid, err
	}
	raw, err := a.git(ctx, "", nil, "cat-file", "blob", oid)
	if err != nil {
		return handleRecord{}, "", err
	}
	var h handleRecord
	if len(raw) > 2048 || json.Unmarshal(raw, &h) != nil || h.ID != id || len(h.Binding) != 64 || !fullSHA.MatchString(h.Base) || h.Attempt < 1 || h.State != "accepted" && h.State != "started" && h.State != "stopped" {
		return handleRecord{}, "", errors.New("invalid native handle binding")
	}
	if _, err := hex.DecodeString(h.Binding); err != nil {
		return handleRecord{}, "", errors.New("invalid handle binding digest")
	}
	return h, oid, nil
}

func (a Adapter) handleBlob(ctx context.Context, h *handleRecord) (string, error) {
	raw, _ := json.Marshal(h)
	blob, err := a.git(ctx, "", bytes.NewReader(raw), "-c", "core.fsync=loose-object,reference", "hash-object", "-w", "--stdin")
	if err != nil {
		return "", err
	}
	oid := strings.TrimSpace(string(blob))
	if !fullSHA.MatchString(oid) {
		return "", errors.New("invalid handle blob id")
	}
	return oid, nil
}

func (a Adapter) saveHandle(ctx context.Context, h *handleRecord, old string) (string, error) {
	ref, _ := handleRefs(h.ID)
	oid, err := a.handleBlob(ctx, h)
	if err != nil {
		return "", err
	}
	if old == "" {
		old = strings.Repeat("0", 40)
	}
	_, err = a.git(ctx, "", nil, "-c", "core.fsync=loose-object,reference", "update-ref", ref, oid, old)
	return oid, err
}

// Bind the completed handle and its candidate in a single Git reference transaction.
func (a Adapter) completeHandle(ctx context.Context, h *handleRecord, started, commit string) error {
	completed := *h
	completed.State, completed.Candidate = "stopped", commit
	done, err := a.handleBlob(ctx, &completed)
	if err != nil {
		return err
	}
	handle, execution := handleRefs(h.ID)
	updates := "start\ncreate " + execution + " " + commit + "\nupdate " + handle + " " + done + " " + started + "\nprepare\ncommit\n"
	_, err = a.git(ctx, "", strings.NewReader(updates), "-c", "core.fsync=loose-object,reference", "update-ref", "--stdin")
	return err
}

func (a Adapter) acceptHandle(ctx context.Context, want *handleRecord) (handleRecord, string, error) {
	h, oid, err := a.readHandle(ctx, want.ID)
	if err != nil {
		return h, oid, err
	}
	if oid == "" {
		oid, err = a.saveHandle(ctx, want, "")
		if err == nil {
			return *want, oid, nil
		}
		// A concurrent duplicate may have created the exact same binding.
		h, oid, err = a.readHandle(ctx, want.ID)
		if err != nil {
			return h, oid, err
		}
	}
	if oid == "" || h.Binding != want.Binding || h.Base != want.Base || h.Attempt != want.Attempt {
		return h, oid, errors.New("execution ID already bound to another native request")
	}
	return h, oid, nil
}

func (a Adapter) inspect(ctx context.Context, h *handleRecord) (Observation, error) {
	out := Observation{Accepted: true, Started: h.State != "accepted", Terminal: h.State == "stopped"}
	_, ref := handleRefs(h.ID)
	sha, err := a.readRef(ctx, ref)
	if err != nil {
		return Observation{}, err
	}
	if h.Candidate != "" && (h.State != "stopped" || h.Candidate != sha || !fullSHA.MatchString(h.Candidate)) {
		return Observation{}, errors.New("terminal native handle and candidate ref disagree")
	}
	if sha == "" {
		return out, nil
	}
	metadata, err := a.git(ctx, "", nil, "show", "--no-patch", "--format=%P%n%B", sha)
	if err != nil {
		return Observation{}, err
	}
	if strings.TrimSpace(string(metadata)) != h.Base+"\nARUN Native "+h.Binding {
		return Observation{}, errors.New("candidate ref differs from durable execution binding")
	}
	paths, err := a.git(ctx, "", nil, "diff-tree", "--no-renames", "--no-commit-id", "--name-only", "-r", "-z", h.Base, sha)
	if err != nil {
		return Observation{}, err
	}
	count := bytes.Count(paths, []byte{0})
	if count < 1 || count > 64 {
		return Observation{}, errors.New("unexpected changed file count")
	}
	out.Started, out.Terminal, out.CandidateSHA, out.KnownUsage, out.ChangedFiles = true, true, sha, true, int64(count)
	return out, nil
}

// ObserveHandle is read-only. A dispatch without a confirmed subprocess exit or
// candidate ref stays indeterminate; a missing PID is never a usage measurement.
func (a Adapter) ObserveHandle(ctx context.Context, id string) (Observation, error) {
	if id == "" || len(id) > 256 {
		return Observation{}, errors.New("invalid execution ID")
	}
	if err := a.healthy(ctx); err != nil {
		return Observation{}, err
	}
	h, oid, err := a.readHandle(ctx, id)
	if err != nil {
		return Observation{}, err
	}
	if oid == "" {
		_, ref := handleRefs(id)
		sha, err := a.readRef(ctx, ref)
		if err != nil {
			return Observation{}, err
		}
		if sha != "" {
			return Observation{}, fmt.Errorf("existing native ref %s requires replay of its approved binding", sha)
		}
		return Observation{}, nil
	}
	return a.inspect(ctx, &h)
}
