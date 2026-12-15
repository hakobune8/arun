// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/url"
	"strconv"
	"strings"
	"time"
)

type oauthLoginState struct {
	Nonce       string    `json:"nonce"`
	ExpiresAt   time.Time `json:"expiresAt"`
	ReturnTo    string    `json:"returnTo,omitempty"`
	ReturnUntil time.Time `json:"returnUntil,omitempty"`
}

// Only known project request routes may leave the login flow. The
// fragment is deliberately separate from OAuth's registered redirect URI.
func projectReturnFragment(raw string) string {
	return (&Server{}).projectReturnFragment(raw)
}
func (s *Server) projectReturnFragment(raw string) string {
	if len(raw) > 400 || !strings.HasPrefix(raw, "#") {
		return ""
	}
	path, rawQuery, ok := strings.Cut(raw[1:], "?")
	if !ok {
		return ""
	}
	query, err := url.ParseQuery(rawQuery)
	if err != nil || len(query) == 0 || len(query) > 3 {
		return ""
	}
	parts := strings.Split(path, "/")
	if len(parts) == 2 && parts[0] == "projects" && projectIDPattern.MatchString(parts[1]) {
		for _, key := range []string{"request", "stop"} {
			if values := query[key]; len(query) == 1 && len(values) == 1 && remoteOperationID.MatchString(values[0]) {
				return "#" + path + "?" + query.Encode()
			}
		}
		wp, version := query["execution"], query["revision"]
		if len(query) == 2 && len(wp) == 1 && len(version) == 1 &&
			remoteOperationID.MatchString(wp[0]) && isNotificationDigest(version[0]) {
			return "#" + path + "?" + query.Encode()
		}
		wp, target := query["proposal"], query["target"]
		revision := query["revision"]
		if len(wp) == 1 && remoteOperationID.MatchString(wp[0]) && len(target) == 1 && validProposalReturnTarget(target[0]) &&
			(len(query) == 2 || len(query) == 3 && len(revision) == 1 && isNotificationDigest(revision[0])) {
			return "#" + path + "?" + query.Encode()
		}
	}
	if len(parts) == 3 && parts[0] == "repositories" {
		_, repoErr := s.remoteRepoID(parts[1])
		generation, genErr := strconv.ParseInt(parts[2], 10, 64)
		request := query["request"]
		if repoErr == nil && genErr == nil && generation > 0 && parts[2] == strconv.FormatInt(generation, 10) &&
			len(query) == 1 && len(request) == 1 && remoteOperationID.MatchString(request[0]) {
			return "#" + path + "?" + query.Encode()
		}
	}
	return ""
}

func validProposalReturnTarget(target string) bool {
	parts := strings.Split(target, ":")
	return len(parts) == 3 && strings.HasPrefix(parts[0], "stop-") && strings.HasPrefix(parts[1], "recovery-") &&
		isNotificationDigest(strings.TrimPrefix(parts[0], "stop-")) &&
		isNotificationDigest(strings.TrimPrefix(parts[1], "recovery-")) && isNotificationDigest(parts[2])
}
