//go:build darwin || linux

package rdad

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/publish"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

// stoppedReply returns no broker receipt after the real Git side effect. Only a
// child test binary can enter the pause; no server or product hook is exposed.
type stoppedReply struct {
	publish.Broker
	marker string
}

func (b stoppedReply) Push(ctx context.Context, g publish.Grant, remote, sha string, lease *os.File, guard func() error) error {
	if err := b.Broker.Push(ctx, g, remote, sha, lease, guard); err != nil {
		return err
	}
	if err := os.WriteFile(b.marker, []byte("ref moved"), 0o600); err != nil {
		return err
	}
	for {
		time.Sleep(time.Second)
	}
}

func publicationGit(t *testing.T, dir, input string, args ...string) string {
	t.Helper()
	exe := "/usr/bin/git"
	if runtime.GOOS == "darwin" {
		if _, err := os.Stat("/Library/Developer/CommandLineTools/usr/bin/git"); err == nil {
			exe = "/Library/Developer/CommandLineTools/usr/bin/git"
		}
	}
	cmd := exec.Command(exe, append([]string{"-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0"}, args...)...) // #nosec G204 -- fixed Git paths and arguments from synthetic test cases.
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + filepath.Dir(exe) + ":/usr/bin:/bin", "HOME=/dev/null", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file", "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=test@invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=test@invalid"}
	cmd.Stdin = strings.NewReader(input)
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, data)
	}
	return strings.TrimSpace(string(data))
}

func TestPublicationCrashAfterRealPush(t *testing.T) {
	if dir := os.Getenv("ARUN_TEST_PUBLICATION_CHILD"); dir != "" {
		planBytes, err := os.ReadFile(filepath.Join(dir, "plan.json"))
		if err != nil {
			t.Fatal(err)
		}
		var p Plan
		if err := json.Unmarshal(planBytes, &p); err != nil {
			t.Fatal(err)
		}
		c := fixtureController(t, filepath.Join(dir, "phase"), &p, fixtureBuild, passVerify)
		c.Publisher = stoppedReply{publish.Broker{CandidateGitDir: filepath.Join(dir, "candidate.git"), RemoteRoot: filepath.Join(dir, "remotes")}, filepath.Join(dir, "pushed")}
		if _, err = c.Publish(context.Background(), "send", "first"); err != nil {
			t.Fatal(err)
		}
		t.Fatal("interrupted broker unexpectedly returned")
	}
	for _, third := range []bool{false, true} {
		t.Run(fmt.Sprintf("concurrent-change-%t", third), func(t *testing.T) {
			dir := rdadtest.PrivateTempDir(t)
			source := filepath.Join(dir, "candidate.git")
			remotes := filepath.Join(dir, "remotes")
			dest := filepath.Join(remotes, "fixture.git")
			for _, path := range []string{source, remotes, dest} {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			publicationGit(t, dir, "", "init", "--bare", "--template=", source)
			publicationGit(t, dir, "", "init", "--bare", "--template=", dest)
			tree := publicationGit(t, source, "", "mktree")
			candidate := publicationGit(t, source, "", "commit-tree", tree, "-m", "candidate")
			outsider := publicationGit(t, source, "", "commit-tree", tree, "-m", "other writer")
			grant := PublicationGrant{Remote: "fixture.git", Ref: "refs/heads/review", ExpectedOld: publish.Absent}
			p := testPlan()
			p.Packages = p.Packages[:1]
			p.Packages[0].Publication = &grant
			p.Operations = append(p.Operations, "publish", "decide")
			raw, _ := json.Marshal(p)
			if err := os.WriteFile(filepath.Join(dir, "plan.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			c := fixtureController(t, filepath.Join(dir, "phase"), &p, func(context.Context, native.Request) (string, error) { return candidate, nil }, passVerify)
			broker := publish.Broker{CandidateGitDir: source, RemoteRoot: remotes}
			c.Publisher = broker
			ctx := context.Background()
			st, err := c.Start(ctx, "start")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = c.Publish(ctx, "before-acceptance", "first"); err == nil {
				t.Fatal("published before required acceptance")
			}
			if _, err = c.Decide(ctx, "owner", gateAnswer(st, "first", "approve")); err != nil {
				t.Fatal(err)
			}
			child := exec.Command(os.Args[0], "-test.run=^TestPublicationCrashAfterRealPush$") // #nosec G204 -- restart this test binary with a fixed test selector.
			child.Env = append(os.Environ(), "ARUN_TEST_PUBLICATION_CHILD="+dir)
			log, err := os.Create(filepath.Join(dir, "child.log"))
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			child.Stdout, child.Stderr = log, log
			if err = child.Start(); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() { finished <- child.Wait() }()
			t.Cleanup(func() {
				if err := child.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
					t.Errorf("stop publication child: %v", err)
				}
			})
			deadline := time.After(15 * time.Second)
			for {
				if _, err = os.Stat(filepath.Join(dir, "pushed")); err == nil {
					break
				}
				select {
				case e := <-finished:
					data, _ := os.ReadFile(log.Name())
					t.Fatalf("child exited before push: %v %s", e, data)
				case <-deadline:
					t.Fatal("timed out waiting for external ref")
				case <-time.After(5 * time.Millisecond):
				}
			}
			first, err := broker.Observe(ctx, grant)
			if err != nil || first.SHA != candidate {
				t.Fatalf("real ref: %v %v", first, err)
			}
			if err := child.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := <-finished; err == nil {
				t.Fatal("expected killed process")
			}
			if third {
				publicationGit(t, source, "", "push", "--force", dest, outsider+":"+grant.Ref)
			}
			restored := fixtureController(t, filepath.Join(dir, "phase"), &p, fixtureBuild, passVerify)
			restored.Publisher = broker
			st, err = restored.Pump(ctx)
			if err != nil {
				t.Fatal(err)
			}
			before := gateCount(st, "publication_dispatch")
			st, err = restored.Publish(ctx, "send", "first")
			if third && !errors.Is(err, ErrConflict) || !third && err != nil {
				t.Fatal(err)
			}
			want, refSHA := "published", candidate
			if third {
				want, refSHA = "conflict", outsider
			}
			seen, err := broker.Observe(ctx, grant)
			if err != nil {
				t.Fatal(err)
			}
			pub := st.Work["first"].Publications["send"]
			if pub.Status != want || seen.SHA != refSHA || pub.ObservedSHA != refSHA || before != 1 || gateCount(st, "publication_dispatch") != 1 {
				t.Fatalf("unexpected recovery %+v actual %+v", pub, seen)
			}
			if third {
				requireConflictRecovery(t, pub, grant, outsider, p.Owner)
			} else if pub.Recovery != nil {
				t.Fatalf("published record has conflict instructions: %+v", pub)
			}
		})
	}
}

type delayedPublication struct {
	ref        string
	dispatches int
}

func (d *delayedPublication) Observe(context.Context, publish.Grant) (publish.Observation, error) {
	return publish.Observation{RemoteID: "test-private-store", SHA: d.ref}, nil
}
func (d *delayedPublication) Push(_ context.Context, _ publish.Grant, _, _ string, _ *os.File, guard func() error) error {
	if err := guard(); err != nil {
		return err
	}
	d.dispatches++
	return nil
}

func requireConflictRecovery(t *testing.T, pub *Publication, g PublicationGrant, observed, owner string) {
	t.Helper()
	if pub == nil || pub.Status != "conflict" || pub.PublicationGrant != g || pub.ObservedSHA != observed ||
		pub.Recovery == nil || pub.Recovery.Owner != owner || !strings.Contains(pub.Recovery.ResumeCondition, "new publication grant") ||
		!strings.Contains(pub.Recovery.ResumeCondition, "expected old commit") {
		t.Fatalf("missing observed target or recovery action: %+v", pub)
	}
}

func TestPublicationConflictReadbackForLegacyLedger(t *testing.T) {
	p := testPlan()
	g := PublicationGrant{Remote: "fixture.git", Ref: "refs/heads/review", ExpectedOld: publish.Absent}
	p.Packages[0].Publication = &g
	required := true
	p.Packages[0].HumanGate = &required
	p.Operations = append(p.Operations, "publish", "decide")
	p.Delegates = []Delegation{
		{WP: "first", Actor: "reviewer", Operations: []string{"view"}, Expires: p.Expires},
		{WP: "second", Actor: "other", Operations: []string{"view"}, Expires: p.Expires},
	}
	c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, fixtureBuild, passVerify)
	b := &delayedPublication{ref: strings.Repeat("e", 40)}
	c.Publisher = b
	ctx := context.Background()
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Decide(ctx, p.Owner, gateAnswer(st, "first", "approve")); err != nil {
		t.Fatal(err)
	}
	st, err = c.Publish(ctx, "send", "first")
	if !errors.Is(err, ErrConflict) || b.dispatches != 0 {
		t.Fatalf("expected conflict before dispatch: %v, %d dispatches", err, b.dispatches)
	}
	pub := st.Work["first"].Publications["send"]
	requireConflictRecovery(t, pub, g, b.ref, p.Owner)
	// The historical ledger contains the broker's observation and no recovery fields.
	pub.Recovery = nil
	if err := c.save(st); err != nil {
		t.Fatal(err)
	}
	ledgerPath := filepath.Join(c.dir, "phase.json")
	before, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{p.Owner, "reviewer", "other"} {
		view, err := c.View(ctx, actor)
		if err != nil {
			t.Fatal(err)
		}
		if actor == "other" {
			if view.Work["first"] != nil {
				t.Fatal("publication escaped the authorized work package")
			}
			continue
		}
		requireConflictRecovery(t, view.Work["first"].Publications["send"], g, b.ref, p.Owner)
	}
	after, err := os.ReadFile(ledgerPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("reading legacy publication rewrote its history: %v", err)
	}
}

func TestUnknownPublicationObservedAfterRevocation(t *testing.T) {
	p := testPlan()
	p.Packages = p.Packages[:1]
	p.Operations = append(p.Operations, "publish", "decide")
	p.Packages[0].Publication = &PublicationGrant{Remote: "fixture.git", Ref: "refs/heads/fixture", ExpectedOld: publish.Absent}
	c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "state"), &p, fixtureBuild, passVerify)
	b := &delayedPublication{ref: publish.Absent}
	c.Publisher = b
	ctx := context.Background()
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Decide(ctx, "owner", gateAnswer(st, "first", "approve")); err != nil {
		t.Fatal(err)
	}
	st, err = c.Publish(ctx, "send", "first")
	if !errors.Is(err, ErrConflict) || st.Work["first"].Publications["send"].Status != "unknown" {
		t.Fatalf("expected uncertainty: %v %v", st, err)
	}
	p.Revoked = true
	c.CurrentPlan = func() (Plan, error) { return p, nil }
	// A late observation is admissible even though no new effect may be dispatched.
	b.ref = st.Work["first"].Attempts[0].CandidateSHA
	if _, err = c.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if st.Work["first"].Publications["send"].Status != "published" || b.dispatches != 1 {
		t.Fatalf("late observation lost or duplicated: %+v", st)
	}
}

func TestLocalPublishGrantAndConcurrentRef(t *testing.T) {
	good := publish.Grant{Remote: "fixture.git", Ref: "refs/heads/test", ExpectedOld: publish.Absent}
	for _, bad := range []string{"https://host/example.git", "../fixture.git", "file:///tmp/fixture.git", "/tmp/fixture.git", "ext::helper"} {
		g := good
		g.Remote = bad
		if g.Validate() == nil {
			t.Fatal("non-local remote alias accepted", bad)
		}
	}
	dir := rdadtest.PrivateTempDir(t)
	src := filepath.Join(dir, "src.git")
	root := filepath.Join(dir, "remotes")
	dest := filepath.Join(root, good.Remote)
	for _, p := range []string{src, root, dest} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	publicationGit(t, dir, "", "init", "--bare", "--template=", src)
	publicationGit(t, dir, "", "init", "--bare", "--template=", dest)
	tree := publicationGit(t, src, "", "mktree")
	old := publicationGit(t, src, "", "commit-tree", tree, "-m", "old")
	desired := publicationGit(t, src, "", "commit-tree", tree, "-m", "desired")
	other := publicationGit(t, src, "", "commit-tree", tree, "-m", "someone else")
	publicationGit(t, src, "", "push", dest, old+":"+good.Ref)
	good.ExpectedOld = old
	b := publish.Broker{CandidateGitDir: src, RemoteRoot: root}
	ctx := context.Background()
	before, err := b.Observe(ctx, good)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := lockWriter(filepath.Join(dir, "lease"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	err = b.Push(ctx, good, before.RemoteID, desired, lock, func() error {
		publicationGit(t, src, "", "push", "--force", dest, other+":"+good.Ref)
		return nil
	})
	if err == nil {
		t.Fatal("Git CAS overwrote a concurrent change")
	}
	after, err := b.Observe(ctx, good)
	if err != nil || after.SHA != other {
		t.Fatalf("other writer ref lost: %+v %v", after, err)
	}
}
