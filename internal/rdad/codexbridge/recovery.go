// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

// Identical deliveries may race the operator's recovery. Preserve the winning
// timestamp, which is included in the terminal receipt's measurement digest.
func saveObservation(path string, output *Output) error {
	err := recordJSON(path, savedOutput{time.Now().UTC(), *output})
	if err == nil {
		return nil
	}
	var previous savedOutput
	if loadJSON(path, &previous) == nil && !previous.ReceivedAt.IsZero() && reflect.DeepEqual(previous.Output, *output) {
		return protectedfs.SyncParent(path)
	}
	return err
}

// RecoverObservation imports reviewed evidence from an operator, after the
// original invocation lost its callback. No worker or upstream is invoked.
// For legacy receipts without a terminal digest, the operator must review the
// archived transport trace independently before pinning this packet.
func (r *Receiver) RecoverObservation(ctx context.Context, id, review string, packet []byte) error {
	var evidence struct {
		Request, Trace []byte
		CLI            json.RawMessage
	}
	if len(packet) > maxRecord || !validDigest(review) || digest(packet) != review || json.Unmarshal(packet, &evidence) != nil {
		return errors.New("invalid reviewed recovery packet")
	}
	job, sha, root, err := r.meteredJob(id)
	if err != nil {
		return err
	}
	if r.Authorize == nil || r.engine() != "codex" || !slices.Contains(job.Capabilities, "worker:"+r.Worker) || !validDigest(r.CLISHA256) || r.CLIVersion == "" {
		return errors.New("recovery requires the assigned Codex worker and operator grant")
	}
	authorizationErr := r.Authorize(ctx, job)
	if authorizationErr != nil && (!r.canRetainCost(&job) || !errors.Is(authorizationErr, rdad.ErrConflict) && !errors.Is(authorizationErr, rdad.ErrForbidden)) {
		return authorizationErr
	}
	dir, reservation, err := r.upstreamState(id)
	if err != nil {
		return err
	}
	bound, err := validateBody(evidence.Request, &job, sha, reservation.Input)
	if err != nil || bound != reservation {
		return errors.New("recovery request differs from the original send reservation")
	}
	var provider ProviderReceipt
	if err := loadJSON(filepath.Join(dir, "provider.json"), &provider); err != nil {
		return err
	}
	lines := bytes.Split(bytes.TrimSpace(evidence.Trace), []byte{'\n'})
	var header struct{ GatewayRequestID string }
	if len(lines) < 2 || json.Unmarshal(lines[0], &header) != nil || header.GatewayRequestID != provider.GatewayRequestID {
		return errors.New("trace differs from original gateway request")
	}
	for _, line := range lines[1 : len(lines)-1] {
		var event struct {
			Type     string
			Response struct{ ID string }
		}
		if json.Unmarshal(line, &event) != nil || event.Type == "" || event.Type == "response.completed" || event.Type == "response.failed" || event.Type == "response.incomplete" || event.Type == "error" || event.Response.ID != "" && event.Response.ID != provider.ResponseID {
			return errors.New("invalid or ambiguous provider trace")
		}
	}
	terminal := lines[len(lines)-1]
	p, err := providerCompletion(bound.RequestSHA256, header.GatewayRequestID, terminal)
	if err != nil || p != provider || p.Usage.Input != reservation.Input || p.Usage.Output > reservation.MaxOutput {
		return errors.New("terminal event differs from the saved provider receipt")
	}
	pin, err := readRecord(filepath.Join(dir, "terminal.sha256"))
	if err == nil && string(pin) != digest(terminal) || err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("terminal event digest differs from the trusted sender")
	}
	var cli struct {
		Output
		Exit               *int
		FinalMessageSHA256 string
		Turn               struct {
			Input  *int64 `json:"input_tokens"`
			Output *int64 `json:"output_tokens"`
			Cached *int64 `json:"cached_input_tokens"`
		} `json:"turnCompleted"`
	}
	if json.Unmarshal(evidence.CLI, &cli) != nil || cli.Exit == nil || *cli.Exit != 0 || cli.Usage != p.Usage {
		return errors.New("reconnected CLI did not complete with the provider's usage")
	}
	if cli.Turn.Input == nil || cli.Turn.Output == nil || cli.Turn.Cached == nil || (Usage{*cli.Turn.Input, *cli.Turn.Output, *cli.Turn.Cached}) != cli.Usage {
		return errors.New("missing or inconsistent CLI terminal usage")
	}
	if err := r.validate(&job, sha, &cli.Output); err != nil {
		return err
	}
	if err := checkFinalMessage(terminal, cli.FinalMessageSHA256, cli.Edits); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if authorizationErr != nil {
		return saveObservation(filepath.Join(root, "cost-observation.json"), &cli.Output)
	}
	return r.retainOutput(ctx, &job, root, &cli.Output)
}

func checkFinalMessage(event []byte, finalSHA string, edits []native.Edit) error {
	var data struct {
		Response struct {
			Output []struct {
				Type, Role, Status string
				Content            []struct{ Type, Text string }
			}
		}
	}
	if err := json.Unmarshal(event, &data); err != nil {
		return err
	}
	var texts []string
	for _, item := range data.Response.Output {
		if item.Type == "reasoning" {
			continue
		}
		if item.Type != "message" || item.Role != "assistant" || item.Status != "completed" || len(item.Content) != 1 || item.Content[0].Type != "output_text" {
			return errors.New("unexpected item in completed provider output")
		}
		texts = append(texts, item.Content[0].Text)
	}
	var response struct{ Edits []native.Edit }
	if len(texts) != 1 || digest([]byte(texts[0])) != finalSHA || json.Unmarshal([]byte(texts[0]), &response) != nil || !slices.Equal(response.Edits, edits) {
		return errors.New("CLI edits or final message differ from provider output")
	}
	return nil
}
