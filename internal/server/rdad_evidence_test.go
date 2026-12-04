// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hakobune8/arun/internal/rdad/evidence"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

func fixtureHash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

type fixtureLedger struct {
	rows       map[string]evidence.Record
	loseCommit bool
}

func (l *fixtureLedger) Find(_ context.Context, id string) (evidence.Record, error) {
	r, ok := l.rows[id]
	if !ok {
		return r, sql.ErrNoRows
	}
	return r, nil
}
func (l *fixtureLedger) Intent(ctx context.Context, m *evidence.Manifest, until time.Time) (evidence.Record, error) {
	id := m.Subject.ID()
	if _, ok := l.rows[id]; !ok {
		l.rows[id] = evidence.Record{Manifest: *m, Until: until}
	}
	return l.Find(ctx, id)
}
func (l *fixtureLedger) Register(_ context.Context, id string, from, to evidence.Reference) (evidence.Record, error) {
	r := l.rows[id]
	if r.Current != from && r.Current != to {
		return r, evidence.ErrConflict
	}
	if r.Original.Version == "" {
		r.Original = to
	}
	r.Current = to
	l.rows[id] = r
	if l.loseCommit {
		l.loseCommit = false
		return evidence.Record{}, evidence.ErrPending
	}
	return r, nil
}

type objectName struct{ bucket, id string }
type objectVersion struct {
	ref   evidence.Reference
	raw   []byte
	until time.Time
}
type fixtureObjects struct {
	versions  map[objectName]objectVersion
	loseWrite bool
}

func (o *fixtureObjects) Lookup(ctx context.Context, bucket, id string) (string, error) {
	if v, ok := o.versions[objectName{bucket, id}]; ok {
		return v.ref.Version, nil
	}
	return "", evidence.ErrObjectAbsent
}
func (o *fixtureObjects) Ensure(_ context.Context, bucket, id string, b []byte, until time.Time) (string, error) {
	k := objectName{bucket, id}
	v, ok := o.versions[k]
	if !ok {
		v = objectVersion{evidence.Reference{Bucket: bucket, Version: fmt.Sprint(len(o.versions) + 1)}, append([]byte(nil), b...), until}
		o.versions[k] = v
	}
	if o.loseWrite {
		o.loseWrite = false
		return "", evidence.ErrPending
	}
	return v.ref.Version, nil
}
func (o *fixtureObjects) Read(_ context.Context, id string, ref evidence.Reference, until time.Time) ([]byte, error) {
	v, ok := o.versions[objectName{ref.Bucket, id}]
	if !ok || v.ref != ref || v.until.Before(until) {
		return nil, evidence.ErrConflict
	}
	return v.raw, nil
}
func (o *fixtureObjects) ReadExactRetention(ctx context.Context, id string, ref evidence.Reference, until time.Time) ([]byte, error) {
	if !o.versions[objectName{ref.Bucket, id}].until.Equal(until) {
		return nil, evidence.ErrConflict
	}
	return o.Read(ctx, id, ref, until)
}
func evidenceReceipt(t *testing.T, project, attempt, status string, key ed25519.PrivateKey) (proof evidence.Proof, envelope []byte) {
	t.Helper()
	data := []byte("synthetic result")
	sha := fixtureHash(data)
	conditions := []verify.Condition{{ID: "first", Path: "first.txt", SHA256: sha}, {ID: "second", Path: "second.txt", SHA256: sha}}
	c := verify.Contract{Version: "1", TargetOS: "linux", Conditions: conditions}
	req := verify.Request{Commit: strings.Repeat("a", 40), ExecutionID: "run-" + attempt, AttemptID: attempt, Retry: attempt == "second"}
	id, err := verifylink.JobID(&verifylink.Job{Version: 1, Contract: c, Request: req})
	if err != nil {
		t.Fatal(err)
	}
	contract, _ := verify.ContractDigest(c)
	m := verify.Manifest{Request: req, ContractVersion: c.Version, ContractSHA256: contract, Status: status, ActualOS: "linux", TargetOS: "linux", Verifier: "local-fixture-v1", ObservedAt: time.Unix(1000, 0).UTC()}
	for _, condition := range conditions {
		m.Conditions = append(m.Conditions, verify.ConditionResult{ID: condition.ID, Path: condition.Path, ExpectedSHA256: sha, ArtifactSHA256: sha, Status: verify.Pass})
	}
	if status == verify.Fail {
		m.Conditions[0].Status = verify.Fail
		m.ExitCode = 1
	}
	manifest, _ := json.Marshal(m)
	manifestID := fixtureHash(manifest)
	payload, _ := json.Marshal(verifylink.Payload{Version: 1, JobID: id, Result: verify.Result{Status: status, Manifest: m, ManifestSHA256: manifestID}, Files: map[string][]byte{"manifests/" + manifestID + ".json": manifest, "blobs/" + sha: data}})
	raw, _ := json.Marshal(verifylink.Envelope{Payload: payload, Signature: ed25519.Sign(key, payload)})
	return evidence.Proof{Subject: evidence.Subject{Project: project, Generation: 1, Phase: "phase", WP: "WP-01", Execution: req.ExecutionID, Attempt: req.AttemptID}, Request: req, Contract: c, Signer: hex.EncodeToString(key.Public().(ed25519.PublicKey)), Verification: manifestID}, raw
}

func TestRDADRestoreRequiresOriginalRetentionBeforeSwitch(t *testing.T) {
	ctx := context.Background()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		delta       time.Duration
		unavailable bool
		wantSwitch  bool
	}{
		{name: "equal", wantSwitch: true},
		{name: "shorter", delta: -time.Second},
		{name: "longer", delta: time.Second},
		{name: "longer within the same second", delta: time.Millisecond},
		{name: "unavailable", unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger := &fixtureLedger{rows: map[string]evidence.Record{}}
			objects := &fixtureObjects{versions: map[objectName]objectVersion{}}
			a := &evidence.Archive{Ledger: ledger, Objects: objects, Bucket: "original", RestoreBucket: "restored", Retention: time.Hour}
			p, raw := evidenceReceipt(t, "alpha", "first", verify.Pass, key)
			if err := a.Save(ctx, &p, raw); err != nil {
				t.Fatal(err)
			}
			id := p.Subject.ID()
			original := ledger.rows[id]
			until := original.Until.Add(tc.delta)
			if tc.unavailable {
				until = time.Time{}
			}
			if _, err := objects.Ensure(ctx, "restored", id, raw, until); err != nil {
				t.Fatal(err)
			}

			_, err := a.Restore(ctx, &p, func() error { return nil })
			current := ledger.rows[id]
			if tc.wantSwitch {
				if err != nil || current.Current.Bucket != "restored" || current.Original != original.Original || !current.Until.Equal(original.Until) {
					t.Fatalf("unexpected restored reference: %+v; %v", current, err)
				}
			} else {
				if err == nil || current.Current != original.Original || current.Original != original.Original || !current.Until.Equal(original.Until) {
					t.Fatalf("invalid retention should leave the original reference intact: %+v; %v", current, err)
				}
				if _, err := a.Read(ctx, &p); err != nil {
					t.Fatalf("original is no longer readable: %v", err)
				}
			}
		})
	}
}

func TestRDADArchiveRestartIsolationAndRestore(t *testing.T) {
	ctx := context.Background()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ledger := &fixtureLedger{rows: map[string]evidence.Record{}}
	objects := &fixtureObjects{versions: map[objectName]objectVersion{}}
	fresh := func() *evidence.Archive {
		return &evidence.Archive{Ledger: ledger, Objects: objects, Bucket: "original", RestoreBucket: "restored", Retention: 24 * time.Hour}
	}
	for _, project := range []string{"alpha", "beta"} {
		for i, status := range []string{verify.Fail, verify.Pass} {
			attempt := []string{"first", "second"}[i]
			p, raw := evidenceReceipt(t, project, attempt, status, key)
			if project == "alpha" {
				objects.loseWrite = true
				if err := fresh().Save(ctx, &p, raw); !errors.Is(err, evidence.ErrPending) {
					t.Fatalf("lost PUT: %v", err)
				}
				if _, err := fresh().Read(ctx, &p); !errors.Is(err, evidence.ErrPending) {
					t.Fatalf("unconfirmed version opened: %v", err)
				}
				ledger.loseCommit = true
				pending := ledger.rows[p.Subject.ID()]
				if _, err := fresh().Resume(ctx, &p, &pending); !errors.Is(err, evidence.ErrPending) {
					t.Fatalf("lost DB commit: %v", err)
				}
			}
			if err := fresh().Save(ctx, &p, raw); err != nil {
				t.Fatal(err)
			}
			if err := fresh().Save(ctx, &p, raw); err != nil {
				t.Fatal(err)
			}
			r := ledger.rows[p.Subject.ID()]
			if len(r.Manifest.Members) != 2 || r.Manifest.Members[0].Name == r.Manifest.Members[1].Name {
				t.Fatal("merged distinct artifacts with equal contents")
			}
			var count int
			denyAtSwitch := func() error {
				count++
				if count == 2 {
					return errors.New("permission revoked")
				}
				return nil
			}
			if _, err := fresh().Restore(ctx, &p, denyAtSwitch); err == nil || ledger.rows[p.Subject.ID()].Current != r.Original {
				t.Fatal("switched after revocation")
			}
			for retry := 0; retry < 2; retry++ {
				moved, err := fresh().Restore(ctx, &p, func() error { return nil })
				if err != nil || moved.Original != r.Original || moved.Current.Bucket != "restored" || moved.Current == r.Original {
					t.Fatalf("restore %+v: %v", moved, err)
				}
			}
			payload, err := fresh().Read(ctx, &p)
			if err != nil || payload.Result.Status != status {
				t.Fatalf("read after restore: %v", err)
			}
		}
	}
	if len(ledger.rows) != 4 || len(objects.versions) != 8 {
		t.Fatalf("ledger=%d objects=%d", len(ledger.rows), len(objects.versions))
	}
	p, raw := evidenceReceipt(t, "alpha", "second", verify.Pass, key)
	if err := fresh().Save(ctx, &p, append(raw, ' ')); !errors.Is(err, evidence.ErrConflict) {
		t.Fatalf("conflicting bytes: %v", err)
	}
	old := p
	p.Subject.Generation++
	if _, err := fresh().Read(ctx, &p); err == nil {
		t.Fatal("other generation opened")
	}
	p = old
	p.Contract.Version = "changed"
	if _, err := fresh().Read(ctx, &p); err == nil {
		t.Fatal("changed contract opened")
	}
	p = old
	p.Signer = strings.Repeat("0", 64)
	if _, err := fresh().Read(ctx, &p); err == nil {
		t.Fatal("signer changed")
	}
	p = old
	name := objectName{"restored", p.Subject.ID()}
	v := objects.versions[name]
	for _, kind := range []string{"missing", "version", "hash", "retention"} {
		t.Run(kind, func(t *testing.T) {
			changed := v
			switch kind {
			case "missing":
				delete(objects.versions, name)
			case "version":
				changed.ref.Version = "new"
				objects.versions[name] = changed
			case "hash":
				changed.raw = append([]byte(nil), v.raw...)
				changed.raw[2] ^= 1
				objects.versions[name] = changed
			case "retention":
				changed.until = time.Time{}
				objects.versions[name] = changed
			}
			if _, err := fresh().Read(ctx, &p); err == nil {
				t.Fatal("invalid evidence opened")
			}
			objects.versions[name] = v
		})
	}
	delete(objects.versions, name)
	p.Subject.Project = "beta"
	if _, err := fresh().Read(ctx, &p); err != nil {
		t.Fatal("other project blocked", err)
	}
}

func (l *fixtureLedger) MarkRemoval(_ context.Context, id string, source, current evidence.Reference, state string) error {
	r := l.rows[id]
	if r.Original != source || r.Current != current || current == source || time.Now().Before(r.Until) {
		return evidence.ErrConflict
	}
	r.Removal = state
	l.rows[id] = r
	return nil
}
func (o *fixtureObjects) DeleteExpired(_ context.Context, id string, ref evidence.Reference) error {
	k := objectName{ref.Bucket, id}
	v, ok := o.versions[k]
	if !ok {
		return nil
	}
	if v.ref != ref || time.Now().Before(v.until) {
		return evidence.ErrConflict
	}
	delete(o.versions, k)
	return nil
}

func TestRDADArchiveRemovalIsFencedByVersionRetentionAndAuthority(t *testing.T) {
	ctx := context.Background()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p, raw := evidenceReceipt(t, "alpha", "first", verify.Pass, key)
	ledger := &fixtureLedger{rows: map[string]evidence.Record{}}
	objects := &fixtureObjects{versions: map[objectName]objectVersion{}}
	archive := evidence.Archive{Ledger: ledger, Objects: objects, Bucket: "source", RestoreBucket: "restore", Retention: time.Hour}
	allow := func() error { return nil }
	if err = archive.Save(ctx, &p, raw); err != nil {
		t.Fatal(err)
	}
	id := p.Subject.ID()
	original := ledger.rows[id].Original
	if err = archive.DeleteOriginal(ctx, &p, original.Version, allow); err == nil {
		t.Fatal("deleted active version")
	}
	r, err := archive.Restore(ctx, &p, allow)
	if err != nil {
		t.Fatal(err)
	}
	if err = archive.DeleteOriginal(ctx, &p, r.Original.Version, allow); err == nil {
		t.Fatal("deleted retained version")
	}
	r.Until = time.Now().Add(-time.Hour)
	ledger.rows[id] = r
	if err = archive.DeleteOriginal(ctx, &p, r.Current.Version, allow); err == nil {
		t.Fatal("deleted requested active version")
	}
	if err = archive.DeleteOriginal(ctx, &p, r.Original.Version, allow); err == nil {
		t.Fatal("removed version with extended object retention")
	}
	source := objectName{r.Original.Bucket, id}
	v := objects.versions[source]
	v.until = r.Until
	objects.versions[source] = v
	calls := 0
	if err = archive.DeleteOriginal(ctx, &p, r.Original.Version, func() error {
		calls++
		if calls == 2 {
			return evidence.ErrConflict
		}
		return nil
	}); err == nil {
		t.Fatal("deleted after operator revocation")
	}
	for i := 0; i < 2; i++ {
		if err = archive.DeleteOriginal(ctx, &p, r.Original.Version, allow); err != nil {
			t.Fatal(err)
		}
	}
	if len(objects.versions) != 1 || ledger.rows[id].Removal != "removed" || ledger.rows[id].Current != r.Current {
		t.Fatal("lost active copy or removal record")
	}
	if _, err = archive.Read(ctx, &p); !errors.Is(err, evidence.ErrExpired) {
		t.Fatal("expired read", err)
	}
}
