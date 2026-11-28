// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"fmt"
	"strings"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

// A seat belongs to the enclosing WP and attempt generation. The operation
// distinguishes a build from a verification (including a later recheck).
type BrowserLease struct {
	Role           string `json:"role"`
	Operation      string `json:"operation"`
	ContractSHA256 string `json:"contractSHA256,omitempty"`
}

func (wp *Package) needsBrowser() bool {
	for _, cap := range wp.Capabilities {
		if strings.HasPrefix(cap, "browser:") || strings.HasPrefix(cap, "gui:") || cap == "gui" || cap == "GUI" {
			return true
		}
	}
	return false
}

// The Pilot may overlap two packages. Awaiting candidates and closed browser
// sessions do not count as active workers.
func activeBrowserPhaseWork(st *State) int {
	count := 0
	for _, w := range st.Work {
		switch w.State {
		case "building", "verifying", "reconciling", "cancel_requested":
			count++
		}
	}
	return count
}

// The controller's writer lock serializes checking and reserving the seat.
// Checking every generation also fences pre-upgrade work still in flight.
func (c *Controller) browserConflict(st *State, wp *Package, own *Attempt, role, operation string) string {
	if !wp.needsBrowser() {
		return ""
	}
	for i := range c.plan.Packages {
		other := &c.plan.Packages[i]
		for i := range st.Work[other.ID].Attempts {
			a := &st.Work[other.ID].Attempts[i]
			l := a.BrowserLease
			if l == nil || a == own && l.Role == role && l.Operation == operation {
				continue
			}
			return fmt.Sprintf("browser seat held by %s execution %s generation %d (%s)", other.ID, a.ID, a.Generation, l.Role)
		}
	}
	return ""
}

func acquireBrowser(st *State, wp *Package, a *Attempt, role, operation string) {
	if wp.needsBrowser() && a.BrowserLease == nil {
		a.BrowserLease = &BrowserLease{Role: role, Operation: operation}
		st.event("controller", wp.ID, "browser_seat_acquired", operation)
	}
}

func releaseBrowser(st *State, wp string, a *Attempt, role, operation string) {
	if l := a.BrowserLease; l != nil && l.Role == role && l.Operation == operation {
		a.BrowserLease = nil
		st.event("controller", wp, "browser_seat_released", operation)
	}
}

// A missing or interrupted verifier response cannot free a browser used on
// another host. A retry of the same verification can reconcile the receipt.
func (c *Controller) verifyWithSeat(ctx context.Context, tx *writerTxn, st *State, wp *Package, w *Work, a *Attempt, contract verify.Contract, req verify.Request) (*Work, *Attempt, verify.Result, error, error) {
	var result verify.Result
	if why := c.browserConflict(st, wp, a, "verifier", req.AttemptID); why != "" {
		return w, a, result, nil, fmt.Errorf("%w: %s", ErrConflict, why)
	}
	if wp.needsBrowser() && a.BrowserLease == nil {
		digest, err := verify.ContractDigest(contract)
		if err != nil {
			return w, a, result, nil, err
		}
		acquireBrowser(st, wp, a, "verifier", req.AttemptID)
		a.BrowserLease.ContractSHA256 = digest
		if err := c.save(st); err != nil {
			return w, a, result, nil, err
		}
	}
	var checkErr error
	w, a, err := c.external(ctx, tx, st, wp.ID, a.ID, a.Generation, func(child context.Context) {
		result, checkErr = c.verify(child, contract, req)
	})
	if err == nil && a.BrowserLease != nil && checkErr == nil && completeReceipt(contract, req, &result) {
		releaseBrowser(st, wp.ID, a, "verifier", req.AttemptID)
	}
	return w, a, result, checkErr, err
}

// Cancellation may arrive after a verifier took the seat but before its
// response was recorded. Read its exact operation; never start canceled work.
func (c *Controller) reconcileBrowserReceipts(ctx context.Context, st *State) bool {
	if c.ReadVerification == nil {
		return false
	}
	dirty := false
	for i := range c.plan.Packages {
		wp := &c.plan.Packages[i]
		w := st.Work[wp.ID]
		for i := range w.Attempts {
			a := &w.Attempts[i]
			l := a.BrowserLease
			if l == nil || l.Role != "verifier" || a == latest(w) && w.State == "verifying" && c.authority("verify") == "" {
				continue
			}
			req := verify.Request{Commit: a.CandidateSHA, ExecutionID: a.ID, AttemptID: l.Operation, Retry: l.Operation != a.ID || a.Number > 1}
			for idx := 0; idx <= len(wp.RecheckContracts); idx++ {
				contract := contractAt(wp, idx)
				digest, err := verify.ContractDigest(contract)
				if err != nil || digest != l.ContractSHA256 {
					continue
				}
				result, err := c.ReadVerification(ctx, contract, req)
				if err == nil && completeReceipt(contract, req, &result) {
					releaseBrowser(st, wp.ID, a, "verifier", l.Operation)
					dirty = true
				}
				break
			}
		}
	}
	return dirty
}
