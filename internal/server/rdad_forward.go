// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
)

// StandbyHandler uses a fixed private upstream and private trust roots.
// The owner receives the original cookie and operation ID and authenticates
// the request itself. An uncertain reply is never retried here.
func StandbyHandler(origin, peer string, roots *x509.CertPool, cert *tls.Certificate) (http.Handler, error) {
	target, err := url.Parse(peer)
	if err != nil || origin == "" || target.Scheme != "https" || target.Hostname() == "" || target.User != nil || target.Path != "" || target.RawQuery != "" || target.Fragment != "" || roots == nil || cert == nil || len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return nil, rdad.ErrInvalid
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{*cert},
	}, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 30 * time.Second, DisableKeepAlives: true}
	return standby(origin, target, transport), nil
}

func standby(origin string, target *url.URL, transport http.RoundTripper) http.Handler {
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(target)
			p.Out.Host = origin
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "operation unconfirmed; reconcile using the same ID", http.StatusServiceUnavailable)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != origin || r.Method == http.MethodConnect || r.Header.Get("Upgrade") != "" {
			http.Error(w, "invalid route", http.StatusBadRequest)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

// ControlPeer is only for a separate internal TLS listener configured with
// RequireAndVerifyClientCert. It must not be mounted on the public ingress.
func (s *Server) ControlPeer(peerDNS string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.control == nil || peerDNS == "" || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 || r.TLS.PeerCertificates[0].VerifyHostname(peerDNS) != nil {
			http.Error(w, "untrusted peer", http.StatusForbidden)
			return
		}
		if err := s.control.Renew(r.Context()); err != nil {
			http.Error(w, "operation unconfirmed", http.StatusServiceUnavailable)
			return
		}
		s.server.Handler.ServeHTTP(w, r)
	})
}

func (s *Server) maintainControl(ctx context.Context) {
	defer s.recoveryWorkers.Done()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.control.Renew(ctx); err != nil {
				s.rdadCancel()
				_ = s.server.Close()
				return
			}
		}
	}
}
