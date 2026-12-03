package verify

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/hakobune8/arun/internal/rdad/gittool"
)

// All commands and options are fixed by the verifier. No filters, hooks,
// revisions from refs, text conversion or worktree files enter observations.
type gitSource struct{ repo string }

type boundedBuffer struct {
	data bytes.Buffer
	max  int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.max-b.data.Len() {
		return 0, errors.New("git output exceeded bound")
	}
	return b.data.Write(p)
}
func (s gitSource) git(ctx context.Context, limit int, args ...string) ([]byte, error) {
	base := []string{"--no-pager", "--literal-pathspecs", "-C", s.repo}
	// #nosec G204 -- callers supply fixed Git operations, validated object IDs and literal paths after "--".
	cmd := exec.CommandContext(ctx, gittool.CommandName(), append(base, args...)...)
	cmd.Env = []string{"LANG=C", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0"}
	if root := os.Getenv("SystemRoot"); root != "" {
		cmd.Env = append(cmd.Env, "SystemRoot="+root)
	}
	output := &boundedBuffer{max: limit}
	cmd.Stdout = output
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return output.data.Bytes(), nil
}

func (s gitSource) prepare(ctx context.Context, commit string) (string, error) {
	version, err := s.git(ctx, 128, "--version")
	if err != nil {
		return "", errors.New("protected Git tool unavailable")
	}
	tool := strings.TrimSpace(string(version))
	bare, err := s.git(ctx, 16, "rev-parse", "--is-bare-repository")
	if err != nil {
		return tool, errors.New("source repository unavailable")
	}
	flag := "--show-toplevel"
	if strings.TrimSpace(string(bare)) == "true" {
		flag = "--absolute-git-dir"
	}
	root, err := s.git(ctx, 8192, "rev-parse", flag)
	if err != nil {
		return tool, errors.New("source repository root unavailable")
	}
	actual, err := filepath.EvalSymlinks(strings.TrimSuffix(strings.TrimSuffix(string(root), "\n"), "\r"))
	if err != nil || actual != s.repo {
		return tool, errors.New("source must be the specified repository root")
	}
	oid, err := s.git(ctx, 80, "rev-parse", "--verify", commit+"^{commit}")
	if err != nil || strings.TrimSpace(string(oid)) != commit {
		return tool, errors.New("exact candidate commit unavailable")
	}
	kind, err := s.git(ctx, 32, "cat-file", "-t", commit)
	if err != nil || string(kind) != "commit\n" {
		return tool, errors.New("exact candidate commit unavailable")
	}
	return tool, nil
}

func (s gitSource) artifact(ctx context.Context, commit, path string, remaining int) (data []byte, status, reason string) {
	entry, err := s.git(ctx, 2048, "ls-tree", "-z", "--full-tree", commit, "--", path)
	if err != nil {
		return nil, Blocked, "candidate tree unavailable"
	}
	if len(entry) == 0 {
		return nil, Fail, "required artifact missing"
	}
	if entry[len(entry)-1] != 0 {
		return nil, Blocked, "invalid Git tree response"
	}
	fields, name, ok := strings.Cut(string(entry[:len(entry)-1]), "\t")
	if !ok || name != path {
		return nil, Fail, "required artifact has no exact tree entry"
	}
	meta := strings.Split(fields, " ")
	if len(meta) != 3 || !gitID.MatchString(meta[2]) {
		return nil, Blocked, "invalid Git object metadata"
	}
	if (meta[0] != "100644" && meta[0] != "100755") || meta[1] != "blob" {
		return nil, Fail, "required artifact is not a regular Git blob"
	}
	raw, err := s.git(ctx, 32, "cat-file", "-s", meta[2])
	if err != nil {
		return nil, Blocked, "artifact object unavailable"
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || n < 0 {
		return nil, Blocked, "invalid artifact size"
	}
	if n == 0 {
		return nil, Fail, "required artifact is empty"
	}
	if n > maxBlob || n > int64(remaining) {
		return nil, Blocked, "artifact exceeds verifier input limit"
	}
	data, err = s.git(ctx, int(n), "cat-file", "blob", meta[2])
	if err != nil || len(data) != int(n) {
		return nil, Blocked, "could not read exact artifact object"
	}
	return data, Pass, ""
}
