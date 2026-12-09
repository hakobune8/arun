// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package evidence

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestS3OriginalsUsesOwnVersionNamespace(t *testing.T) {
	const bucket, version, body = "documents", "document-version", "fixture original"
	id := strings.Repeat("a", 64)
	key := "originals/v1/" + id
	until := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	retention := until
	payloadReads := 0
	client, err := minio.New("fixture.invalid", &minio.Options{Secure: true, Region: "us-east-1", MaxRetries: 1, BucketLookup: minio.BucketLookupPath, Creds: credentials.NewStaticV4("fixture", "fixture", ""), Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		q, h := r.URL.Query(), http.Header{}
		h.Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		text := ""
		if q.Has("versions") {
			if q.Get("prefix") != key {
				t.Fatal("lookup used an unrelated key")
			}
			text = "<ListVersionsResult><Name>documents</Name></ListVersionsResult>"
		} else {
			if r.URL.Path != "/"+bucket+"/"+key {
				t.Fatal("original accessed outside the documents namespace")
			}
			if r.Method == http.MethodPut {
				if r.Header.Get("If-None-Match") != "*" || r.Header.Get("X-Amz-Object-Lock-Mode") != "COMPLIANCE" ||
					r.Header.Get("X-Amz-Object-Lock-Retain-Until-Date") != until.Format(time.RFC3339) ||
					r.Header.Get("Content-Type") != "application/octet-stream" {
					t.Fatal("original PUT lacked its content type or retention controls")
				}
			} else if q.Get("versionId") != version {
				t.Fatal("attempted a read without the bound version")
			}
			h.Set("X-Amz-Version-Id", version)
			h.Set("ETag", `"fixture"`)
			switch {
			case q.Has("retention"):
				text = "<Retention><Mode>COMPLIANCE</Mode><RetainUntilDate>" + retention.Format(time.RFC3339) + "</RetainUntilDate></Retention>"
			case r.Method == http.MethodHead:
				h.Set("Content-Length", fmt.Sprint(len(body)))
			case r.Method == http.MethodGet:
				payloadReads++
				h.Set("Content-Length", fmt.Sprint(len(body)))
				text = body
			}
		}
		size := len(text)
		if r.Method == http.MethodHead {
			size = len(body)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(text)), ContentLength: int64(size), Request: r}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	store := S3Originals{S3: S3{Client: client}, Bucket: bucket}
	ctx := context.Background()
	got, err := store.EnsureOriginal(ctx, id, []byte(body), until)
	if err != nil || got != version {
		t.Fatalf("original version %q: %v", got, err)
	}
	raw, err := store.ReadOriginal(ctx, id, version, until, len(body))
	if err != nil || string(raw) != body || payloadReads != 1 {
		t.Fatalf("exact original read failed: %v", err)
	}
	retention = until.Add(-time.Second)
	if _, err := store.ReadOriginal(ctx, id, version, until, len(body)); err == nil || payloadReads != 1 {
		t.Fatal("read the payload without sufficient retention")
	}
	if _, err := store.ReadOriginal(ctx, id, "", until, len(body)); err == nil || payloadReads != 1 {
		t.Fatal("accepted an unspecified version")
	}
}

// Exercises the real SDK serializer and decoder without opening a socket.
func TestS3ConditionalWriteVersionRetentionAndLegalHold(t *testing.T) {
	ctx := context.Background()
	id := strings.Repeat("a", 64)
	key := "evidence/v1/" + id
	until := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	body := "fixture receipt"
	version := "v-one"
	puts := 0
	copies := 0
	hold := "ON"
	reported := version
	deletes := 0
	mode := "COMPLIANCE"
	var retentionDelta time.Duration
	retentionUnavailable := false
	client, err := minio.New("fixture.invalid", &minio.Options{Secure: true, Region: "us-east-1", MaxRetries: 1, BucketLookup: minio.BucketLookupPath, Creds: credentials.NewStaticV4("fixture", "fixture", ""), Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		h := http.Header{}
		h.Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		text := ""
		status := 200
		switch {
		case q.Has("versions"):
			if q.Get("prefix") != key {
				t.Fatal("lookup queried unrelated prefix")
			}
			text = "<ListVersionsResult><Name>original</Name>"
			for i := 0; i < copies; i++ {
				text += "<Version><Key>" + key + "</Key><VersionId>" + version + "</VersionId><IsLatest>true</IsLatest><LastModified>2026-01-01T00:00:00.000Z</LastModified></Version>"
			}
			text += "</ListVersionsResult>"
		case r.URL.Path != "/original/"+key:
			t.Fatalf("unexpected path %s", r.URL.Path)
		case r.Method == "PUT":
			// The S3 transport checksum for this fixed fixture is independent of the evidence SHA-256.
			if r.Header.Get("If-None-Match") != "*" || r.Header.Get("Content-Md5") != "PZ2eVVxBTD16SSK6mme45g==" || r.Header.Get("X-Amz-Object-Lock-Mode") != "COMPLIANCE" || r.Header.Get("X-Amz-Object-Lock-Retain-Until-Date") != until.Format(time.RFC3339) {
				t.Fatal("conditional or immutable upload header missing")
			}
			// The write succeeded on the server, then the client lost the reply.
			puts++
			copies++
			return nil, io.ErrUnexpectedEOF
		case q.Get("versionId") != version:
			t.Fatal("unversioned object operation")
		case q.Has("retention"):
			if retentionUnavailable {
				return nil, io.ErrUnexpectedEOF
			}
			end := until.Add(retentionDelta)
			text = "<Retention><Mode>" + mode + "</Mode><RetainUntilDate>" + end.Format(time.RFC3339Nano) + "</RetainUntilDate></Retention>"
		case q.Has("legal-hold"):
			text = "<LegalHold><Status>" + hold + "</Status></LegalHold>"
		case r.Method == "HEAD" || r.Method == "GET":
			h.Set("X-Amz-Version-Id", reported)
			h.Set("Content-Length", fmt.Sprint(len(body)))
			h.Set("ETag", `"fixture"`)
			if r.Method == "GET" {
				text = body
			}
		case r.Method == "DELETE":
			deletes++
			status = http.StatusNoContent
		default:
			t.Fatalf("unexpected %s", r.Method)
		}
		size := int64(len(text))
		if r.Method == "HEAD" {
			size = int64(len(body))
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(text)), ContentLength: size, Request: r}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	s := S3{client}
	for i := 0; i < 2; i++ {
		v, err := s.Ensure(ctx, "original", id, []byte(body), until)
		if err != nil || v != version {
			t.Fatalf("reconcile version %q: %v", v, err)
		}
	}
	if puts != 1 {
		t.Fatalf("uploads=%d", puts)
	}
	ref := Reference{"original", version}
	b, err := s.Read(ctx, id, ref, until)
	if err != nil || string(b) != body {
		t.Fatalf("pinned read %q: %v", b, err)
	}
	for _, tc := range []struct {
		name        string
		delta       time.Duration
		unavailable bool
		wantExact   bool
	}{
		{name: "equals", wantExact: true},
		{name: "shorter", delta: -time.Second},
		{name: "longer", delta: time.Second},
		{name: "fractional difference", delta: time.Millisecond},
		{name: "unavailable", unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retentionDelta, retentionUnavailable = tc.delta, tc.unavailable
			b, err := s.ReadExactRetention(ctx, id, ref, until.In(time.FixedZone("JST", 9*60*60)))
			if tc.wantExact && (err != nil || string(b) != body) || !tc.wantExact && (err == nil || len(b) != 0) {
				t.Fatalf("exact read %q: %v", b, err)
			}
		})
	}
	retentionDelta, retentionUnavailable = time.Hour, false
	if _, err := s.Read(ctx, id, ref, until); err != nil {
		t.Fatalf("ordinary read must still accept longer retention: %v", err)
	}
	retentionDelta = 0
	mode = "GOVERNANCE"
	if _, err = s.Read(ctx, id, ref, until); err == nil {
		t.Fatal("accepted weak retention")
	}
	mode = "COMPLIANCE"
	reported = "replacement"
	if _, err = s.Read(ctx, id, ref, until); err == nil {
		t.Fatal("accepted replaced version")
	}
	reported = version
	copies = 2
	if _, err = s.Ensure(ctx, "original", id, []byte(body), until); err == nil {
		t.Fatal("adopted ambiguous version")
	}
	if err = s.DeleteExpired(ctx, id, ref); err == nil {
		t.Fatal("deleted before expiry")
	}
	until = time.Now().UTC().Add(-time.Hour)
	if err = s.DeleteExpired(ctx, id, ref); err == nil {
		t.Fatal("deleted held evidence")
	}
	hold = "OFF"
	if err = s.DeleteExpired(ctx, id, ref); err != nil || deletes != 1 {
		t.Fatalf("delete count=%d: %v", deletes, err)
	}
}
