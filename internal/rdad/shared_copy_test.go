// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

// Exercise the offline boundary with synthetic local phases. The operator's
// version inventory and the post-checkpoint journal live outside the backup.
func TestSharedStoppedCopyAndRestore(t *testing.T) {
	ctx := context.Background()
	m, source, key := controlInput(t)
	policy := &ImportPolicy{Key: source.Key}
	inventory := map[string]string{}
	for i := range m.Projects {
		in := &m.Projects[i]
		id := in.Registration.ID
		c, plan := gateFixture(t)
		c.ProjectID = id
		in.Registration.Plan = c.PlanDigest()
		if err := policy.AddPlan(id, &plan, 0); err != nil {
			t.Fatal(err)
		}
		st, err := c.Start(ctx, "start")
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			answer := gateAnswer(st, "first", "approve")
			if _, err = c.Decide(ctx, plan.Owner, answer); err != nil {
				t.Fatal(err)
			}
		}
		hash := st.Work["first"].Attempts[0].Verification.ManifestSHA256
		inventory[id] = hash
		in.Proofs = map[string]string{hash: "version-" + id}
		in.Phase, err = os.ReadFile(filepath.Join(c.dir, "phase.json"))
		if err != nil {
			t.Fatal(err)
		}
	}
	policy.Verify = func(_ context.Context, id string, generation int64, hash, version string) error {
		if generation != 1 || inventory[id] != hash || version != "version-"+id {
			return ErrConflict
		}
		return nil
	}
	pending := Send{ID: "previous", Project: "one", Kind: "model", Generation: 1, Digest: strings.Repeat("a", 64), Reserve: 3}
	m.Projects[0].Pending = []Send{pending}
	live := &controlFixture{}
	w := controlWriter(t, live)
	m.Projects[1].Proofs[inventory["two"]] = "version-one"
	if _, err := stageCopy(w, m, policy, key); !errors.Is(err, ErrConflict) || len(live.raw) != 0 {
		t.Fatal("cross-project proof or partial import", err)
	}
	m.Projects[1].Proofs[inventory["two"]] = "version-two"
	digest, err := stageCopy(w, m, policy, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.ActivateForHost(ctx, digest, "github.com"); err != nil {
		t.Fatal(err)
	}
	for i := range m.Projects {
		in := &m.Projects[i]
		c := policy.Controllers[in.Registration.ID]
		c.dir = rdadtest.PrivateTempDir(t) // Local controller locks only.
		if err = c.BindRegistration(w, &in.Registration); err != nil {
			t.Fatal(err)
		}
		st, e := c.Snapshot()
		if e != nil {
			t.Fatal(e)
		}
		original, e := c.decodePhase(in.Phase, 1)
		if e != nil || !reflect.DeepEqual(st.Events, original.Events) || st.Ledger != original.Ledger || !reflect.DeepEqual(st.Requests, original.Requests) {
			t.Fatal("lost audit, decision or balance", e)
		}
	}
	allow := func(time.Time, int64, int64) bool { return true }
	if err = w.ConsumeSend(ctx, &pending, allow); !errors.Is(err, ErrPending) {
		t.Fatal("pending replay", err)
	}
	charge := pending
	charge.ID = "new"
	if err = w.ConsumeSend(ctx, &charge, allow); !errors.Is(err, ErrBusy) {
		t.Fatal("reservation lost", err)
	}
	charge.Reserve = 2
	issue := Send{ID: "ticket", Project: "one", Kind: "issue", Generation: 1, Digest: strings.Repeat("b", 64)}
	backup := append([]byte(nil), live.raw...)
	for _, op := range []*Send{&issue, &charge} {
		if err = w.ConsumeSend(ctx, op, allow); err != nil {
			t.Fatal(err)
		}
	}
	beforeDecision, err := w.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c := policy.Controllers["one"]
	st, err := c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	answer := gateAnswer(st, "first", "approve")
	if _, err = c.Decide(ctx, c.plan.Owner, answer); !errors.Is(err, ErrConflict) {
		t.Fatal("accepted without independent proof", err)
	}
	c.CheckEvidence = func(ctx context.Context, _ verify.Contract, _ verify.Request, hash string) error {
		return policy.Verify(ctx, c.ProjectID, 1, hash, m.Projects[0].Proofs[hash])
	}
	if _, err = c.Decide(ctx, c.plan.Owner, answer); err != nil {
		t.Fatal(err)
	}
	journal, err := w.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if journal["one"] == beforeDecision["one"] || journal["two"] != beforeDecision["two"] {
		t.Fatal("decision not isolated in checkpoint")
	}
	restored := controlWriter(t, &controlFixture{raw: backup})
	if err = restored.ReconcileRestore(ctx, digest, "github.com", journal); !errors.Is(err, ErrPending) {
		t.Fatal("unmatched restore", err)
	}
	for _, op := range []*Send{&issue, &charge} {
		if err = restored.ConsumeSend(ctx, op, allow); !errors.Is(err, ErrPending) {
			t.Fatal("replayed", op.Kind, err)
		}
	}
	issue.Project = "two"
	if err = restored.ConsumeSend(ctx, &issue, allow); err != nil {
		t.Fatal("unaffected registration", err)
	}
}
