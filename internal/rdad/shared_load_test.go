// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package rdad

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/rdadtest"
)

// One synthetic build per project. Never infer Native capacity from these
// timings. The workload and observation points are the E-01 local rehearsal.
func TestSharedLoad(t *testing.T) {
	for _, n := range []int{1, 2, 4, 8} {
		for _, slots := range []int{1, 2} {
			t.Run(fmt.Sprintf("projects%d_slots%d", n, slots), func(t *testing.T) { measureLoad(t, n, slots) })
		}
	}
}

func measureLoad(t *testing.T, n, slots int) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	m, p, key := controlInput(t)
	m.Projects = nil
	m.Slots = slots
	p.Controllers = map[string]*Controller{}
	w := controlWriter(t, &controlFixture{})
	var start time.Time
	var mu sync.Mutex
	var waits, latencies []int64
	peak, active := 0, 0
	build := func(ctx context.Context, req native.Request) (string, error) {
		mu.Lock()
		active++
		peak = max(active, peak)
		waits = append(waits, time.Since(start).Microseconds())
		mu.Unlock()
		time.Sleep(3 * time.Millisecond)
		mu.Lock()
		active--
		mu.Unlock()
		return fixtureBuild(ctx, req)
	}
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("project%d", i)
		plan := testPlan()
		plan.Packages = plan.Packages[:1]
		c := fixtureController(t, filepath.Join(rdadtest.PrivateTempDir(t), "phase"), &plan, build, passVerify)
		c.ProjectID = id
		p.Controllers[id] = c
		r := Registration{ID: id, Generation: 1, Repository: int64(i), Installation: 7, Plan: c.planSHA}
		r.Registry = json.RawMessage(fmt.Sprintf(`{"version":1,"generations":[{"id":%q,"state":"active","generation":1,"repositoryId":%d}]}`, id, i))
		m.Projects = append(m.Projects, ImportProject{Registration: r})
		if err := c.BindShared(w, 1); err != nil {
			t.Fatal(err)
		}
	}
	digest, err := stageCopy(w, m, p, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Activate(ctx, digest); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, n)
	start = time.Now()
	for _, c := range p.Controllers {
		go func() {
			for {
				then := time.Now()
				st, err := c.Start(ctx, "start")
				mu.Lock()
				latencies = append(latencies, time.Since(then).Microseconds())
				mu.Unlock()
				if errors.Is(err, ErrBusy) && ctx.Err() == nil {
					time.Sleep(time.Millisecond)
					continue
				}
				if err == nil && (st.Ledger.Reserved != 0 || st.Ledger.Spent != 3) {
					err = ErrConflict
				}
				results <- err
				return
			}
		}()
	}
	for i := 0; i < n; i++ {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if len(waits) != n || active != 0 || peak > slots {
		t.Fatalf("calls=%d peak=%d", len(waits), peak)
	}
	slices.Sort(latencies)
	t.Logf("E01 fixture projects=%d slots=%d peak=%d wait_us=%v start_p95_us=%d elapsed_us=%d calls=%d", n, slots, peak, waits, latencies[(len(latencies)*95-1)/100], time.Since(start).Microseconds(), len(latencies))
}
