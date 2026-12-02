// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/localipc"
)

// RunNativeQueue drains the operator-installed exchange for one project. The
// per-project socket receives just the Native job and must lead to an isolated
// runtime. Receive owns authorization, claims and receipts.
func (r *Receiver) RunNativeQueue(ctx context.Context, socket string, timeout time.Duration) error {
	if r.engine() != "native" || r.Fence == nil || r.Authorize == nil || timeout <= 0 {
		return errors.New("native queue requires an installed, fenced project")
	}
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || r.containsSocket(socket) {
		return errors.New("native queue requires a socket outside the project")
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	issues := map[string]string{}
	ready := func() error { return localipc.CheckSocket(socket) }
	for ctx.Err() == nil {
		if err := r.drainNativeJobs(ctx, timeout, ready, func(call context.Context, raw []byte) ([]byte, error) {
			var job rdad.Dispatch
			if json.Unmarshal(raw, &job) != nil {
				return nil, errors.New("invalid Native launch request")
			}
			call, cancel := context.WithDeadline(call, job.Expires)
			defer cancel()
			return localipc.Exchange(call, socket, raw, maxRecord)
		}, issues); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return nil
}

func (r *Receiver) containsSocket(path string) bool {
	for _, projectRoot := range []string{r.Exchange, r.GitDir, r.SourceRepo} {
		rel, err := filepath.Rel(projectRoot, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (r *Receiver) drainNativeJobs(ctx context.Context, timeout time.Duration, ready func() error, deliver func(context.Context, []byte) ([]byte, error), issues map[string]string) error {
	jobs, results := filepath.Join(r.Exchange, "jobs"), filepath.Join(r.Exchange, "results")
	for _, dir := range []string{r.Exchange, jobs, results} {
		if err := privateDir(dir); err != nil {
			return err
		}
	}
	rows, err := os.ReadDir(jobs)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return nil
		}
		id, ok := strings.CutSuffix(row.Name(), ".json")
		if !ok || !executionID.MatchString(id) || !row.Type().IsRegular() {
			continue
		}
		if _, err := os.Lstat(filepath.Join(results, row.Name())); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			delete(issues, id)
			continue
		}
		call, cancel := context.WithTimeout(ctx, timeout)
		_, err := r.receive(call, id, ready, deliver)
		cancel()
		if err == nil {
			delete(issues, id)
		} else if ctx.Err() == nil && issues[id] != err.Error() {
			issues[id] = err.Error()
			slog.Warn("Native execution awaiting reconciliation", "execution", id, "error", err)
		}
	}
	return nil
}
