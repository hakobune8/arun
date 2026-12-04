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
			text = "<Retention><Mode>" + mode + "</Mode><RetainUntilDate>" + until.Format(time.RFC3339) + "</RetainUntilDate></Retention>"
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
