// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

// arun-codex-receive exchanges approved jobs with local stdio transports.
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
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hakobune8/arun/internal/rdad/codexbridge"
	"github.com/hakobune8/arun/internal/server"
)

func run() error {
	engine := flag.String("engine", "codex", "registered worker engine (codex or native)")
	grant := flag.String("grant", "", "absolute path to the installed phase grant")
	worker := flag.String("worker", "", "assigned worker identity")
	sha := flag.String("cli-sha256", "", "approved CLI executable SHA-256")
	version := flag.String("cli-version", "", "approved CLI version banner")
	id := flag.String("execution", "", "approved execution ID")
	timeout := flag.Duration("timeout", 2*time.Minute, "maximum transport duration")
	mode := flag.String("mode", "receive", "receive, native-queue, recover, serve, profile, gateway, or gateway-exception")
	nativeSocket := flag.String("native-socket", "", "absolute path to this project's Native worker socket")
	review := flag.String("review-sha256", "", "operator-reviewed digest of the exact evidence packet on stdin")
	port := flag.Uint("port", 0, "TLS loopback port for the pinned CLI")
	cert := flag.String("cert", "", "trusted loopback TLS certificate")
	tlsKey := flag.String("tls-key", "", "trusted loopback TLS key")
	finance := flag.String("finance", "", "operator phase and attempt finance admission executable")
	model := flag.String("model", "", "approved request model")
	profile := flag.String("profile-sha256", "", "approved CLI request profile SHA-256")
	counter := flag.String("counter", "", "operator counter executable")
	transport := flag.String("transport", "", "operator upstream JSONL transport executable")
	maxOutput := flag.Int64("max-output", 0, "forced output token ceiling")
	flag.Parse()
	if *timeout <= 0 || flag.NArg() != 0 {
		return errors.New("invalid invocation")
	}
	if *mode == "profile" {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, (16<<20)+1))
		if err != nil {
			return err
		}
		d, err := codexbridge.ProfileSHA256(b, *maxOutput)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(os.Stdout, d)
		return err
	}
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *mode == "native-queue" {
		if *engine != "native" || *id != "" {
			return errors.New("Native queue requires a Native project without an execution ID")
		}
		r, err := server.NativeReceiver(*grant, *worker, *sha)
		if err != nil {
			return err
		}
		return r.RunNativeQueue(parent, *nativeSocket, *timeout)
	}
	ctx, cancel := context.WithTimeout(parent, *timeout)
	defer cancel()
	var r codexbridge.Receiver
	var err error
	switch *engine {
	case "codex":
		r, err = server.CodexReceiver(*grant, *worker, *version, *sha)
	case "native":
		r, err = server.NativeReceiver(*grant, *worker, *sha)
	default:
		return errors.New("unsupported worker engine")
	}
	if err != nil {
		return err
	}
	switch *mode {
	case "receive":
	case "recover", "gateway-exception":
		const maxPacket = 16 << 20
		packet, err := io.ReadAll(io.LimitReader(os.Stdin, maxPacket+1))
		if err != nil || len(packet) > maxPacket {
			return errors.New("invalid operator evidence packet")
		}
		if *mode == "recover" {
			return r.RecoverObservation(ctx, *id, *review, packet)
		}
		return r.RecordGatewayException(ctx, *id, *review, packet)
	case "gateway":
		var g codexbridge.GatewayReceipt
		buf, err := io.ReadAll(io.LimitReader(os.Stdin, 65537))
		if err != nil {
			return err
		}
		if len(buf) > 65536 || json.Unmarshal(buf, &g) != nil {
			return errors.New("invalid gateway receipt")
		}
		return r.RecordGateway(*id, g)
	case "serve":
		if *engine != "codex" || *port == 0 || *port > 65535 || *maxOutput <= 0 || *counter == "" || *transport == "" || *finance == "" || *model == "" || len(*profile) != 64 {
			return errors.New("missing loopback relay configuration")
		}
		listen, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", *port))
		if err != nil {
			return err
		}
		defer listen.Close()
		srv := &http.Server{Handler: codexbridge.Forwarder{Receiver: r, Execution: *id, MaxOutput: *maxOutput, Counter: *counter, Transport: *transport, Finance: *finance, Model: *model, ProfileSHA256: *profile}, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: *timeout, WriteTimeout: *timeout, MaxHeaderBytes: 65536}
		stopServer := context.AfterFunc(ctx, func() { srv.Close() })
		defer stopServer()
		return srv.ServeTLS(listen, *cert, *tlsKey)
	default:
		return errors.New("unknown mode")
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
