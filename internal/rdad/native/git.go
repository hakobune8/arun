package native

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// Adapter's directories are configured by the controller. The worker never receives them.
type Adapter struct {
	SourceRepo string
	StoreDir   string
}

func (a Adapter) GitDir() string { return filepath.Join(a.StoreDir, "candidates.git") }

func gitEnv() []string {
	return []string{"PATH=/usr/bin:/bin", "HOME=/dev/null", "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_LITERAL_PATHSPECS=1",
		"GIT_AUTHOR_NAME=ARUN Native", "GIT_AUTHOR_EMAIL=native@arun.invalid",
		"GIT_COMMITTER_NAME=ARUN Native", "GIT_COMMITTER_EMAIL=native@arun.invalid",
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z"}
}

func gitBinary() string {
	const clt = "/Library/Developer/CommandLineTools/usr/bin/git"
	if runtime.GOOS == "darwin" {
		if info, err := os.Stat(clt); err == nil && info.Mode().IsRegular() {
			return clt
		}
	}
	return "/usr/bin/git"
}

func gitCommand(ctx context.Context, moreEnv []string, args ...string) *exec.Cmd {
	fixed := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "commit.gpgSign=false", "-c", "gc.auto=0", "-c", "protocol.allow=never"}
	cmd := exec.CommandContext(ctx, gitBinary(), append(fixed, args...)...)
	cmd.Env = append(gitEnv(), moreEnv...)
	return cmd
}

func gitOutput(cmd *exec.Cmd, input io.Reader) ([]byte, error) {
	cmd.Stdin = input
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", cmd.Args[len(cmd.Args)-1], err)
	}
	return out, nil
}

func (a Adapter) git(ctx context.Context, index string, input io.Reader, args ...string) ([]byte, error) {
	var env []string
	if index != "" {
		env = []string{"GIT_INDEX_FILE=" + index}
	}
	return gitOutput(gitCommand(ctx, env, append([]string{"--git-dir", a.GitDir()}, args...)...), input)
}

// Import the base's reachable objects into our own store. pack-objects reads through
// a temporary alternate, using only the private repository's configuration. No clone,
// checkout, filter, credential helper, hook, or program from the source is invoked.
func (a Adapter) ensureBase(ctx context.Context, sha string) error {
	if kind, err := a.git(ctx, "", nil, "cat-file", "-t", sha); err == nil {
		if string(kind) != "commit\n" {
			return errors.New("base must identify a commit")
		}
		return nil
	}
	out, err := gitOutput(gitCommand(ctx, nil, "-C", a.SourceRepo, "rev-parse", "--path-format=absolute", "--git-path", "objects"), nil)
	if err != nil {
		return err
	}
	objdir := strings.TrimSuffix(string(out), "\n")
	if !filepath.IsAbs(objdir) || strings.ContainsAny(objdir, ":\n\r\"") {
		return errors.New("unsupported object directory")
	}
	pack := gitCommand(ctx, []string{"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + objdir}, "--git-dir", a.GitDir(), "pack-objects", "--stdout", "--revs")
	pack.Stdin = strings.NewReader(sha + "\n")
	stream, err := pack.StdoutPipe()
	if err != nil {
		return err
	}
	defer stream.Close()
	if err := pack.Start(); err != nil {
		return err
	}
	_, copyErr := a.git(ctx, "", stream, "index-pack", "--max-input-size=268435456", "--stdin")
	stream.Close()
	packErr := pack.Wait()
	if copyErr != nil {
		return copyErr
	}
	if packErr != nil {
		return fmt.Errorf("import base objects: %w", packErr)
	}
	kind, err := a.git(ctx, "", nil, "cat-file", "-t", sha)
	if err != nil {
		return err
	}
	if string(kind) != "commit\n" {
		return errors.New("base must identify a commit")
	}
	return nil
}

var treeEntry = regexp.MustCompile("^([0-7]{6}) (tree|blob|commit) ([0-9a-f]{40})\t")

func (a Adapter) project(ctx context.Context, scratch, sha string, edits []Edit) ([]string, error) {
	modes := make([]string, len(edits))
	total := int64(0)
	for i, edit := range edits {
		modes[i] = "100644"
		parts := strings.Split(edit.Path, "/")
		for part := range parts {
			name := strings.Join(parts[:part+1], "/")
			out, err := a.git(ctx, "", nil, "ls-tree", "-z", sha, "--", name)
			if err != nil {
				return nil, err
			}
			if len(out) == 0 {
				if edit.Delete {
					return nil, errors.New("deletion requires an existing regular blob")
				}
				break
			}
			m := treeEntry.FindSubmatch(out)
			if m == nil {
				return nil, errors.New("invalid base tree entry")
			}
			mode := string(m[1])
			if part < len(parts)-1 {
				if mode != "040000" {
					return nil, errors.New("parent must be a tree")
				}
				continue
			}
			if mode != "100644" && mode != "100755" {
				return nil, errors.New("edit target must be a regular file")
			}
			modes[i] = mode
			oid := string(m[3])
			sz, err := a.git(ctx, "", nil, "cat-file", "-s", oid)
			if err != nil {
				return nil, err
			}
			n, err := strconv.ParseInt(strings.TrimSpace(string(sz)), 10, 64)
			if err != nil || n < 0 || n > maxContent-total {
				return nil, errors.New("base projection exceeds size limit")
			}
			total += n
			if edit.Delete {
				continue
			} // deletion is applied only in the trusted index
			data, err := a.git(ctx, "", nil, "cat-file", "blob", oid)
			if err != nil {
				return nil, err
			}
			path := filepath.Join(scratch, name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return nil, err
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				return nil, err
			}
		}
	}
	return modes, nil
}

func readOutput(root string, edit Edit) ([]byte, error) {
	p := root
	for _, name := range strings.Split(edit.Path, "/") {
		p = filepath.Join(p, name)
		info, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("worker output contains a symbolic link")
		}
		if p == filepath.Join(root, edit.Path) && (!info.Mode().IsRegular() || info.Size() != int64(len(edit.Content))) {
			return nil, errors.New("worker output is missing, not regular, or of unexpected size")
		}
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(data, []byte(edit.Content)) {
		return nil, errors.New("worker output differs from approved edit")
	}
	return data, nil
}
