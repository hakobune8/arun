//go:build darwin || linux

package publish

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGuardedPublication(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := command(ctx, dir, args...)
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME=operator", "GIT_AUTHOR_EMAIL=operator@example.invalid", "GIT_COMMITTER_NAME=operator", "GIT_COMMITTER_EMAIL=operator@example.invalid")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	remotes := filepath.Join(root, "remotes")
	if err := os.Mkdir(remotes, 0o700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "candidate.git")
	dest := filepath.Join(remotes, "pilot.git")
	for _, d := range []string{src, dest} {
		git(root, "init", "--bare", "--template=", d)
		if err := os.Chmod(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tree := git(src, "mktree")
	old := git(src, "commit-tree", tree, "-m", "old")
	next := git(src, "commit-tree", tree, "-p", old, "-m", "next")
	const ref = "refs/heads/pilot/integration"
	const other = "refs/heads/existing"
	git(src, "push", "--", dest, old+":"+ref, old+":"+other)
	baseline, err := os.ReadFile(filepath.Join(dest, "config"))
	if err != nil {
		t.Fatal(err)
	}
	policy := "[receive]\n hideRefs = refs/\n hideRefs = !" + ref + "\n denyDeletes = true\n"
	set := func(dir string, base []byte, rules string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "config"), append(append([]byte{}, base...), rules...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	set(dest, baseline, policy)
	b := Broker{CandidateGitDir: src, RemoteRoot: remotes}
	grant := Grant{Remote: "pilot.git", Ref: ref, ExpectedOld: old}
	obs, err := b.Observe(ctx, grant)
	if err != nil || obs.SHA != old {
		t.Fatalf("observe: %+v %v", obs, err)
	}
	lease, err := os.CreateTemp(root, "lease")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err = b.Push(ctx, grant, obs.RemoteID, next, lease, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	obs, err = b.Observe(ctx, grant)
	if err != nil || obs.SHA != next {
		t.Fatalf("after push: %+v %v", obs, err)
	}
	if err := command(ctx, src, "push", "--", dest, next+":"+other).Run(); err == nil {
		t.Fatal("hidden ref updated")
	}
	if git(dest, "rev-parse", other) != old {
		t.Fatal("unrelated branch moved")
	}
	for _, bad := range []string{
		strings.Replace(policy, "!"+ref, "!"+other, 1),
		strings.Replace(policy, "refs/\n hideRefs = !"+ref, "!"+ref+"\n hideRefs = refs/", 1),
		strings.Replace(policy, "denyDeletes = true", "denyDeletes = false", 1),
		strings.Replace(policy, "hideRefs = refs/", "hideRefs = !refs/", 1),
		policy + " hideRefs = !refs/heads/other\n",
	} {
		set(dest, baseline, bad)
		if _, err = b.Observe(ctx, grant); err == nil {
			t.Fatalf("accepted incompatible policy %q", bad)
		}
	}
	set(dest, baseline, policy)
	srcConfig, err := os.ReadFile(filepath.Join(src, "config"))
	if err != nil {
		t.Fatal(err)
	}
	set(src, srcConfig, policy)
	if _, err = b.Observe(ctx, grant); err == nil {
		t.Fatal("accepted receive policy in candidate")
	}
}
