// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

// The trusted egress transport sees the fixed request bytes and this identity.
// The candidate never receives the operator's provider or gateway credentials.
type SendReservation struct {
	Phase         string `json:"phase"`
	JobSHA256     string `json:"jobSHA256"`
	Execution     string `json:"execution"`
	WP            string `json:"wp"`
	Attempt       int    `json:"attempt"`
	Generation    int    `json:"generation"`
	Plan          string `json:"planSHA256"`
	RequestSHA256 string `json:"requestSHA256"`
	Model         string `json:"model"`
	Input         int64  `json:"countedInputTokens"`
	MaxOutput     int64  `json:"maxOutputTokens"`
	Reserved      int64  `json:"reserved"`
}

type ProviderReceipt struct {
	RequestSHA256    string `json:"requestSHA256"`
	ResponseID       string `json:"responseID"`
	GatewayRequestID string `json:"gatewayRequestID"`
	Usage            Usage  `json:"usage"`
}

type GatewayReceipt struct {
	RequestID string `json:"requestID"`
	Input     *int64 `json:"inputTokens"`
	Output    *int64 `json:"outputTokens"`
}

const UpstreamMeter = "meter:upstream"

func recordJSON(path string, x any) error {
	data, err := json.Marshal(x)
	if err != nil {
		return err
	}
	return publish(path, data)
}

func loadJSON(path string, v any) error {
	data, err := readRecord(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func (r *Receiver) meteredJob(id string) (job rdad.Dispatch, jobSHA, executionDir string, err error) {
	if !executionID.MatchString(id) {
		return job, "", "", errors.New("invalid execution")
	}
	raw, err := readRecord(filepath.Join(r.Exchange, "jobs", id+".json"))
	if err != nil {
		return job, "", "", err
	}
	if err := json.Unmarshal(raw, &job); err != nil {
		return job, "", "", err
	}
	dir := filepath.Join(r.Exchange, "broker", id)
	for _, path := range []string{r.Exchange, filepath.Dir(dir), dir} {
		if err := privateDir(path); err != nil {
			return job, "", "", err
		}
	}
	sha := digest(raw)
	claim, err := readRecord(filepath.Join(dir, "job.sha256"))
	if err != nil || string(claim) != sha || job.Request.ExecutionID != id || job.Engine != "codex" || job.Request.Attempt < 1 || job.Generation < 1 || !slices.Contains(job.Capabilities, UpstreamMeter) || !slices.Contains(job.Capabilities, "meter:tokens") {
		return job, "", "", errors.New("upstream route requires an active token-metered Codex job claim")
	}
	return job, sha, dir, nil
}

func validateBody(body []byte, job *rdad.Dispatch, sha string, counted int64) (SendReservation, error) {
	var s SendReservation
	var wire struct {
		Model     string `json:"model"`
		MaxOutput int64  `json:"max_output_tokens"`
		Store     *bool  `json:"store"`
		Input     []struct {
			Role    string
			Content []struct {
				Type string
				Text string
			}
		} `json:"input"`
	}
	if len(body) > maxRecord || json.Unmarshal(body, &wire) != nil || wire.Store == nil || *wire.Store || wire.Model == "" || counted <= 0 || wire.MaxOutput <= 0 || counted > job.Reserved || wire.MaxOutput > job.Reserved-counted {
		return s, errors.New("provider request exceeds reserved tokens or is invalid")
	}
	seen := 0
	for _, msg := range wire.Input {
		if msg.Role != "user" {
			continue
		}
		for _, part := range msg.Content {
			_, tail, found := strings.Cut(part.Text, "\nARUN_JOB ")
			if !found || part.Type != "input_text" {
				continue
			}
			var env struct {
				JobSHA256, ExecutionID, Nonce string
				Edits                         []native.Edit
			}
			if json.Unmarshal([]byte(tail), &env) != nil || env.ExecutionID != job.Request.ExecutionID || env.JobSHA256 != sha || !slices.Equal(env.Edits, job.Request.Edits) || len(env.Nonce) != 32 {
				return s, errors.New("provider request does not contain the assigned job")
			}
			seen++
		}
	}
	if seen != 1 {
		return s, errors.New("missing or repeated ARUN job in provider request")
	}
	return SendReservation{job.Phase, sha, job.Request.ExecutionID, job.WP, job.Request.Attempt, job.Generation, job.PlanSHA256, digest(body), wire.Model, counted, wire.MaxOutput, job.Reserved}, nil
}

// ClaimSend is called by the trusted egress transport immediately before its
// single upstream send. A prior claim, including an indeterminate one, never
// grants a second send. counted is the trusted count for these exact bytes.
func (r *Receiver) ClaimSend(ctx context.Context, id string, body []byte, counted int64) (SendReservation, error) {
	var empty SendReservation
	job, sha, dir, err := r.meteredJob(id)
	if err != nil {
		return empty, err
	}
	s, err := validateBody(body, &job, sha, counted)
	if err != nil {
		return empty, err
	}
	if !time.Now().Before(job.Expires) || r.Authorize == nil || r.Finance == nil {
		return empty, errors.New("send grant unavailable")
	}
	if err := r.Authorize(ctx, job); err != nil {
		return empty, err
	}
	state := filepath.Join(dir, "upstream")
	if err = r.fenced(ctx, &job, func() error { return protectedfs.ClaimDirectory(state) }); err != nil {
		return empty, fmt.Errorf("send already claimed or unavailable: %w", err)
	}
	if err := recordJSON(filepath.Join(state, "reservation.json"), s); err != nil {
		return empty, err
	}
	fin, err := r.Finance(ctx, s)
	if err != nil {
		return empty, err
	}
	if !fin.matches(&s) {
		return empty, errors.New("finance admission does not bind the selected job, price and reservation")
	}
	if err := recordJSON(filepath.Join(state, "finance.json"), fin); err != nil {
		return empty, err
	}
	if err := r.Authorize(ctx, job); err != nil {
		return empty, err
	}
	return s, ctx.Err()
}

func (r *Receiver) upstreamState(id string) (string, SendReservation, error) {
	var s SendReservation
	job, sha, root, err := r.meteredJob(id)
	if err != nil {
		return "", s, err
	}
	dir := filepath.Join(root, "upstream")
	if err := privateDir(dir); err != nil {
		return "", s, err
	}
	if err := loadJSON(filepath.Join(dir, "reservation.json"), &s); err != nil {
		return "", s, err
	}
	if s.JobSHA256 != sha || s.Plan != job.PlanSHA256 || s.Execution != id || s.WP != job.WP || s.Generation != job.Generation || s.Attempt != job.Request.Attempt || s.Reserved != job.Reserved || !validDigest(s.RequestSHA256) {
		return "", s, errors.New("send reservation differs from normal attempt")
	}
	var fin FinanceReceipt
	if err := loadJSON(filepath.Join(dir, "finance.json"), &fin); err != nil {
		return "", s, err
	}
	if s.Phase != job.Phase || !fin.matches(&s) {
		return "", s, errors.New("unbound phase finance admission")
	}
	return dir, s, nil
}

// RecordProvider consumes the terminal event observed by the trusted sender,
// together with the request digest it actually sent and the gateway trace ID.
func (r *Receiver) RecordProvider(id, requestSHA, gatewayID string, event []byte) error {
	dir, s, err := r.upstreamState(id)
	if err != nil {
		return err
	}
	if requestSHA != s.RequestSHA256 {
		return errors.New("provider request differs from send reservation")
	}
	p, err := providerCompletion(requestSHA, gatewayID, event)
	if err != nil {
		return err
	}
	summary := filepath.Join(dir, "provider.json")
	terminal := filepath.Join(dir, "terminal.sha256")
	var previous ProviderReceipt
	if err := loadJSON(summary, &previous); err == nil {
		if previous != p {
			return errors.New("provider replay differs from recorded completion")
		}
		// Older senders recorded only the summary. A replay cannot establish
		// the digest of an event which was never pinned by the original sender.
		if _, err := readRecord(terminal); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := publish(terminal, []byte(digest(event))); err != nil {
		return err
	}
	return recordJSON(summary, p)
}

func providerCompletion(requestSHA, gatewayID string, event []byte) (ProviderReceipt, error) {
	var ev struct {
		Type     string
		Response struct {
			ID, Status string
			Usage      struct {
				Input   *int64 `json:"input_tokens"`
				Output  *int64 `json:"output_tokens"`
				Total   *int64 `json:"total_tokens"`
				Details struct {
					Cached *int64 `json:"cached_tokens"`
				} `json:"input_tokens_details"`
			}
		}
	}
	if len(event) > maxRecord || json.Unmarshal(event, &ev) != nil || ev.Type != "response.completed" || ev.Response.Status != "completed" || ev.Response.ID == "" || gatewayID == "" || len(gatewayID) > 512 || !validDigest(requestSHA) {
		return ProviderReceipt{}, errors.New("provider completion does not match send")
	}
	u := ev.Response.Usage
	if u.Input == nil || u.Output == nil || u.Total == nil || u.Details.Cached == nil || *u.Input <= 0 || *u.Output < 0 || *u.Details.Cached < 0 || *u.Details.Cached > *u.Input || *u.Total < *u.Input || *u.Total-*u.Input != *u.Output {
		return ProviderReceipt{}, errors.New("invalid provider usage")
	}
	return ProviderReceipt{requestSHA, ev.Response.ID, gatewayID, Usage{*u.Input, *u.Output, *u.Details.Cached}}, nil
}

// RecordGateway retains the gateway's own counters, including explicit zeros.
// Settlement checks agreement; a mismatched record never releases a reservation.
func (r *Receiver) RecordGateway(id string, g GatewayReceipt) error {
	dir, _, err := r.upstreamState(id)
	if err != nil {
		return err
	}
	var p ProviderReceipt
	if err := loadJSON(filepath.Join(dir, "provider.json"), &p); err != nil {
		return err
	}
	if g.RequestID == "" || p.GatewayRequestID != g.RequestID || g.Input == nil || g.Output == nil || *g.Input < 0 || *g.Output < 0 {
		return errors.New("unmatched or incomplete gateway record")
	}
	// Store immutable observations. A gateway may later replace provisional
	// counters; only the record agreeing with the independent provider can settle.
	data, err := json.Marshal(g)
	if err != nil {
		return err
	}
	if err := publish(filepath.Join(dir, "gateway-"+digest(data)+".json"), data); err != nil {
		return err
	}
	if *g.Input != p.Usage.Input || *g.Output != p.Usage.Output {
		return errors.New("gateway and provider token counters differ")
	}
	return publish(filepath.Join(dir, "gateway.json"), data)
}

func (r *Receiver) reconciled(id, sha string, original *Output) (Output, error) {
	cli := *original
	dir, s, err := r.upstreamState(id)
	if err != nil {
		return cli, err
	}
	var p ProviderReceipt
	if err := loadJSON(filepath.Join(dir, "provider.json"), &p); err != nil {
		return cli, err
	}
	if err := checkGatewayMeasurement(dir, &s, &p, &cli); err != nil {
		return cli, err
	}
	if sha != s.JobSHA256 || p.RequestSHA256 != s.RequestSHA256 || p.Usage.Input != s.Input || p.Usage.Output > s.MaxOutput || p.Usage != cli.Usage || p.GatewayRequestID == "" {
		return cli, errors.New("upstream and CLI accounting differ")
	}
	cli.ProviderUsage = p.Usage
	cli.ProviderRequests = 1
	cli.ProviderRequestSHA256 = p.RequestSHA256
	cli.ResponseID = p.ResponseID
	_, err = cli.TokenUnits()
	return cli, err
}
