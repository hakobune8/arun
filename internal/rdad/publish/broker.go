// Package publish moves one authorized ref in an operator-owned disposable bare
// repository. Candidate code never runs here and cannot choose a destination.
package publish

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

const Absent = "0000000000000000000000000000000000000000"

var ErrNotDispatched = errors.New("publication stopped before transport dispatch")

type Grant struct {
	Remote      string `json:"remote"`
	Ref         string `json:"ref"`
	ExpectedOld string `json:"expectedOld"`
}

var alias = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}\.git$`)
var part = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
var sha = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (g Grant) Validate() error {
	if !alias.MatchString(g.Remote) || !sha.MatchString(g.ExpectedOld) || !strings.HasPrefix(g.Ref, "refs/heads/") || len(g.Ref) > 240 {
		return errors.New("invalid local remote, branch or expected object id")
	}
	for _, s := range strings.Split(strings.TrimPrefix(g.Ref, "refs/heads/"), "/") {
		if !part.MatchString(s) || strings.Contains(s, "..") || strings.HasSuffix(s, ".") || strings.HasSuffix(s, ".lock") {
			return errors.New("invalid branch")
		}
	}
	return nil
}

type Observation struct {
	RemoteID string `json:"remoteId"`
	SHA      string `json:"sha"`
}

type Broker struct {
	CandidateGitDir string
	RemoteRoot      string
}

func gitPath() string {
	const clt = "/Library/Developer/CommandLineTools/usr/bin/git"
	if runtime.GOOS == "darwin" {
		if info, err := os.Stat(clt); err == nil && info.Mode().IsRegular() {
			return clt
		}
	}
	return "/usr/bin/git"
}

func command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	git := gitPath()
	fixed := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "gc.auto=0", "-c", "protocol.allow=never", "-c", "protocol.file.allow=always", "-c", "push.followTags=false"}
	cmd := exec.CommandContext(ctx, git, append(fixed, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + filepath.Dir(git) + ":/usr/bin:/bin", "HOME=/dev/null", "LC_ALL=C", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=file"}
	return cmd
}

// Accept the ordinary config emitted by git init --bare. In particular, an
// include, URL rewrite, remote helper or repository-controlled executable is invalid.
func bare(ctx context.Context, dir, publicationRef string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("bare repository path must be absolute")
	}
	f, err := os.Lstat(dir)
	if err != nil || !f.IsDir() {
		return errors.New("bare repository missing or not a real directory")
	}
	cfg := filepath.Join(dir, "config")
	f, err = os.Lstat(cfg)
	if err != nil || !f.Mode().IsRegular() || f.Size() > 4096 {
		return errors.New("invalid bare repository config")
	}
	data, err := command(ctx, dir, "config", "--no-includes", "--file", cfg, "-z", "--list").Output()
	if err != nil {
		return fmt.Errorf("read bare repository config: %w", err)
	}
	hasBare := false
	var hiddenRefs []string
	denyDeletes := false
	for _, entry := range strings.Split(strings.TrimRight(string(data), "\x00"), "\x00") {
		k, v, ok := strings.Cut(entry, "\n")
		if !ok {
			return errors.New("invalid bare config setting")
		}
		switch k {
		case "core.repositoryformatversion":
			if v != "0" {
				return errors.New("unsupported repository format")
			}
		case "core.bare":
			if v != "true" {
				return errors.New("destination is not bare")
			}
			hasBare = true
		case "receive.hiderefs":
			hiddenRefs = append(hiddenRefs, v)
		case "receive.denydeletes":
			if v != "true" || denyDeletes {
				return errors.New("invalid deletion policy")
			}
			denyDeletes = true
		case "core.filemode", "core.ignorecase", "core.precomposeunicode", "core.logallrefupdates":
			if v != "true" && v != "false" {
				return errors.New("invalid bare config flag")
			}
		default:
			return fmt.Errorf("unsupported bare config setting %q", k)
		}
	}
	if !hasBare {
		return errors.New("bare repository required")
	}
	// A protected destination may hide all refs and unhide the granted ref.
	// Preserve order: Git evaluates later hideRefs rules first.
	if denyDeletes || len(hiddenRefs) != 0 {
		if publicationRef == "" || !denyDeletes || !slices.Equal(hiddenRefs, []string{"refs/", "!" + publicationRef}) {
			return errors.New("receive policy does not match publication grant")
		}
	}
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 || (!entry.IsDir() && !entry.Type().IsRegular()) {
			return errors.New("repository contains non-regular data")
		}
		rel, _ := filepath.Rel(dir, path)
		if rel == "commondir" || rel == "gitdir" || rel == "objects/info/alternates" || rel == "objects/info/http-alternates" {
			return errors.New("external repository storage not allowed")
		}
		if strings.HasPrefix(rel, "hooks/") && !strings.HasSuffix(rel, ".sample") {
			return errors.New("active repository hooks not allowed")
		}
		return nil
	})
}

func (b Broker) destination(ctx context.Context, g Grant) (destination, remoteID string, err error) {
	if err := g.Validate(); err != nil {
		return "", "", err
	}
	if !filepath.IsAbs(b.RemoteRoot) || !filepath.IsAbs(b.CandidateGitDir) {
		return "", "", errors.New("dedicated absolute stores required")
	}
	if _, err := privateID(b.RemoteRoot); err != nil {
		return "", "", err
	}
	root, err := filepath.EvalSymlinks(b.RemoteRoot)
	if err != nil {
		return "", "", err
	}
	target := filepath.Join(root, g.Remote)
	ident, err := privateID(target)
	if err != nil {
		return "", "", err
	}
	candidate, err := filepath.EvalSymlinks(b.CandidateGitDir)
	if err != nil {
		return "", "", err
	}
	if candidate == target || strings.HasPrefix(candidate, root+string(os.PathSeparator)) || strings.HasPrefix(root, candidate+string(os.PathSeparator)) {
		return "", "", errors.New("candidate and publication stores must be separate")
	}
	if err := bare(ctx, target, g.Ref); err != nil {
		return "", "", err
	}
	if err := bare(ctx, b.CandidateGitDir, ""); err != nil {
		return "", "", err
	}
	// Local branch names can also be symbolic refs. The grant authorizes only
	// the named reference; following one into a different branch is not allowed.
	loose := filepath.Join(target, filepath.FromSlash(g.Ref))
	if f, err := os.Lstat(loose); err == nil {
		if !f.Mode().IsRegular() || f.Size() > 128 {
			return "", "", errors.New("invalid branch reference")
		}
		raw, err := os.ReadFile(loose)
		if err != nil || !sha.MatchString(strings.TrimSpace(string(raw))) {
			return "", "", errors.New("publication requires a direct branch reference")
		}
	} else if !os.IsNotExist(err) {
		return "", "", err
	}
	return target, ident, nil
}

func (b Broker) Observe(ctx context.Context, g Grant) (Observation, error) {
	dir, id, err := b.destination(ctx, g)
	if err != nil {
		return Observation{}, err
	}
	data, err := command(ctx, b.CandidateGitDir, "ls-remote", "--refs", "--", dir, g.Ref).Output()
	if err != nil {
		return Observation{}, fmt.Errorf("compare local remote ref: %w", err)
	}
	if len(data) == 0 {
		return Observation{RemoteID: id, SHA: Absent}, nil
	}
	oid, name, ok := strings.Cut(strings.TrimSuffix(string(data), "\n"), "\t")
	if !ok || !sha.MatchString(oid) || name != g.Ref {
		return Observation{}, errors.New("unexpected remote reference response")
	}
	return Observation{RemoteID: id, SHA: oid}, nil
}

func (b Broker) Push(ctx context.Context, g Grant, remoteID, commit string, lease *os.File, guard func() error) error {
	if !sha.MatchString(commit) || commit == Absent || commit == g.ExpectedOld || lease == nil || guard == nil {
		return errors.New("invalid publication fence")
	}
	dir, id, err := b.destination(ctx, g)
	if err != nil {
		return err
	}
	if id != remoteID {
		return errors.New("dedicated remote identity changed")
	}
	expected := g.ExpectedOld
	if expected == Absent {
		expected = ""
	}
	cmd := command(ctx, b.CandidateGitDir, "push", "--porcelain", "--no-verify", "--force-with-lease="+g.Ref+":"+expected, "--", dir, commit+":"+g.Ref)
	// On Unix, flock belongs to the open file description. A surviving git push
	// holds this lease even if the calling controller process is killed.
	cmd.ExtraFiles = []*os.File{lease}
	if err := guard(); err != nil {
		return errors.Join(ErrNotDispatched, err)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(ErrNotDispatched, err)
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("local compare-and-swap push: %w", err)
	}
	return nil
}
