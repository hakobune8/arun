// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
)

// LifecycleTool is installed by the operator, outside the repository and exchanges.
// The worker never chooses a command, a credential, a PID, or an observation path.
type LifecycleTool struct {
	Executable string   `json:"executable"`
	SHA256     string   `json:"sha256"`
	Args       []string `json:"args,omitempty"`
}

type processBinding struct {
	PodUID           string `json:"podUID"`
	PID              int    `json:"pid"`
	StartTicks       string `json:"startTicks"`
	ExecutableSHA256 string `json:"executableSHA256"`
}
type processIdentity struct {
	Engine      string `json:"engine"`
	WP          string `json:"wp"`
	Worker      string `json:"worker"`
	ExecutionID string `json:"executionID"`
	Generation  int    `json:"generation"`
	JobSHA256   string `json:"jobSHA256"`
}
type lifecycleRequest struct {
	processIdentity
	Operation string          `json:"operation"`
	Binding   *processBinding `json:"binding,omitempty"`
}
type lifecycleResponse struct {
	Worker         string         `json:"worker"`
	ExecutionID    string         `json:"executionID"`
	Generation     int            `json:"generation"`
	JobSHA256      string         `json:"jobSHA256"`
	State          string         `json:"state"`
	Binding        processBinding `json:"binding"`
	ObservedAt     time.Time      `json:"observedAt"`
	EvidenceSHA256 string         `json:"evidenceSHA256"`
	Units          *int64         `json:"units,omitempty"`
}
type receiverIdentity struct {
	CLIVersion       string `json:"cliVersion,omitempty"`
	Worker           string `json:"worker"`
	ExecutableSHA256 string `json:"executableSHA256"`
}

func (o *lifecycleResponse) matches(r *lifecycleRequest, binary string) bool {
	return o.ExecutionID == r.ExecutionID && o.Generation == r.Generation && o.JobSHA256 == r.JobSHA256 && o.Worker == r.Worker &&
		o.Binding.PodUID != "" && o.Binding.PID > 0 && o.Binding.StartTicks != "" && o.Binding.ExecutableSHA256 == binary &&
		(r.Binding == nil || *r.Binding == o.Binding) && !o.ObservedAt.IsZero() && !o.ObservedAt.After(time.Now().Add(time.Minute)) && validDigest(o.EvidenceSHA256)
}

func (t LifecycleTool) query(ctx context.Context, r *lifecycleRequest) (lifecycleResponse, error) {
	var response lifecycleResponse
	exe, err := os.Open(t.Executable)
	if err != nil {
		return response, err
	}
	defer exe.Close()
	st, err := exe.Stat()
	if err != nil {
		return response, err
	}
	if !protectedExecutable(t.Executable, st) || st.Size() > 128<<20 {
		return response, errors.New("unprotected observation program")
	}
	h := sha256.New()
	if _, err = io.Copy(h, exe); err != nil {
		return response, err
	}
	if hex.EncodeToString(h.Sum(nil)) != t.SHA256 {
		return response, errors.New("lifecycle observer digest changed")
	}
	input, err := json.Marshal(r)
	if err != nil {
		return response, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// #nosec G204 -- The installed observer was checked against its executable digest; its arguments come from the operator grant.
	cmd := exec.CommandContext(ctx, t.Executable, t.Args...)
	cmd.Dir = filepath.Dir(t.Executable)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C"}
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return response, err
	}
	if err := cmd.Start(); err != nil {
		return response, err
	}
	data, err := io.ReadAll(io.LimitReader(out, 65537))
	out.Close()
	if err := errors.Join(err, cmd.Wait()); err != nil {
		return response, err
	}
	if len(data) > 65536 {
		return response, errors.New("oversize lifecycle observation")
	}
	err = json.Unmarshal(data, &response)
	return response, err
}

// Reconcile paid work using the original meter. A recovered CLI output that
// arrived on a fenced lease is readable for cost only; it can never be staged.
func stoppedTokens(exchange, dir string, job *rdad.Dispatch, sha string, worker receiverIdentity) *int64 {
	r := Receiver{Exchange: exchange, Engine: job.Engine, Worker: worker.Worker, CLISHA256: worker.ExecutableSHA256, CLIVersion: worker.CLIVersion}
	var total *int64
	for _, name := range []string{"observation.json", "cost-observation.json"} {
		var saved savedOutput
		err := loadJSON(filepath.Join(dir, name), &saved)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || saved.ReceivedAt.IsZero() || r.validate(job, sha, &saved.Output) != nil {
			return nil
		}
		out, err := r.reconciled(job.Request.ExecutionID, sha, &saved.Output)
		if err != nil {
			return nil
		}
		units, err := out.TokenUnits()
		if err != nil || units > job.Reserved || total != nil && *total != units {
			return nil
		}
		total = &units
	}
	return total
}

// Observe is called under the Controller writer lock. Persist the live binding
// before accepting loss or signaling cancellation. A stopped process can have
// unknown spend; its generation is fenced even if the reservation stays open.
func (t LifecycleTool) Observe(ctx context.Context, exchange string, job *rdad.Dispatch, raw []byte, cancel bool) (rdad.WorkerObservation, error) {
	id := job.Request.ExecutionID
	obs := rdad.WorkerObservation{ExecutionID: id, Generation: job.Generation}
	if !executionID.MatchString(id) {
		return obs, errors.New("invalid claimed execution")
	}
	dir := filepath.Join(exchange, "broker", id)
	if err := privateDir(filepath.Dir(dir)); errors.Is(err, os.ErrNotExist) {
		return obs, nil
	} else if err != nil {
		return obs, err
	}
	if err := privateDir(dir); errors.Is(err, os.ErrNotExist) {
		return obs, nil
	} else if err != nil {
		return obs, err
	}
	sha := digest(raw)
	claim, err := readRecord(filepath.Join(dir, "job.sha256"))
	if errors.Is(err, os.ErrNotExist) {
		return obs, nil
	}
	if err != nil || string(claim) != sha {
		return obs, errors.New("worker claim missing or changed")
	}
	var worker receiverIdentity
	if err = loadJSON(filepath.Join(dir, "worker-identity.json"), &worker); errors.Is(err, os.ErrNotExist) {
		return obs, nil
	} else if err != nil {
		return obs, err
	}
	if !validDigest(worker.ExecutableSHA256) || !slices.Contains(job.Capabilities, "worker:"+worker.Worker) ||
		(job.Engine == "native" && !slices.Contains(job.Capabilities, "binary:"+worker.ExecutableSHA256)) {
		return obs, errors.New("worker registration mismatch")
	}
	req := lifecycleRequest{processIdentity: processIdentity{job.Engine, job.WP, worker.Worker, id, job.Generation, sha}, Operation: "observe"}
	livePath := filepath.Join(dir, "process-live.json")
	endPath := filepath.Join(dir, "process-end.json")
	unitsPath := filepath.Join(dir, "process-usage.json")
	var live, end lifecycleResponse
	if err = loadJSON(livePath, &live); err == nil {
		if live.State != "live" || !live.matches(&req, worker.ExecutableSHA256) {
			return obs, errors.New("invalid retained process binding")
		}
		req.Binding = &live.Binding
	} else if !errors.Is(err, os.ErrNotExist) {
		return obs, err
	}
	if cancel && req.Binding != nil {
		req.Operation = "cancel"
	}
	err = loadJSON(endPath, &end)
	if err == nil {
		if req.Binding == nil || !end.matches(&req, worker.ExecutableSHA256) || end.State != "terminated" && end.State != "lost" || end.ObservedAt.Before(live.ObservedAt) {
			return obs, errors.New("invalid retained terminal observation")
		}
		obs.Terminal = true
		obs.WorkerEnd = end.State
		if job.Engine == "codex" && slices.Contains(job.Capabilities, UpstreamMeter) {
			if _, e := os.Lstat(filepath.Join(dir, "upstream")); !errors.Is(e, os.ErrNotExist) {
				if e == nil {
					obs.Units = stoppedTokens(exchange, dir, job, sha, worker)
				}
				return obs, nil
			}
		}
		var metered lifecycleResponse
		if e := loadJSON(unitsPath, &metered); e == nil {
			if !metered.matches(&req, worker.ExecutableSHA256) || (metered.State != "terminated" && metered.State != "lost") || metered.ObservedAt.Before(end.ObservedAt) || metered.Units == nil || *metered.Units < 0 || *metered.Units > job.Reserved {
				return obs, errors.New("invalid retained process measurement")
			}
			obs.Units = metered.Units
			return obs, nil
		} else if !errors.Is(e, os.ErrNotExist) {
			return obs, e
		}
		req.Operation = "observe"
	} else if !errors.Is(err, os.ErrNotExist) {
		return obs, err
	}
	// A validated normal output already handed to the broker can outlive the
	// process while candidate staging or external accounting is still pending.
	// Cancellation and a previously fenced execution never reacquire authority.
	if !cancel && !obs.Terminal {
		var saved savedOutput
		if e := loadJSON(filepath.Join(dir, "observation.json"), &saved); e == nil {
			receiver := Receiver{Engine: job.Engine, Worker: worker.Worker, CLIVersion: worker.CLIVersion, CLISHA256: worker.ExecutableSHA256}
			if saved.ReceivedAt.IsZero() || receiver.validate(job, sha, &saved.Output) != nil {
				return obs, errors.New("invalid retained worker response")
			}
			return obs, nil
		} else if !errors.Is(e, os.ErrNotExist) {
			return obs, e
		}
	}
	observed, err := t.query(ctx, &req)
	if err != nil && obs.Terminal {
		return obs, nil
	}
	if err != nil {
		return obs, err
	}
	if observed.State == "unknown" {
		return obs, nil
	}
	if !observed.matches(&req, worker.ExecutableSHA256) {
		return obs, errors.New("observation does not match registered process")
	}
	if req.Binding == nil {
		if observed.State != "live" {
			return obs, errors.New("terminal observation without prior live binding")
		}
		return obs, recordJSON(livePath, observed)
	}
	if observed.State == "live" && !obs.Terminal {
		return obs, nil
	}
	if observed.State != "lost" && observed.State != "terminated" || observed.ObservedAt.Before(live.ObservedAt) ||
		obs.Terminal && observed.ObservedAt.Before(end.ObservedAt) {
		return obs, errors.New("contradictory terminal process observation")
	}
	if !obs.Terminal && !cancel && observed.State == "terminated" {
		// A clean process exit can race the reader of its final response bytes.
		// Transport failure/EOF or receiver death releases this OS-held lock.
		lock, e := rdad.TryWorkerDelivery(dir)
		if errors.Is(e, rdad.ErrBusy) {
			return obs, nil
		}
		if e != nil {
			return obs, e
		}
		defer lock.Close()
	}
	if !obs.Terminal {
		if err := recordJSON(endPath, observed); err != nil {
			return obs, err
		}
		obs.Terminal = true
		obs.WorkerEnd = observed.State
	}
	if job.Engine == "codex" && slices.Contains(job.Capabilities, UpstreamMeter) {
		if _, e := os.Lstat(filepath.Join(dir, "upstream")); !errors.Is(e, os.ErrNotExist) {
			if e == nil {
				obs.Units = stoppedTokens(exchange, dir, job, sha, worker)
			}
			return obs, nil
		}
	}
	if observed.Units == nil || *observed.Units < 0 || *observed.Units > job.Reserved {
		return obs, nil
	}
	if job.Engine == "codex" {
		// Local CLI termination is not billing evidence for any upstream request.
		// Leave the full reservation in place if a count or send could have escaped.
		if *observed.Units != 0 || !slices.Contains(job.Capabilities, UpstreamMeter) {
			return obs, nil
		}
		for _, name := range []string{"upstream", "upstream-count"} {
			if _, e := os.Lstat(filepath.Join(dir, name)); !errors.Is(e, os.ErrNotExist) {
				return obs, nil
			}
		}
	}
	if err := recordJSON(unitsPath, observed); err != nil {
		return obs, err
	}
	obs.Units = observed.Units
	return obs, nil
}
