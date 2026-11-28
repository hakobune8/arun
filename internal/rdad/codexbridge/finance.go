// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

type FinanceReceipt struct {
	Operation     string `json:"operation"`
	RequestSHA256 string `json:"requestSHA256"`
	ExecutionID   string `json:"executionID"`
	Attempt       int    `json:"attempt"`
	Generation    int    `json:"generation"`
	Phase         string `json:"phase"`
	PriceVersion  string `json:"priceVersion"`
	MaxTokens     int64  `json:"maxTokens"`
	MaxJPY        int64  `json:"maxJPY"`
}

func (f *FinanceReceipt) matches(s *SendReservation) bool {
	return f.Operation != "" && f.RequestSHA256 == s.RequestSHA256 && f.ExecutionID == s.Execution && f.Attempt == s.Attempt && f.Generation == s.Generation && f.Phase == s.Phase && f.PriceVersion != "" && f.MaxJPY > 0 && f.MaxTokens >= s.Input+s.MaxOutput && f.MaxTokens <= s.Reserved
}

func toolJSON(ctx context.Context, path string, body []byte, dest any) error {
	cmd, err := tool(ctx, path, body)
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(out, 65537))
	out.Close()
	if err := errors.Join(err, cmd.Wait()); err != nil {
		return err
	}
	if len(raw) > 65536 {
		return errors.New("oversized operator response")
	}
	return json.Unmarshal(raw, dest)
}

type inputCount struct {
	RequestSHA256 string `json:"requestSHA256"`
	InputTokens   int64  `json:"inputTokens"`
}

// A crash between the exclusive claim and the persisted count is unresolved.
// The counting endpoint may have seen the input already, so do not retry.
func (f *Forwarder) count(ctx context.Context, root string, body []byte, job *rdad.Dispatch) (int64, error) {
	state := filepath.Join(root, "upstream-count")
	sha := digest(body)
	var count inputCount
	if err := f.Receiver.fenced(ctx, job, func() error { return protectedfs.ClaimDirectory(state) }); err == nil {
		if err := publish(filepath.Join(state, "request.sha256"), []byte(sha)); err != nil {
			return 0, err
		}
		if err := toolJSON(ctx, f.Counter, body, &count); err != nil {
			return 0, err
		}
		if count.RequestSHA256 != sha || count.InputTokens <= 0 {
			return 0, errors.New("count does not identify this exact request")
		}
		if err := recordJSON(filepath.Join(state, "count.json"), count); err != nil {
			return 0, err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return 0, err
	} else {
		if err := privateDir(state); err != nil {
			return 0, err
		}
		claim, err := readRecord(filepath.Join(state, "request.sha256"))
		if err != nil || string(claim) != sha {
			return 0, errors.New("different or incomplete upstream count claim")
		}
		if err = loadJSON(filepath.Join(state, "count.json"), &count); err != nil {
			return 0, errors.New("original upstream count unresolved")
		}
	}
	if count.RequestSHA256 != sha || count.InputTokens <= 0 {
		return 0, errors.New("invalid original count")
	}
	return count.InputTokens, nil
}
