// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
)

func TestWP07Operator(t *testing.T) {
	ctx := context.Background()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := newIssueFixture(t)
	order := controlOrder{Action: "stage", Host: "github.com", Expires: time.Now().Add(time.Hour), PublicKey: pub, Plans: map[string]*operatorPlan{}}
	m := rdad.Migration{Source: "2.0.0", ID: "migration", Slots: 1}
	for _, repo := range []int64{10, 20} {
		cfg, _ := recoveryConfig(t)
		c, e := f.s.rdadController(cfg)
		if e != nil {
			t.Fatal(e)
		}
		rec, e := f.s.readRemoteRecord(repo)
		if e != nil {
			t.Fatal(e)
		}
		registry, e := json.Marshal(rec)
		if e != nil {
			t.Fatal(e)
		}
		id := f.s.remoteID(repo)
		order.Plans[id] = &operatorPlan{Plan: cfg.Plan}
		m.Projects = append(m.Projects, rdad.ImportProject{Registration: rdad.Registration{ID: id, Repository: repo, Installation: repo + 10, Generation: 1, Plan: c.PlanDigest(), Registry: registry}})
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	order.Digest = fmt.Sprintf("%x", sha256.Sum256(raw))
	order.Signature = ed25519.Sign(key, raw)
	db := sql.OpenDB(&electionConn{})
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, e := order.run(ctx, db, "activate", nil); e == nil {
		t.Fatal("stage order activated")
	}
	if _, e := order.run(ctx, db, "stage", append(raw, ' ')); e == nil {
		t.Fatal("tampered input accepted")
	}
	for i := 0; i < 2; i++ {
		if got, e := order.run(ctx, db, "stage", raw); e != nil || got != order.Digest {
			t.Fatal("stage", e)
		}
	}
	order.Action = "checkpoint"
	if _, e := order.run(ctx, db, "checkpoint", nil); e == nil {
		t.Fatal("premature checkpoint")
	}
	order.Action = "activate"
	if _, e := order.run(ctx, db, "activate", nil); e != nil {
		t.Fatal(e)
	}
	order.Action = "checkpoint"
	result, err := order.run(ctx, db, "checkpoint", nil)
	if err != nil {
		t.Fatal(err)
	}
	hashes := result.(map[string]string)
	if len(hashes) != 2 {
		t.Fatal("checkpoint incomplete")
	}
	order.Action = "restore-check"
	check := func(want error) {
		t.Helper()
		journal, e := json.Marshal(map[string]any{"Kind": "arun-restore-v1", "Digest": order.Digest, "Projects": hashes})
		if e != nil {
			t.Fatal(e)
		}
		order.Signature = ed25519.Sign(key, journal)
		if _, e = order.run(ctx, db, order.Action, journal); !errors.Is(e, rdad.ErrConflict) {
			t.Fatal("unpinned journal", e)
		}
		order.JournalSHA256 = fmt.Sprintf("%x", sha256.Sum256(journal))
		if _, e = order.run(ctx, db, order.Action, journal); !errors.Is(e, want) {
			t.Fatal(e)
		}
	}
	check(nil)
	delete(hashes, "github-10")
	check(rdad.ErrPending)
	fresh := []byte(`{"Kind":"arun-gitea-new-v1","ID":"fresh","Origin":"https://git.invalid","Slots":1}`)
	order.Action = "new-gitea"
	order.Host = "https://git.invalid"
	order.Digest = fmt.Sprintf("%x", sha256.Sum256(fresh))
	order.Signature = ed25519.Sign(key, fresh)
	if _, e := order.run(ctx, db, order.Action, fresh); !errors.Is(e, rdad.ErrConflict) {
		t.Fatal("overwrote migration", e)
	}
	second := sql.OpenDB(&electionConn{})
	defer second.Close()
	if _, e := order.run(ctx, second, order.Action, fresh); e != nil {
		t.Fatal(e)
	}
}
