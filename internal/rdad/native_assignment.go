// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import "strings"

const (
	nativeCapacityWait      = "waiting for Native capacity"
	nativeGenerationChanged = "Native project generation unavailable or changed"
)

// SupportsNativeTargets checks the initial conditions before a planning
// approval can become a start grant. Rechecks use the then-current contract.
func (p *Plan) SupportsNativeTargets() bool {
	for i := range p.Packages {
		wp := &p.Packages[i]
		engine, err := packageEngine(wp)
		if err != nil || engine == "native" && nativeTarget(wp, wp.Contract.TargetOS) != "" {
			return false
		}
	}
	return true
}

func (c *Controller) nativeProjectChanged(engine string) bool {
	return engine == "native" && c.NativeProjectCurrent != nil && !c.NativeProjectCurrent()
}

// Native targets are fixed by the current approved contract. Registration
// and matching capabilities alone cannot extend the supported target set.
func nativeTarget(wp *Package, target string) string {
	if target != "linux" {
		return "unsupported Native OS: " + target
	}
	for _, cap := range wp.Capabilities {
		if os, ok := strings.CutPrefix(cap, "os:"); ok && os != "linux" {
			return "unsupported Native OS: " + os
		}
		if os, ok := strings.CutPrefix(cap, "build-os:"); ok && os != "linux" && namedWorker(wp, "native") {
			return "unsupported Native OS: " + os
		}
	}
	return ""
}

// The phase writer owns one Native assignment at a time. Derive occupancy
// from durable attempts so restart cannot free a running worker. A replacement
// on a registered worker cannot take over an occupied slot. Local synchronous
// replacements retain the existing supersession and late-settlement protocol.
func (c *Controller) nativeBusy(st *State, w *Work) bool {
	if engine, _ := packageEngine(w.PlanRevision.packageSpec(c.spec(w.ID))); engine != "native" {
		return false
	}
	for i := range c.plan.Packages {
		wp := &c.plan.Packages[i]
		other := st.Work[wp.ID]
		if len(other.Attempts) == 0 {
			continue
		}
		effective := other.PlanRevision.packageSpec(wp)
		if engine, _ := packageEngine(effective); engine != "native" || wp.ID == w.ID && !namedWorker(effective, engine) {
			continue
		}
		for i := range other.Attempts {
			if !other.Attempts[i].Terminated {
				return true
			}
		}
	}
	return false
}

func (c *Controller) holdNativePeers(st *State) bool {
	dirty := false
	// The serial driver stops here. Expose why other ready Native
	// packages cannot start without enabling parallel execution.
	for j := range c.plan.Packages {
		peer := &c.plan.Packages[j]
		next := st.Work[peer.ID]
		if next.State != "pending" || !c.dependenciesPassed(peer, st) || !c.nativeBusy(st, next) {
			continue
		}
		if why := c.preflight(peer, next, len(next.Attempts), next.NextOperation); why != "" {
			next.BlockedKind = "preflight"
			block(st, next, why)
		} else {
			next.BlockedKind = "native_capacity"
			block(st, next, nativeCapacityWait)
		}
		dirty = true
	}
	return dirty
}
