// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

// Local stand-in for the registered stdio tools used by the bridge tests.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func run(path string, args []string, body []byte) error {
	dir := filepath.Dir(path)
	name := strings.TrimSuffix(filepath.Base(path), ".exe")
	mark := func(name string, flags int) error {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|flags, 0o600)
		if err != nil {
			return err
		}
		_, err = f.WriteString("1")
		return errors.Join(err, f.Close())
	}
	switch name {
	case "observer":
		if len(args) != 1 {
			return errors.New("observer needs an answer file")
		}
		answer, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(answer)
		return err
	case "count":
		if err := mark("counted", os.O_EXCL); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"requestSHA256": fmt.Sprintf("%x", sha256.Sum256(body)), "inputTokens": 5})
	case "counter":
		return errors.Join(mark("invoked", os.O_APPEND), errors.New("count failed"))
	case "send":
		var req struct {
			MaxOutput int64 `json:"max_output_tokens"`
		}
		if json.Unmarshal(body, &req) != nil || req.MaxOutput != 4 {
			return errors.New("unexpected output limit")
		}
		if err := mark("sent", os.O_EXCL); err != nil {
			return err
		}
		_, err := fmt.Fprintln(os.Stdout, `{"gatewayRequestID":"gateway-id"}
{"type":"response.completed","response":{"status":"completed","id":"resp_real_fixture","usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7,"input_tokens_details":{"cached_tokens":3}}}}`)
		return err
	case "finance":
		var request map[string]any
		if err := json.Unmarshal(body, &request); err != nil {
			return err
		}
		if err := mark("financed", os.O_EXCL); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"operation": "fixture-reserve", "priceVersion": "test-price", "maxJPY": 5,
			"requestSHA256": request["requestSHA256"], "executionID": request["execution"], "attempt": request["attempt"],
			"generation": request["generation"], "phase": request["phase"], "maxTokens": request["reserved"],
		})
	default:
		return fmt.Errorf("unknown operator %q", name)
	}
}

func main() {
	body, err := io.ReadAll(os.Stdin)
	if err == nil {
		err = run(os.Args[0], os.Args[1:], body)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
