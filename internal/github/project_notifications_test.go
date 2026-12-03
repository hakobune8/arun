// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type notificationTransport func(*http.Request) (*http.Response, error)

func (f notificationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProjectNotificationScopedPostAndReadback(t *testing.T) {
	ctx := context.Background()
	fixture := newProjectFixture(t)
	fixture.issues[1] = fixtureIssue(1, "private issue text")
	var comments []map[string]any
	posts, claims := 0, 0
	user := map[string]any{"id": int64(212), "login": "approver", "type": "User"}
	client := ProjectGitHub{transport: notificationTransport(func(r *http.Request) (*http.Response, error) {
		const issuePath = "/repos/Org/renamed/issues/1"
		switch r.URL.Path {
		case "/user/212", "/repos/Org/renamed/collaborators/approver/permission", issuePath + "/comments":
		default:
			return fixture.RoundTrip(r)
		}
		if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" || r.Header.Get("Authorization") != "Bearer install-token" {
			t.Fatalf("unexpected GitHub destination or credential: %s", r.URL)
		}
		rec := httptest.NewRecorder()
		switch r.URL.Path {
		case "/user/212":
			_ = json.NewEncoder(rec).Encode(user)
		case "/repos/Org/renamed/collaborators/approver/permission":
			_ = json.NewEncoder(rec).Encode(map[string]any{"permission": "read", "user": user})
		default:
			if r.Method == http.MethodGet {
				if r.URL.Query().Get("page") != "1" {
					t.Fatal("unexpected comment page")
				}
				if comments == nil {
					_ = json.NewEncoder(rec).Encode([]any{})
				} else {
					_ = json.NewEncoder(rec).Encode(comments)
				}
				break
			}
			if r.Method != http.MethodPost || claims != posts+1 || fixture.scopes[len(fixture.scopes)-1] != "write" {
				t.Fatal("comment POST was admitted without the scoped claim")
			}
			posts++
			var input struct{ Body string }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil ||
				!strings.HasPrefix(input.Body, "@approver ") || !strings.HasSuffix(input.Body, notificationFooter("notice-1")) {
				t.Fatalf("unexpected comment body: %q %v", input.Body, err)
			}
			comments = append(comments, map[string]any{"id": int64(91), "issue_url": issueProbeAPI + issuePath,
				"html_url": "https://github.com/Org/renamed/issues/1#issuecomment-91", "body": input.Body,
				"user": map[string]any{"id": 77, "login": testBot, "type": "Bot"}})
			return nil, errors.New("response lost after comment commit")
		}
		return rec.Result(), nil
	})}
	target := ProjectNotificationTarget{InstallationID: 42, RepositoryID: 321, IssueID: 1001, Number: 1}
	recipient := ProjectNotificationRecipient{UserID: 212, Login: "approver"}
	body := "@approver Phase"
	claim := func(botID int64) error {
		if botID != 77 {
			t.Fatalf("wrong bot: %d", botID)
		}
		claims++
		return nil
	}
	if _, err := client.CreateProjectNotification(ctx, target, recipient, body, "notice-1", claim); !errors.Is(err, ErrProjectCommentUnknown) {
		t.Fatalf("uncertain post: %v", err)
	}
	if found, ok, err := client.FindProjectNotification(ctx, target, "notice-1", 77); err != nil || !ok || found.ID != 91 {
		t.Fatalf("readback: %+v %t %v", found, ok, err)
	}
	if result, err := client.CreateProjectNotification(ctx, target, recipient, body, "notice-1", claim); err != nil || result.ID != 91 || posts != 1 {
		t.Fatalf("restored outbox would duplicate the comment: %+v %d %v", result, posts, err)
	}
	user["login"] = "renamed-approver"
	if _, err := client.CreateProjectNotification(ctx, target, recipient, body, "notice-2", claim); !errors.Is(err, ErrProjectCommentNotSent) || posts != 1 || claims != 2 {
		t.Fatalf("renamed recipient: %d %d %v", claims, posts, err)
	}
	wrongIssue := target
	wrongIssue.IssueID++
	if _, err := client.CreateProjectNotification(ctx, wrongIssue, recipient, body, "notice-2", claim); !errors.Is(err, ErrProjectGitHubTarget) || claims != 2 {
		t.Fatalf("wrong Issue identity: %v", err)
	}
	if _, ok, err := client.FindProjectNotification(ctx, target, "notice-1", 88); ok || !errors.Is(err, ErrProjectGitHubDenied) {
		t.Fatalf("readback with a changed bot: %t %v", ok, err)
	}
}

func TestProjectNotificationClassifiesRefusedPosts(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		retryAfter    string
		rateRemaining string
		body          string
		wantDelay     time.Duration
		wantDenied    bool
	}{
		{"invalid comment", http.StatusUnprocessableEntity, "", "", "", 0, false},
		{"permission denied", http.StatusForbidden, "", "", "", 0, true},
		{"permission denied with quota room", http.StatusForbidden, "", "50",
			`{"message":"Resource not accessible by integration","details":"secondary rate limit"}`, 0, true},
		{"rate limited", http.StatusTooManyRequests, "125", "", "", 125 * time.Second, false},
		{"rate limited without a delay", http.StatusTooManyRequests, "", "", "", time.Minute, false},
		{"secondary limit with retry header", http.StatusForbidden, "80", "", "", 80 * time.Second, false},
		{"secondary limit reported in body", http.StatusForbidden, "", "50",
			`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`,
			time.Minute, false},
		{"malformed error mentioning secondary limit", http.StatusForbidden, "", "50",
			`{"message":"You have exceeded a secondary rate limit."`, 0, true},
		{"oversized error mentioning secondary limit", http.StatusForbidden, "", "50",
			`{"message":"You have exceeded a secondary rate limit."}` + strings.Repeat(" ", 64<<10), 0, true},
		{"primary limit", http.StatusForbidden, "", "0", "", time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newProjectFixture(t)
			fixture.issues[1] = fixtureIssue(1, "example")
			user := map[string]any{"id": int64(212), "login": "approver", "type": "User"}
			client := ProjectGitHub{transport: notificationTransport(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				switch r.URL.Path {
				case "/user/212":
					_ = json.NewEncoder(rec).Encode(user)
				case "/repos/Org/renamed/collaborators/approver/permission":
					_ = json.NewEncoder(rec).Encode(map[string]any{"permission": "read", "user": user})
				case "/repos/Org/renamed/issues/1/comments":
					if r.Method == http.MethodPost {
						rec.Header().Set("Retry-After", tc.retryAfter)
						if tc.rateRemaining != "" {
							rec.Header().Set("X-RateLimit-Remaining", tc.rateRemaining)
							rec.Header().Set("X-RateLimit-Reset", "1")
						}
						rec.WriteHeader(tc.status)
						_, _ = rec.WriteString(tc.body)
					} else {
						_ = json.NewEncoder(rec).Encode([]any{})
					}
				default:
					return fixture.RoundTrip(r)
				}
				return rec.Result(), nil
			})}
			target := ProjectNotificationTarget{InstallationID: 42, RepositoryID: 321, IssueID: 1001, Number: 1}
			recipient := ProjectNotificationRecipient{UserID: 212, Login: "approver"}
			_, err := client.CreateProjectNotification(context.Background(), target, recipient, "@approver Phase", "notice-1", func(int64) error { return nil })
			if errors.Is(err, ErrProjectGitHubDenied) != tc.wantDenied {
				t.Fatalf("unexpected access classification: %v", err)
			}
			if tc.wantDelay == 0 {
				if !errors.Is(err, ErrProjectCommentRejected) {
					t.Fatalf("expected definitive rejection, got %v", err)
				}
				return
			}
			var limited *ProjectCommentRateLimit
			if !errors.As(err, &limited) || limited.RetryAfter != tc.wantDelay {
				t.Fatalf("expected rate limit delay %v, got %+v (%v)", tc.wantDelay, limited, err)
			}
		})
	}
}
