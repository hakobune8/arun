// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package localipc

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestExchangePreservesFrame(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket fixture")
	}
	dir, err := os.MkdirTemp("/tmp", "arun-verify-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "verify.sock")
	server, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if err := os.Chmod(path, 0o660); err != nil {
		t.Fatal(err)
	}
	const job, receipt = "{\"Version\":1}\n", "{\"Payload\":\"fixture\"}\n"
	serverResult := make(chan error, 1)
	go func() {
		conn, err := server.AcceptUnix()
		if err != nil {
			serverResult <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		raw, err := io.ReadAll(conn) // the verifier reads until the Controller half-closes its write side
		if err != nil || string(raw) != job {
			serverResult <- fmt.Errorf("unexpected verification request: %q, %v", raw, err)
			return
		}
		_, err = io.WriteString(conn, receipt)
		serverResult <- err
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := Exchange(ctx, path, []byte(job), 128)
	if err != nil || string(out) != receipt {
		t.Fatalf("verification exchange: %q, %v", out, err)
	}
	if err := <-serverResult; err != nil {
		t.Fatal(err)
	}
}
