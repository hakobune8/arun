// Copyright 2026 ARUN Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package server

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// configureWebTLS keeps the existing loopback listener unless the operator
// explicitly configures a TLS listener for the control plane.
func (s *Server) configureWebTLS() error {
	host := strings.TrimSpace(os.Getenv("ARUN_RDAD_LISTEN_HOST"))
	certFile := strings.TrimSpace(os.Getenv("ARUN_TLS_CERT_FILE"))
	keyFile := strings.TrimSpace(os.Getenv("ARUN_TLS_KEY_FILE"))
	if host == "" && certFile == "" && keyFile == "" {
		return nil
	}
	if net.ParseIP(host) == nil || certFile == "" || keyFile == "" {
		return errors.New("set ARUN_RDAD_LISTEN_HOST to a bind IP and configure both ARUN_TLS_CERT_FILE and ARUN_TLS_KEY_FILE")
	}
	if !strings.EqualFold(os.Getenv("ARUN_AUTH_REQUIRED"), "true") || !s.auth.oauthConfigured() || strings.TrimSpace(os.Getenv("ARUN_SESSION_SECRET")) == "" {
		return errors.New("the TLS listener requires ARUN_AUTH_REQUIRED=true, ARUN_SESSION_SECRET and GitHub OAuth configuration")
	}
	publicURL := strings.TrimSpace(os.Getenv("ARUN_PUBLIC_URL"))
	origin, err := url.Parse(publicURL)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || publicURL != "https://"+origin.Host {
		return errors.New("ARUN_PUBLIC_URL must be an HTTPS origin without a path, user information, query or fragment")
	}
	if s.auth.RedirectURL != publicURL+"/auth/callback" {
		return errors.New("GITHUB_OAUTH_CALLBACK_URL must be /auth/callback on ARUN_PUBLIC_URL")
	}
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return fmt.Errorf("load Web TLS certificate: %w", err)
	}
	s.server.Addr = net.JoinHostPort(host, strconv.Itoa(s.port))
	s.server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
	s.server.Handler = publicWebHandler(origin.Host, s.server.Handler)
	return nil
}

func publicWebHandler(host string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || !sameHTTPSAuthority(r.Host, host) {
			http.Error(w, "unexpected Web host or transport", http.StatusForbidden)
			return
		}
		// OAuth's top-level GET callback can arrive without Origin. Browser
		// writes, including authentication requests, must identify our origin.
		rawOrigin := r.Header.Get("Origin")
		writes := r.Method != http.MethodGet && r.Method != http.MethodHead
		if (writes && rawOrigin == "") || (rawOrigin != "" && !rdadSameOrigin(r)) {
			http.Error(w, "unexpected Web origin", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Browsers may omit the default port when serializing an HTTPS origin.
func sameHTTPSAuthority(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, ":443"), strings.TrimSuffix(b, ":443"))
}
