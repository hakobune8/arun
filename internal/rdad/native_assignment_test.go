// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/rdadtest"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func TestNativeAssignmentUnsupported(t *testing.T) {
	for _, target := range []string{"windows", "darwin"} {
		t.Run(target, func(t *testing.T) {
			p := testPlan()
			wp := &p.Packages[0]
			wp.Contract.TargetOS = target
			wp.Capabilities = []string{"engine:native", "worker:fixture", "os:" + target}
			c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, fixtureBuild, passVerify)
			adapter := &browserTestAdapter{check: c.CheckDispatch}
			c.Adapters = map[string]ExecutionAdapter{"native": adapter}
			st, err := c.Start(context.Background(), "start")
			if err != nil {
				t.Fatal(err)
			}
			w := st.Work[wp.ID]
			if w.State != "blocked" || !strings.Contains(w.Reason, "unsupported Native OS: "+target) || len(w.Attempts) != 0 || st.Ledger.Reserved != 0 || len(adapter.jobs) != 0 || assignments(st, wp.ID) != 0 {
				t.Fatalf("reason=%q attempts=%d reservations=%d grants=%d jobs=%d", w.Reason, len(w.Attempts), st.Ledger.Reserved, assignments(st, wp.ID), len(adapter.jobs))
			}
		})
	}
}

func assignments(st *State, wp string) int {
	count := 0
	for i := range st.Events {
		e := &st.Events[i]
		if e.WP == wp && e.Action == "reserve_and_dispatch" {
			count++
		}
	}
	return count
}

func TestNativeAssignmentCapacity(t *testing.T) {
	t.Run("serial", func(t *testing.T) { exerciseNativeCapacity(t, false) })
	t.Run("browser", func(t *testing.T) { exerciseNativeCapacity(t, true) })
}

func exerciseNativeCapacity(t *testing.T, browser bool) {
	ctx := context.Background()
	p := testPlan()
	p.Packages[1].DependsOn = nil
	p.Operations = append(p.Operations, "reassign")
	for i := range p.Packages {
		wp := &p.Packages[i]
		wp.Contract.TargetOS = "linux"
		wp.Capabilities = []string{"worker:fixture"}
	}
	// Permit overlapping work in the scheduler. Only the first WP needs a browser.
	if browser {
		p.Packages[0].Capabilities = append(p.Packages[0].Capabilities, "browser:firefox")
	}
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	adapter := &browserTestAdapter{}
	reopen := func() *Controller {
		c := fixtureController(t, dir, &p, fixtureBuild, passVerify)
		adapter.check = c.CheckDispatch
		c.Adapters = map[string]ExecutionAdapter{"native": adapter}
		return c
	}
	c := reopen()
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	w := st.Work["second"]
	if w.BlockedKind != "native_capacity" || w.Reason != "waiting for Native capacity" || len(w.Attempts) != 0 || assignments(st, w.ID) != 0 || len(adapter.jobs) != 1 || st.Ledger.Reserved != 3 {
		t.Fatalf("reason=%q jobs=%d reserved=%d", w.Reason, len(adapter.jobs), st.Ledger.Reserved)
	}
	c = reopen()
	if err = c.DriveGranted(ctx); err != nil || len(adapter.jobs) != 1 {
		t.Fatal("duplicate after restart", err)
	}
	first := latest(st.Work["first"])
	if _, err = c.Reassign(ctx, "replace", "first", first.ID, first.Generation, "pending"); !errors.Is(err, ErrConflict) || len(adapter.jobs) != 1 {
		t.Fatal("live slot reassigned", err)
	}
	units := int64(1)
	if _, err = c.Observe(ctx, "end", "first", WorkerObservation{ExecutionID: first.ID, Generation: first.Generation, Terminal: true, CandidateSHA: strings.Repeat("c", 40), Units: &units}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = c.DriveGranted(ctx); err != nil {
			t.Fatal(err)
		}
	}
	st, err = c.Snapshot()
	if err != nil || len(adapter.jobs) != 2 || adapter.jobs[1].WP != "second" || assignments(st, "second") != 1 || st.Ledger.Reserved != 3 {
		t.Fatal("lost or duplicate assignment after release", err)
	}
}

func TestNativeAssignmentBinding(t *testing.T) {
	ctx := context.Background()
	p := testPlan()
	wp := &p.Packages[0]
	wp.Capabilities = []string{"worker:fixture"}
	c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, fixtureBuild, passVerify)
	adapter := &browserTestAdapter{check: c.CheckDispatch}
	c.Adapters = map[string]ExecutionAdapter{"native": adapter}
	current := true
	c.NativeProjectCurrent = func() bool { return current }
	st, err := c.Start(ctx, "start")
	if err != nil || len(adapter.jobs) != 1 {
		t.Fatal("assignment missing", err)
	}
	job := adapter.jobs[0]
	current = false
	if err = c.CheckDispatch(ctx, job); !errors.Is(err, ErrForbidden) {
		t.Fatal("stale project accepted", err)
	}
	current = true
	bad := job
	bad.Request.BaseSHA = strings.Repeat("a", 40)
	if err = c.CheckDispatch(ctx, bad); !errors.Is(err, ErrConflict) {
		t.Fatal("different base accepted", err)
	}
	bad = job
	contract := wp.Contract
	contract.Version = "other"
	bad.ContractSHA256, err = verify.ContractDigest(contract)
	if err != nil || !errors.Is(c.CheckDispatch(ctx, bad), ErrConflict) {
		t.Fatal("different contract accepted", err)
	}
	if err = c.CheckDispatch(ctx, job); err != nil {
		t.Fatal(err)
	}
	latest(st.Work[wp.ID]).BaseSHA = strings.Repeat("a", 40)
	if err = c.save(st); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Snapshot(); !errors.Is(err, ErrConflict) {
		t.Fatal("modified reservation restored", err)
	}
}

func TestNativeAssignmentGenerationDuringVerify(t *testing.T) {
	p := testPlan()
	current := true
	c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, fixtureBuild, func(ctx context.Context, contract verify.Contract, in verify.Request) (verify.Result, error) {
		current = false
		return passVerify(ctx, contract, in)
	})
	c.NativeProjectCurrent = func() bool { return current }
	st, err := c.Start(context.Background(), "start")
	if err != nil {
		t.Fatal(err)
	}
	w := st.Work["first"]
	if w.State != "blocked" || w.Reason != nativeGenerationChanged || len(st.Requests) != 0 || len(st.Work["second"].Attempts) != 0 {
		t.Fatal("stale generation promoted")
	}
}
