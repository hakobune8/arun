// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
	"github.com/lib/pq"
)

type controlRuntime struct {
	digest        string
	db            *sql.DB
	holder        string
	standby, peer *http.Server
}

func controlSecret(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() || !protectedfs.Private(path, info) {
		return nil, rdad.ErrInvalid
	}
	return readWorkerRecord(path, 32<<10)
}

func controlConnector(raw []byte) (*pq.Connector, error) {
	dsn := strings.TrimSpace(string(raw))
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgresql" || u.Hostname() == "" || u.User.Username() == "" || len(u.Path) < 2 || u.Fragment != "" {
		return nil, rdad.ErrInvalid
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || q.Get("sslmode") != "verify-full" || !filepath.IsAbs(q.Get("sslrootcert")) || q.Get("connect_timeout") != "5" || len(q) != 3 {
		return nil, rdad.ErrInvalid
	}
	for _, values := range q {
		if len(values) != 1 {
			return nil, rdad.ErrInvalid
		}
	}
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		return nil, rdad.ErrInvalid
	}
	return connector, nil
}

func (s *Server) sharedRuntime() (*controlRuntime, error) {
	if s.projects == nil || s.server.TLSConfig == nil || !s.auth.enabled() {
		return nil, rdad.ErrInvalid
	}
	digest := os.Getenv("ARUN_CONTROL_DIGEST")
	if b, err := hex.DecodeString(digest); err != nil || len(b) != 32 || strings.ToLower(digest) != digest {
		return nil, rdad.ErrInvalid
	}
	holder := os.Getenv("ARUN_CONTROL_ID")
	peer := os.Getenv("ARUN_CONTROL_PEER")
	target, err := url.Parse(peer)
	if err != nil || holder == "" || target.Hostname() == "" || target.Port() != "9443" || peer != "https://"+target.Host {
		return nil, rdad.ErrInvalid
	}
	ca, err := readWorkerRecord(os.Getenv("ARUN_CONTROL_CA_FILE"), 32<<10)
	pool := x509.NewCertPool()
	if err != nil || !pool.AppendCertsFromPEM(ca) {
		return nil, rdad.ErrInvalid
	}
	key, err := controlSecret(os.Getenv("ARUN_CONTROL_KEY_FILE"))
	if err != nil {
		return nil, rdad.ErrInvalid
	}
	cert, err := readWorkerRecord(os.Getenv("ARUN_CONTROL_CERT_FILE"), 32<<10)
	if err != nil {
		return nil, rdad.ErrInvalid
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, rdad.ErrInvalid
	}
	origin := strings.TrimPrefix(strings.TrimSpace(os.Getenv("ARUN_PUBLIC_URL")), "https://")
	proxy, err := StandbyHandler(origin, peer, pool, &pair)
	if err != nil {
		return nil, err
	}
	raw, err := controlSecret(os.Getenv("ARUN_CONTROL_DSN_FILE"))
	if err != nil {
		return nil, rdad.ErrInvalid
	}
	connector, err := controlConnector(raw)
	if err != nil {
		return nil, err
	}
	host, port, err := net.SplitHostPort(s.server.Addr)
	if err != nil || port == "9443" {
		return nil, rdad.ErrInvalid
	}
	peerTLS := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
		Certificates: []tls.Certificate{pair},
	}
	return &controlRuntime{
		digest: digest,
		db:     sql.OpenDB(connector),
		holder: holder,
		standby: &http.Server{
			Addr:              s.server.Addr,
			Handler:           publicWebHandler(origin, proxy),
			TLSConfig:         s.server.TLSConfig.Clone(),
			ReadHeaderTimeout: 10 * time.Second,
		},
		peer: &http.Server{
			Addr:              net.JoinHostPort(host, "9443"),
			Handler:           s.ControlPeer(target.Hostname()),
			TLSConfig:         peerTLS,
			ReadHeaderTimeout: 10 * time.Second,
		},
	}, nil
}

// Only a lost election permits forwarding. A damaged or inactive ledger
// must not turn into a local writable catalog or an endless proxy loop.
func (s *Server) elect(ctx context.Context, rt *controlRuntime, interval time.Duration) error {
	check, stop := context.WithTimeout(ctx, 5*time.Second)
	targetErr := rdad.CheckControlTarget(check, rt.db, rt.digest, s.remoteHost())
	stop()
	if targetErr != nil {
		return errors.New("shared control target unavailable or not approved")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var stopped chan error
	defer func() {
		if stopped != nil {
			_ = rt.standby.Close()
		}
	}()
	for {
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		writer, err := rdad.AcquireWriter(attempt, rt.db, rt.holder)
		cancel()
		if ctx.Err() != nil {
			return http.ErrServerClosed
		}
		if err == nil {
			if stopped != nil {
				_ = rt.standby.Close()
				if e := <-stopped; !errors.Is(e, http.ErrServerClosed) {
					return e
				}
			}
			if err := writer.RequireActive(ctx, rt.digest, s.remoteHost()); err != nil {
				return errors.New("cannot confirm activated control migration")
			}
			if err := s.BindControl(ctx, writer); err != nil {
				return errors.New("cannot read control registrations")
			}
			return nil
		}
		if !errors.Is(err, rdad.ErrFenced) {
			return errors.New("shared control unavailable")
		}
		if stopped == nil {
			stopped = make(chan error, 1)
			go func() { stopped <- rt.standby.ListenAndServeTLS("", "") }()
		}
		select {
		case <-ctx.Done():
			return http.ErrServerClosed
		case err := <-stopped:
			return err
		case <-ticker.C:
		}
	}
}

// Both ingress paths share the active server lifecycle. Stop and drain the
// peer before Start joins the project workers and releases the local lease.
func (s *Server) servePair(peer *http.Server) error {
	done := make(chan error, 1)
	go func() {
		err := peer.ListenAndServeTLS("", "")
		if !errors.Is(err, http.ErrServerClosed) {
			_ = s.server.Close()
		}
		done <- err
	}()
	err := s.server.ListenAndServeTLS("", "")
	s.rdadCancel()
	_ = peer.Shutdown(context.Background())
	if peerErr := <-done; !errors.Is(peerErr, http.ErrServerClosed) {
		return peerErr
	}

	return err
}
