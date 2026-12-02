// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

// Package localipc exchanges bounded frames with operator-owned Unix sockets.
package localipc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
)

func CheckSocket(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("unix socket path must be absolute and clean")
	}
	dir := filepath.Dir(path)
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil || canonical != dir {
		return errors.New("unix socket directory must be canonical")
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0o022 != 0 {
		return errors.New("unix socket directory must be write-protected")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0o002 != 0 {
		return errors.New("unix socket has unsafe permissions or type")
	}
	return nil
}

// Exchange sends one frame, half-closes the request, and reads a bounded reply.
// The operator controls the socket directory and the group allowed to connect.
func Exchange(ctx context.Context, path string, frame []byte, limit int) ([]byte, error) {
	if len(frame) == 0 || len(frame) > limit {
		return nil, errors.New("invalid Unix socket request size")
	}
	if err := CheckSocket(path); err != nil {
		return nil, err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if _, err := io.Copy(conn, bytes.NewReader(frame)); err != nil {
		return nil, err
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		return nil, err
	}
	reply, err := io.ReadAll(io.LimitReader(conn, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(reply) == 0 || len(reply) > limit {
		return nil, errors.New("invalid Unix socket reply size")
	}
	return reply, nil
}
