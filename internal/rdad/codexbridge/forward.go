// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/hakobune8/arun/internal/rdad/native"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

// Forwarder belongs to the credential-holding relay, not the builder. A
// provisioned counter returns {requestSHA256,inputTokens} for the exact input
// bytes. The transport reads those same bytes on stdin and returns one header
// record {gatewayRequestID}, followed by the upstream Responses events (JSONL).
type Forwarder struct {
	Receiver      Receiver
	Execution     string
	MaxOutput     int64
	Counter       string
	Transport     string
	Finance       string
	Model         string
	ProfileSHA256 string
}

func protectedExecutable(path string, st os.FileInfo) bool {
	if !st.Mode().IsRegular() || !protectedfs.WriteProtected(path, st) {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Ext(path), ".exe")
	}
	return st.Mode().Perm()&0o111 != 0
}

func tool(ctx context.Context, path string, body []byte) (*exec.Cmd, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("operator tool path must be absolute")
	}
	st, err := os.Stat(path)
	if err != nil || !protectedExecutable(path, st) {
		return nil, errors.New("operator tool must be a protected executable")
	}
	c := exec.CommandContext(ctx, path)
	c.Stdin = bytes.NewReader(body)
	return c, nil
}

func (f *Forwarder) stream(ctx context.Context, raw []byte, emit func([]byte) error) error {
	job, sha, root, err := f.Receiver.meteredJob(f.Execution)
	if err != nil {
		return err
	}
	if f.Receiver.Authorize == nil {
		return errors.New("missing dispatch authority")
	}
	if err := f.Receiver.Authorize(ctx, job); err != nil {
		return err
	}
	body, err := cappedRequest(raw, f.MaxOutput)
	if err != nil {
		return err
	}
	if _, err = validateBody(body, &job, sha, 1); err != nil {
		return err
	}
	var model string
	var header struct{ Model string }
	if json.Unmarshal(body, &header) != nil {
		return errors.New("invalid request header")
	}
	model = header.Model
	if f.Model == "" || model != f.Model || f.Finance == "" {
		return errors.New("model or finance authority not provisioned")
	}
	profile, err := requestProfile(body)
	if err != nil || profile != f.ProfileSHA256 {
		return errors.New("request differs from the operator-approved CLI profile")
	}
	count, err := f.count(ctx, root, body, &job)
	if err != nil {
		return err
	}
	f.Receiver.Finance = func(ctx context.Context, s SendReservation) (FinanceReceipt, error) {
		var res FinanceReceipt
		encoded, err := json.Marshal(s)
		if err != nil {
			return res, err
		}
		err = toolJSON(ctx, f.Finance, encoded, &res)
		return res, err
	}
	sender, err := tool(ctx, f.Transport, body)
	if err != nil {
		return err
	}
	events, err := sender.StdoutPipe()
	if err != nil {
		return err
	}
	reservation, err := f.Receiver.ClaimSend(ctx, f.Execution, body, count)
	if err != nil {
		return err
	}
	if err := sender.Start(); err != nil {
		return err
	}
	// A terminal event is sufficient for this one response. On any return
	// path the transport may have already exited or may still be writing.
	defer func() {
		_ = events.Close()
		_ = sender.Process.Kill()
		_ = sender.Wait()
	}()
	scan := bufio.NewScanner(events)
	scan.Buffer(make([]byte, 16384), maxRecord)
	var trace struct{ GatewayRequestID string }
	if !scan.Scan() || json.Unmarshal(scan.Bytes(), &trace) != nil || trace.GatewayRequestID == "" {
		return errors.New("missing gateway request ID")
	}
	for scan.Scan() {
		var event struct{ Type string }
		line := scan.Bytes()
		if json.Unmarshal(line, &event) != nil || event.Type == "" {
			return errors.New("invalid upstream event")
		}
		if event.Type == "response.completed" {
			if err := f.Receiver.RecordProvider(f.Execution, reservation.RequestSHA256, trace.GatewayRequestID, line); err != nil {
				return err
			}
			return emit(line)
		}
		if err := emit(line); err != nil {
			return err
		}
	}
	if err := scan.Err(); err != nil {
		return err
	}
	return errors.New("upstream call ended without confirmed usage")
}

func (f Forwarder) ServeHTTP(w http.ResponseWriter, r *http.Request) { //nolint:gocritic // Snapshot the finance binding per HTTP request.
	if r.Method != "POST" || r.URL.Path != "/v1/responses" {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRecord))
	if err != nil {
		http.Error(w, "invalid provider request", 400)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	begun := false
	err = f.stream(r.Context(), raw, func(event []byte) error {
		var e struct{ Type string }
		if err := json.Unmarshal(event, &e); err != nil {
			return err
		}
		begun = true
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Type, event); err != nil {
			return err
		}
		return http.NewResponseController(w).Flush()
	})
	if err != nil && !begun {
		http.Error(w, "upstream accounting unavailable", http.StatusBadGateway)
		return
	}
}

// Only the assigned job envelope varies. Every other byte of meaning in the
// CLI request (including instructions, tools, extra messages and metadata)
// must match a profile approved locally by the operator before external count.
// ProfileSHA256 derives an offline approval digest from an observed CLI
// request using the same output cap and canonicalization as actual forwarding.
func ProfileSHA256(raw []byte, maxOutput int64) (string, error) {
	body, err := cappedRequest(raw, maxOutput)
	if err != nil {
		return "", err
	}
	return requestProfile(body)
}

func cappedRequest(raw []byte, maxOutput int64) ([]byte, error) {
	var data map[string]json.RawMessage
	if maxOutput <= 0 || len(raw) > maxRecord || json.Unmarshal(raw, &data) != nil || data == nil {
		return nil, errors.New("invalid provider request or output limit")
	}
	if v, ok := data["max_output_tokens"]; ok {
		var asked int64
		if json.Unmarshal(v, &asked) != nil || asked <= 0 {
			return nil, errors.New("invalid CLI output limit")
		}
		if asked < maxOutput {
			maxOutput = asked
		}
	}
	data["max_output_tokens"], _ = json.Marshal(maxOutput)
	body, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return formatRequest(body, false)
}

var volatileItemID = regexp.MustCompile(`^(at|msg)_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var scratchPath = regexp.MustCompile(`/tmp/arun-cli-[0-9a-z_]{8}/(workspace|codex/skills/\.system)`)

func requestProfile(body []byte) (string, error) {
	canonical, err := formatRequest(body, true)
	if err != nil {
		return "", err
	}
	return digest(canonical), nil
}

func formatRequest(body []byte, template bool) ([]byte, error) {
	var data map[string]json.RawMessage
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, err
	}
	// Optional client identifiers are unnecessary for one stateless call.
	// Discard them from transmission as well as from the profile.
	delete(data, "prompt_cache_key")
	delete(data, "client_metadata")
	var msgs []map[string]json.RawMessage
	if err := json.Unmarshal(data["input"], &msgs); err != nil {
		return nil, err
	}
	n := 0
	for _, msg := range msgs {
		var role, kind string
		if raw, ok := msg["type"]; ok {
			if err := json.Unmarshal(raw, &kind); err != nil {
				return nil, errors.New("invalid CLI item type")
			}
		}
		if id, ok := msg["id"]; ok && (kind == "message" || kind == "additional_tools") {
			var value string
			if json.Unmarshal(id, &value) != nil || !volatileItemID.MatchString(value) {
				return nil, errors.New("invalid CLI item identifier")
			}
			delete(msg, "id")
		}
		if json.Unmarshal(msg["role"], &role) != nil || (role != "user" && role != "developer") || msg["content"] == nil {
			continue
		}
		var parts []map[string]json.RawMessage
		if err := json.Unmarshal(msg["content"], &parts); err != nil {
			return nil, err
		}
		for _, part := range parts {
			var txt, typ string
			if json.Unmarshal(part["type"], &typ) != nil || typ != "input_text" || json.Unmarshal(part["text"], &txt) != nil {
				continue
			}
			if role == "developer" || strings.HasPrefix(txt, "<environment_context>") {
				txt = scratchPath.ReplaceAllString(txt, "/tmp/arun-cli-work/$1")
				part["text"], _ = json.Marshal(txt)
			}
			if role != "user" {
				continue
			}
			prefix, tail, ok := strings.Cut(txt, "\nARUN_JOB ")
			if !ok {
				continue
			}
			replacement := "<assigned>"
			if !template {
				var env struct {
					JobSHA256   string        `json:"jobSHA256"`
					ExecutionID string        `json:"executionID"`
					Nonce       string        `json:"nonce"`
					Edits       []native.Edit `json:"edits"`
				}
				d := json.NewDecoder(strings.NewReader(tail))
				d.DisallowUnknownFields()
				if err := d.Decode(&env); err != nil {
					return nil, err
				}
				if err := d.Decode(new(any)); err != io.EOF {
					return nil, errors.New("trailing job envelope data")
				}
				nonce, err := hex.DecodeString(env.Nonce)
				if err != nil || len(nonce) != 16 || hex.EncodeToString(nonce) != env.Nonce {
					return nil, errors.New("invalid job nonce")
				}
				encoded, err := json.Marshal(env)
				if err != nil {
					return nil, err
				}
				replacement = string(encoded)
			}
			part["text"], _ = json.Marshal(prefix + "\nARUN_JOB " + replacement)
			n++
		}
		msg["content"], _ = json.Marshal(parts)
	}
	if n != 1 {
		return nil, errors.New("missing or repeated job envelope")
	}
	data["input"], _ = json.Marshal(msgs)
	canonical, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return canonical, nil
}
