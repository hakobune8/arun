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

type browserTestAdapter struct {
	jobs  []Dispatch
	check func(context.Context, Dispatch) error
}

func (*browserTestAdapter) Check(Package, verify.Contract) error { return nil }
func (h *browserTestAdapter) Start(ctx context.Context, j Dispatch) error { //nolint:gocritic // WorkerAdapter owns its dispatched job value.
	if err := h.check(ctx, j); err != nil {
		return err
	}
	h.jobs = append(h.jobs, j)
	return nil
}
func (*browserTestAdapter) Observe(_ context.Context, _ string, a Attempt) (WorkerObservation, error) { //nolint:gocritic // Match the WorkerAdapter observation callback.
	return WorkerObservation{ExecutionID: a.ID, Generation: a.Generation}, nil
}

func TestBrowserLeaseAcrossRestartCancelAndVerifier(t *testing.T) {
	ctx := context.Background()
	p := testPlan()
	p.Operations = append(p.Operations, "cancel", "reassign")
	p.Packages[1].DependsOn = nil
	for i := range p.Packages {
		p.Packages[i].Capabilities = []string{"engine:codex", "browser:firefox"}
	}
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	adapter := &browserTestAdapter{}
	pendingVerify := true
	reopen := func() *Controller {
		c := fixtureController(t, dir, &p, fixtureBuild, func(ctx context.Context, contract verify.Contract, r verify.Request) (verify.Result, error) {
			if pendingVerify {
				return verify.Result{}, ErrVerifierPending
			}
			return passVerify(ctx, contract, r)
		})
		c.Adapters = map[string]ExecutionAdapter{"codex": adapter}
		adapter.check = c.CheckDispatch
		return c
	}
	c := reopen()
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	first := latest(st.Work["first"])
	id := first.ID
	if len(adapter.jobs) != 1 || first.BrowserLease == nil || first.BrowserLease.Role != "builder" || st.Work["second"].BlockedKind != "browser_seat" || len(st.Work["second"].Attempts) != 0 {
		t.Fatalf("initial seat: %+v", st)
	}
	c = reopen()
	st, err = c.Pump(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(adapter.jobs) != 1 || st.Ledger.Reserved != 3 {
		t.Fatal("duplicate dispatch or reservation")
	}
	if _, err = c.Reassign(ctx, "replace", "first", id, 1, "disconnect"); !errors.Is(err, ErrConflict) {
		t.Fatal("live browser reassigned", err)
	}
	if _, err = c.Observe(ctx, "stale", "first", WorkerObservation{ExecutionID: id, Generation: 2, Terminal: true}); !errors.Is(err, ErrConflict) {
		t.Fatal("stale terminal accepted")
	}
	units := int64(1)
	if _, err = c.Observe(ctx, "finished", "first", WorkerObservation{ExecutionID: id, Generation: 1, Terminal: true, CandidateSHA: strings.Repeat("c", 40), Units: &units}); err != nil {
		t.Fatal(err)
	}
	st, err = c.Pump(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if l := latest(st.Work["first"]).BrowserLease; l == nil || l.Role != "verifier" || len(adapter.jobs) != 1 {
		t.Fatal("verifier did not hold seat")
	}
	pendingVerify = false
	c = reopen()
	st, err = c.Pump(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(adapter.jobs) != 2 || adapter.jobs[1].WP != "second" || latest(st.Work["first"]).BrowserLease != nil {
		t.Fatal("seat not released after verifier receipt")
	}
	second := latest(st.Work["second"])
	st, err = c.CancelExecution(ctx, "stop", "second", second.ID, second.Generation, "stop")
	if err != nil {
		t.Fatal(err)
	}
	if latest(st.Work["second"]).BrowserLease == nil {
		t.Fatal("cancellation prematurely released seat")
	}
	if err = c.CheckDispatch(ctx, adapter.jobs[1]); !errors.Is(err, ErrConflict) {
		t.Fatal("canceled job reauthorized", err)
	}
	st, err = c.Observe(ctx, "second-stopped", "second", WorkerObservation{ExecutionID: second.ID, Generation: second.Generation, Terminal: true})
	if err != nil {
		t.Fatal(err)
	}
	if latest(st.Work["second"]).BrowserLease != nil || st.Ledger.Reserved != 3 {
		t.Fatal("browser release must be independent of missing metering")
	}
	var acquires, releases int
	for i := range st.Events {
		e := &st.Events[i]
		switch e.Action {
		case "browser_seat_acquired":
			acquires++
		case "browser_seat_released":
			releases++
		}
	}
	if acquires != 3 || releases != 3 {
		t.Fatalf("lease history %d/%d", acquires, releases)
	}
}

func TestBrowserLeaseRecoversCanceledVerifierReadOnly(t *testing.T) {
	p := testPlan()
	p.Packages = p.Packages[:1]
	p.Packages[0].Capabilities = []string{"engine:codex", "browser:firefox"}
	p.Operations = append(p.Operations, "cancel")
	ctx := context.Background()
	dir := filepath.Join(rdadtest.PrivateTempDir(t), "phase")
	adapter := &browserTestAdapter{}
	var calls, reads int
	c := fixtureController(t, dir, &p, fixtureBuild, func(context.Context, verify.Contract, verify.Request) (verify.Result, error) {
		calls++
		return verify.Result{}, ErrVerifierPending
	})
	c.Adapters = map[string]ExecutionAdapter{"codex": adapter}
	adapter.check = c.CheckDispatch
	st, err := c.Start(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	a := latest(st.Work["first"])
	if _, err = c.Observe(ctx, "terminal", "first", WorkerObservation{ExecutionID: a.ID, Generation: 1, Terminal: true, CandidateSHA: strings.Repeat("c", 40)}); err != nil {
		t.Fatal(err)
	}
	st, err = c.Pump(ctx)
	if err != nil || latest(st.Work["first"]).BrowserLease.Role != "verifier" {
		t.Fatal("initial verify", err)
	}
	st, err = c.CancelExecution(ctx, "stop", "first", a.ID, 1, "stop")
	if err != nil || latest(st.Work["first"]).BrowserLease == nil {
		t.Fatal("cancel freed unknown verifier", err)
	}
	evidence := false
	c.ReadVerification = func(ctx context.Context, contract verify.Contract, req verify.Request) (verify.Result, error) {
		reads++
		if !evidence {
			return verify.Result{}, errors.New("pending")
		}
		return passVerify(ctx, contract, req)
	}
	if err = c.DriveGranted(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = c.Snapshot()
	if err != nil || latest(st.Work["first"]).BrowserLease == nil {
		t.Fatal("missing evidence released seat", err)
	}
	evidence = true
	if err = c.DriveGranted(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = c.Snapshot()
	if err != nil || latest(st.Work["first"]).BrowserLease != nil || st.Work["first"].State != "canceled" || calls != 1 || reads != 2 {
		t.Fatalf("canceled receipt readback %v/%d/%d: %+v", err, calls, reads, st.Work["first"])
	}
}

func TestBrowserPhaseOverlapsAtMostTwoWorkers(t *testing.T) {
	for _, browserFirst := range []bool{true, false} {
		p := testPlan()
		p.Packages[1].DependsOn = nil
		third := p.Packages[0]
		third.ID = "third"
		p.Packages = append(p.Packages, third)
		for i := range p.Packages {
			p.Packages[i].Capabilities = []string{"engine:codex"}
		}
		browser := 1
		if browserFirst {
			browser = 0
		}
		p.Packages[browser].Capabilities = append(p.Packages[browser].Capabilities, "browser:firefox")
		c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &p, fixtureBuild, passVerify)
		a := &browserTestAdapter{check: c.CheckDispatch}
		c.Adapters = map[string]ExecutionAdapter{"codex": a}
		st, err := c.Start(context.Background(), "start")
		if err != nil || len(a.jobs) != 2 || len(st.Work["third"].Attempts) != 0 {
			t.Fatalf("browserFirst %t dispatches %d err %v", browserFirst, len(a.jobs), err)
		}
	}
}
