// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	_ "github.com/lib/pq"
)

// Model transaction rollback, expiry and a lost commit acknowledgment.
type controlFixture struct {
	mu            sync.Mutex
	now, deadline time.Time
	epoch         int64
	holder        string
	raw           []byte
	offline, lost bool
}

func (f *controlFixture) acquire(_ context.Context, id string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.offline || f.now.Before(f.deadline) {
		return 0, ErrFenced
	}
	f.epoch++
	f.holder = id
	f.deadline = f.now.Add(15 * time.Second)
	return f.epoch, nil
}

func (f *controlFixture) update(ctx context.Context, id string, e int64, fn func(*controlData, time.Time) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.offline || id != f.holder || f.epoch != e || !f.now.Before(f.deadline) {
		return ErrFenced
	}
	var d controlData
	if f.raw != nil {
		if err := json.Unmarshal(f.raw, &d); err != nil {
			return err
		}
	}
	if err := fn(&d, f.now); err != nil {
		return err
	}
	raw, err := json.Marshal(&d)
	if err != nil {
		return err
	}
	f.raw = raw
	f.deadline = f.now.Add(15 * time.Second)
	if f.lost {
		f.lost = false
		return context.DeadlineExceeded
	}
	return nil
}

func controlWriter(t *testing.T, b sharedBackend) *Writer {
	t.Helper()
	w, err := acquireWriter(context.Background(), b, "pod")
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func controlInput(t *testing.T) (*Migration, *ImportPolicy, ed25519.PrivateKey) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := &Migration{Source: "2.0.0", ID: "copy", Slots: 1}
	policy := &ImportPolicy{Key: pub, Controllers: map[string]*Controller{}}
	for i, id := range []string{"one", "two"} {
		plan := testPlan()
		c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &plan, fixtureBuild, passVerify)
		c.ProjectID = id
		policy.Controllers[id] = c
		repo := int64(i + 1)
		registry, err := json.Marshal(map[string]any{"version": 1, "generations": []any{map[string]any{"id": id, "repositoryId": repo, "generation": 1, "state": "active"}}})
		if err != nil {
			t.Fatal(err)
		}
		m.Projects = append(m.Projects, ImportProject{Registration: Registration{ID: id, Plan: c.planSHA, Repository: repo, Installation: 7, Generation: 1, Registry: registry, SendLimit: 5}})
	}
	return m, policy, key
}

func stageCopy(w *Writer, m *Migration, p *ImportPolicy, key ed25519.PrivateKey) (string, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return w.Stage(context.Background(), raw, ed25519.Sign(key, raw), p)
}

func provision(t *testing.T, w *Writer) *ImportPolicy {
	t.Helper()
	m, p, key := controlInput(t)
	digest, err := stageCopy(w, m, p, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Activate(context.Background(), digest); err != nil {
		t.Fatal(err)
	}
	for _, c := range p.Controllers {
		if err := c.BindShared(w, 1); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func TestSharedPhase(t *testing.T) {
	ctx := context.Background()
	f := &controlFixture{}
	w := controlWriter(t, f)
	p := provision(t, w)
	c := p.Controllers["one"]
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Events) == 0 || len(st.Work["first"].Attempts) != 1 || st.Ledger.Spent == 0 {
		t.Fatal("missing assignment or settlement")
	}
	if _, err = os.Stat(filepath.Join(c.dir, "phase.json")); !os.IsNotExist(err) {
		t.Fatal("local fallback")
	}
	old, err := c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if err = c.save(st); err != nil {
		t.Fatal(err)
	}
	if err = c.save(old); !errors.Is(err, ErrConflict) {
		t.Fatal("stale revision", err)
	}
	f.offline = true
	if _, err = c.Snapshot(); err == nil {
		t.Fatal("accepted without database")
	}
	f.offline = false
	f.now = f.deadline
	next := controlWriter(t, f)
	if err = c.save(st); !errors.Is(err, ErrFenced) {
		t.Fatal("old writer", err)
	}
	other := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "new"), &c.plan, fixtureBuild, passVerify)
	other.ProjectID = "one"
	if err = other.BindShared(next, 1); err != nil {
		t.Fatal(err)
	}
	got, err := other.Snapshot()
	if err != nil || len(got.Events) != len(st.Events) || got.Ledger != st.Ledger {
		t.Fatal("failover", err)
	}
}

func TestSharedSend(t *testing.T) {
	f := &controlFixture{}
	w := controlWriter(t, f)
	provision(t, w)
	exerciseSend(t, w, f)
}

func exerciseSend(t *testing.T, w *Writer, f *controlFixture) {
	t.Helper()
	ctx := context.Background()
	allow := func(_ time.Time, repo, installation int64) bool { return repo == 1 && installation == 7 }
	in := Send{ID: "op", Project: "one", Generation: 1, Digest: strings.Repeat("a", 64), Kind: "model", Reserve: 4}
	prior, err := w.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if f != nil {
		f.lost = true
	}
	err = w.ConsumeSend(ctx, &in, allow)
	if f != nil && !errors.Is(err, context.DeadlineExceeded) || f == nil && err != nil {
		t.Fatal(err)
	}
	// No network call occurred. A subsequent owner has no proof of that.
	if f != nil {
		f.now = f.deadline
		old := w
		w = controlWriter(t, f)
		if !errors.Is(old.Renew(ctx), ErrFenced) {
			t.Fatal("stale writer")
		}
	}
	if !errors.Is(w.ConsumeSend(ctx, &in, allow), ErrPending) {
		t.Fatal("replayed")
	}
	other := in
	other.ID = "other"
	if !errors.Is(w.ConsumeSend(ctx, &other, allow), ErrBusy) {
		t.Fatal("lost reservation")
	}
	other = in
	other.Digest = strings.Repeat("b", 64)
	if !errors.Is(w.ConsumeSend(ctx, &other, allow), ErrConflict) {
		t.Fatal("collision")
	}
	if err = w.SettleSend(ctx, &in, other.Digest, 1); err != nil {
		t.Fatal(err)
	}
	after, err := w.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(w.RestoreCheck(ctx, prior), ErrPending) {
		t.Fatal("restore gap accepted")
	}
	if !errors.Is(w.ConsumeSend(ctx, &in, allow), ErrPending) {
		t.Fatal("gap reopened")
	}
	if err = w.RestoreCheck(ctx, after); err != nil {
		t.Fatal(err)
	}
	in.ID = "new"
	if err = w.ConsumeSend(ctx, &in, allow); err != nil {
		t.Fatal(err)
	}
}

func TestSharedMigration(t *testing.T) {
	ctx := context.Background()
	w := controlWriter(t, &controlFixture{})
	m, p, key := controlInput(t)
	c := p.Controllers["one"]
	st, err := c.Start(ctx, "original")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	part := &m.Projects[0]
	part.Phase = raw
	part.Proofs = map[string]string{}
	for _, work := range st.Work {
		for i := range work.Attempts {
			if v := work.Attempts[i].Verification; v != nil {
				part.Proofs[v.ManifestSHA256] = "version"
			}
		}
	}
	if len(part.Proofs) == 0 {
		t.Fatal("expected verified phase")
	}
	if _, err = stageCopy(w, m, p, key); err == nil {
		t.Fatal("missing verifier")
	}
	p.Verify = func(_ context.Context, id string, g int64, hash, version string) error {
		if id != "one" || g != 1 || version != "version" || part.Proofs[hash] != version {
			return ErrConflict
		}
		return nil
	}
	digest, err := stageCopy(w, m, p, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Checkpoint(ctx); !errors.Is(err, ErrFenced) {
		t.Fatal("premature activation")
	}
	if err = w.Activate(ctx, digest); err != nil {
		t.Fatal(err)
	}
	if again, err := stageCopy(w, m, p, key); err != nil || again != digest {
		t.Fatal("replay", err)
	}
	m.Slots++
	if _, err = stageCopy(w, m, p, key); !errors.Is(err, ErrConflict) {
		t.Fatal("replaced", err)
	}
	if _, err = w.Stage(ctx, raw, make([]byte, 64), p); !errors.Is(err, ErrForbidden) {
		t.Fatal("unsigned input")
	}
}

// Explicit opt-in only. A single session owns a temporary table and drops
// it on disconnect. No production schema or permanent DDL is needed.
func TestSharedPostgres17(t *testing.T) {
	dsn := os.Getenv("ARUN_V06_ISOLATED_DSN")
	if dsn == "" {
		t.Skip("V-06 requires a dedicated PostgreSQL 17 session")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("open V-06 database")
	}
	defer db.Close()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal("connect to isolated V-06 database")
	}
	defer conn.Close()
	var version int
	if conn.QueryRowContext(ctx, "SHOW server_version_num").Scan(&version) != nil || version/10000 != 17 {
		t.Fatal("expected PostgreSQL 17")
	}
	if _, err = conn.ExecContext(ctx, "SET search_path=pg_temp;"+strings.Replace(SharedSchema, "CREATE TABLE", "CREATE TEMP TABLE", 1)); err != nil {
		t.Fatal(err)
	}
	w := controlWriter(t, postgresControl{conn})
	policy := provision(t, w)
	if _, err := policy.Controllers["one"].Start(ctx, "start"); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireWriter(ctx, postgresControl{conn}, "standby"); !errors.Is(err, ErrFenced) {
		t.Fatal("overlap", err)
	}
	if _, err := conn.ExecContext(ctx, "UPDATE pg_temp.arun_control_v1 SET deadline=clock_timestamp()"); err != nil {
		t.Fatal(err)
	}
	next, err := acquireWriter(ctx, postgresControl{conn}, "standby")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Renew(ctx); !errors.Is(err, ErrFenced) {
		t.Fatal("old generation", err)
	}
	exerciseSend(t, next, nil)
}

func TestSharedConcurrentAuthority(t *testing.T) {
	ctx := context.Background()
	f := &controlFixture{}
	w := controlWriter(t, f)
	provision(t, w)
	until := f.now.Add(time.Minute)
	if err := w.BeginLogin(ctx, "nonce", until); err != nil {
		t.Fatal(err)
	}
	if err := w.IssueSession(ctx, "cookie", until); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(f.raw), "cookie") || strings.Contains(string(f.raw), "nonce") {
		t.Fatal("raw credential persisted")
	}
	if _, err := acquireWriter(ctx, f, "other"); !errors.Is(err, ErrFenced) {
		t.Fatal("overlapping writers")
	}
	compete := func(fn func() error, denied error) {
		t.Helper()
		results := make(chan error, 8)
		for i := 0; i < cap(results); i++ {
			go func() { results <- fn() }()
		}
		wins := 0
		for i := 0; i < cap(results); i++ {
			err := <-results
			if err == nil {
				wins++
			} else if !errors.Is(err, denied) {
				t.Fatal(err)
			}
		}
		if wins != 1 {
			t.Fatalf("commits=%d", wins)
		}
	}
	compete(func() error { return w.ConsumeLogin(ctx, "nonce") }, ErrForbidden)
	in := Send{ID: "op", Project: "one", Generation: 1, Digest: strings.Repeat("a", 64), Kind: "issue"}
	allow := func(time.Time, int64, int64) bool { return true }
	compete(func() error { return w.ConsumeSend(ctx, &in, allow) }, ErrPending)
	f.now = f.deadline
	next := controlWriter(t, f)
	if err := next.CheckSession(ctx, "cookie", true); err != nil {
		t.Fatal(err)
	}
	if err := next.CheckSession(ctx, "cookie", false); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	in.Generation++
	if err := next.ConsumeSend(ctx, &in, allow); !errors.Is(err, ErrFenced) {
		t.Fatal(err)
	}
}

func TestSharedCapacityAndHandoff(t *testing.T) {
	ctx := context.Background()
	f := &controlFixture{}
	w := controlWriter(t, f)
	p := provision(t, w)
	a, b := p.Controllers["one"], p.Controllers["two"]
	created := make(chan struct{})
	release := make(chan struct{})
	signal := sync.OnceFunc(func() { close(created) })
	a.build = func(ctx context.Context, req native.Request) (string, error) {
		signal()
		<-release
		return fixtureBuild(ctx, req)
	}
	result := make(chan error, 1)
	go func() { _, err := a.Start(ctx, "first"); result <- err }()
	select {
	case <-created:
	case err := <-result:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("worker timeout")
	}
	if _, err := b.Start(ctx, "second"); !errors.Is(err, ErrBusy) {
		t.Errorf("capacity=%v", err)
	}
	queued, err := b.Snapshot()
	if err != nil || queued.Operations["second"].Handle == "" || len(queued.Work["first"].Attempts) != 0 || queued.Ledger.Reserved != 0 {
		t.Errorf("missing durable queue or premature assignment: %v", err)
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if _, err := b.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := b.Snapshot()
	if err != nil || len(st.Work["first"].Attempts) != 1 {
		t.Fatal("duplicate attempt", err)
	}
}

func TestSharedRestoreGap(t *testing.T) {
	ctx := context.Background()
	f := &controlFixture{}
	w := controlWriter(t, f)
	p := provision(t, w)
	before := append([]byte(nil), f.raw...)
	op := Send{ID: "charge", Kind: "model", Digest: strings.Repeat("d", 64), Project: "one", Generation: 1, Reserve: 3}
	allow := func(time.Time, int64, int64) bool { return true }
	if err := w.ConsumeSend(ctx, &op, allow); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Controllers["one"].Start(ctx, "decision"); err != nil {
		t.Fatal(err)
	}
	journal, err := w.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// An isolated restore loses a possible send and a committed phase.
	backup := &controlFixture{raw: before}
	restored := controlWriter(t, backup)
	if err := restored.RestoreCheck(ctx, journal); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	if err := restored.ConsumeSend(ctx, &op, allow); !errors.Is(err, ErrPending) {
		t.Fatal("replayed", err)
	}
	op.Project = "two"
	if err := restored.ConsumeSend(ctx, &op, allow); err != nil {
		t.Fatal("unrelated registration", err)
	}
}

func TestSharedMigrationTamper(t *testing.T) {
	ctx := context.Background()
	w := controlWriter(t, &controlFixture{})
	m, p, key := controlInput(t)
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(key, raw)
	m.Projects[1].Registration.Plan = strings.Repeat("0", 64)
	changed, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Stage(ctx, changed, sig, p); !errors.Is(err, ErrForbidden) {
		t.Fatal("changed input accepted", err)
	}
	if _, err = stageCopy(w, m, p, key); !errors.Is(err, ErrInvalid) {
		t.Fatal("plan replacement accepted", err)
	}
	if _, err = w.Stage(ctx, raw, sig, p); err != nil {
		t.Fatal("partial import", err)
	}
}

func TestSharedInterruptedDispatch(t *testing.T) {
	ctx := context.Background()
	f := &controlFixture{}
	w := controlWriter(t, f)
	p := provision(t, w)
	c := p.Controllers["one"]
	c.build = func(context.Context, native.Request) (string, error) {
		f.mu.Lock()
		f.now = f.deadline
		f.mu.Unlock()
		return strings.Repeat("a", 40), nil
	}
	if _, err := c.Start(ctx, "crash"); !errors.Is(err, ErrFenced) {
		t.Fatal("late submission", err)
	}
	next := controlWriter(t, f)
	other := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "replacement"), &c.plan, fixtureBuild, passVerify)
	other.ProjectID = c.ProjectID
	if err := other.BindShared(next, 1); err != nil {
		t.Fatal(err)
	}
	st, err := other.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	a := latest(st.Work["first"])
	if a == nil || a.CandidateSHA != "" || st.Ledger.Reserved != 3 {
		t.Fatal("uncertain worker released")
	}
	if err := other.checkSharedDispatch(ctx, a.ID, st.sharedRevision); !errors.Is(err, ErrFenced) {
		t.Fatal("successor authorized old delivery", err)
	}
	if err := c.checkSharedDispatch(ctx, a.ID, st.sharedRevision); !errors.Is(err, ErrFenced) {
		t.Fatal("old writer authorized delivery", err)
	}
	if err := other.claimShared(ctx, a.ID, st.sharedRevision); !errors.Is(err, ErrPending) {
		t.Fatal("reassignment", err)
	}
}

func TestWP07Rebind(t *testing.T) {
	ctx := context.Background()
	w := controlWriter(t, &controlFixture{})
	provision(t, w)
	const first = `{"version":1,"generations":[{"id":"new","repositoryId":33,"generation":1,"state":"active"}]}`
	const closed = `{"version":1,"generations":[{"id":"new","repositoryId":33,"generation":1,"state":"unlinked"}`
	const second = closed + `,{"id":"new","repositoryId":33,"generation":2,"state":"active"`
	plan := testPlan()
	grant := &InitialGrant{Phase: "phase-b", Plan: &plan, EvidenceGeneration: 2, Expires: plan.Expires}
	if err := w.LinkRegistry(ctx, "new", 33, 7, []byte(first), plan.Expires); err != nil {
		t.Fatal(err)
	}
	off, on, bound := []byte(closed+"]}"), []byte(second+"}]}"), []byte(second+`,"legacyProjectId":"phase-b"}]}`)
	if err := w.SaveRegistry(ctx, "new", 1, []byte(first), off); err != nil {
		t.Fatal(err)
	}
	if err := w.SaveRegistry(ctx, "new", 1, off, on); err != nil {
		t.Fatal(err)
	}
	if r, ok, err := w.Registry(ctx, 33); err != nil || !ok || r.Plan != "" || r.Generation != 2 {
		t.Fatal("unsafe relink", err)
	}
	if w.SaveStart(ctx, "new", 1, on, bound, grant) == nil {
		t.Fatal("stale generation")
	}
	if err := w.SaveStart(ctx, "new", 2, on, bound, grant); err != nil {
		t.Fatal(err)
	}
	plan.Budget++
	if !errors.Is(w.SaveStart(ctx, "new", 2, bound, bound, grant), ErrConflict) {
		t.Fatal("plan substitution")
	}
}
