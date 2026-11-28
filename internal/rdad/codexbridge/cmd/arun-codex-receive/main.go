// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

// arun-codex-receive exchanges one approved job with a local stdio transport.
// It emits a JSON dispatch with base64 job bytes, reads a normalized CLI result
// on stdin and emits a final receipt. A completed replay emits only the receipt.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/hakobune8/arun/internal/rdad/codexbridge"
	"github.com/hakobune8/arun/internal/server"
)

func run() error {
	grant := flag.String("grant", "", "absolute path to the installed phase grant")
	worker := flag.String("worker", "", "assigned worker identity")
	sha := flag.String("cli-sha256", "", "approved CLI executable SHA-256")
	version := flag.String("cli-version", "", "approved CLI version banner")
	id := flag.String("execution", "", "approved execution ID")
	timeout := flag.Duration("timeout", 2*time.Minute, "maximum transport duration")
	flag.Parse()
	if *timeout <= 0 || flag.NArg() != 0 {
		return errors.New("invalid invocation")
	}
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(parent, *timeout)
	defer cancel()
	r, err := server.CodexReceiver(*grant, *worker, *version, *sha)
	if err != nil {
		return err
	}
	out := json.NewEncoder(os.Stdout)
	receipt, err := r.Receive(ctx, *id, func(ctx context.Context, b []byte) ([]byte, error) {
		if err := out.Encode(struct {
			Type string `json:"type"`
			Job  []byte `json:"job"`
		}{"dispatch", b}); err != nil {
			return nil, err
		}
		unblock := context.AfterFunc(ctx, func() { os.Stdin.Close() })
		defer unblock()
		dec := json.NewDecoder(io.LimitReader(os.Stdin, (16<<20)+1))
		var reply json.RawMessage
		if err := dec.Decode(&reply); err != nil {
			return nil, err
		}
		return reply, nil
	})
	if err != nil {
		return err
	}
	return out.Encode(struct {
		Type    string              `json:"type"`
		Receipt codexbridge.Receipt `json:"receipt"`
	}{"receipt", receipt})
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
