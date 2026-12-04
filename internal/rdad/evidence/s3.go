// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package evidence

import (
	"bytes"
	"context"
	"errors"
	"io"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verifylink"
	"github.com/minio/minio-go/v7"
)

type S3 struct{ Client *minio.Client }

func (s S3) Ensure(ctx context.Context, bucket, id string, raw []byte, until time.Time) (string, error) {
	key := "evidence/v1/" + id
	previous, lookupErr := s.Lookup(ctx, bucket, id)
	if lookupErr == nil {
		return previous, nil
	}
	if !errors.Is(lookupErr, ErrObjectAbsent) {
		return "", lookupErr
	}
	opts := minio.PutObjectOptions{ContentType: "application/json", Mode: minio.Compliance, RetainUntilDate: until, DisableMultipart: true, SendContentMd5: true}
	opts.SetMatchETagExcept("*")
	info, err := s.Client.PutObject(ctx, bucket, key, bytes.NewReader(raw), int64(len(raw)), opts)
	if err == nil {
		if info.VersionID == "" || info.VersionID == "null" {
			return "", ErrConflict
		}
		return info.VersionID, nil
	}
	// The first write may have succeeded before its response was lost. A
	// concurrent retry may also have received a precondition failure. Select
	// only a unique immutable version; never adopt the latest of multiple ones.
	version, lookupErr := s.Lookup(ctx, bucket, id)
	if lookupErr != nil {
		return "", errors.Join(err, lookupErr)
	}
	return version, nil
}

func (s S3) Lookup(ctx context.Context, bucket, id string) (string, error) {
	key := "evidence/v1/" + id
	lookup, cancel := context.WithCancel(ctx)
	defer cancel()
	var version string
	for obj := range s.Client.ListObjects(lookup, bucket, minio.ListObjectsOptions{Prefix: key, WithVersions: true, Recursive: true}) {
		if obj.Err != nil {
			return "", obj.Err
		}
		if obj.Key != key {
			continue
		}
		if version != "" || obj.IsDeleteMarker || obj.VersionID == "" || obj.VersionID == "null" {
			return "", ErrConflict
		}
		version = obj.VersionID
	}
	if version == "" {
		return "", ErrObjectAbsent
	}
	return version, nil
}

func (s S3) Read(ctx context.Context, id string, ref Reference, until time.Time) ([]byte, error) {
	return s.read(ctx, id, ref, until, false)
}

func (s S3) ReadExactRetention(ctx context.Context, id string, ref Reference, until time.Time) ([]byte, error) {
	return s.read(ctx, id, ref, until, true)
}

func (s S3) read(ctx context.Context, id string, ref Reference, until time.Time, exact bool) ([]byte, error) {
	key := "evidence/v1/" + id
	opts := minio.GetObjectOptions{VersionID: ref.Version}
	info, err := s.Client.StatObject(ctx, ref.Bucket, key, opts)
	if err != nil {
		return nil, err
	}
	if info.VersionID != ref.Version || info.Size < 1 || info.Size > verifylink.MaxFrameBytes {
		return nil, ErrConflict
	}
	mode, end, err := s.Client.GetObjectRetention(ctx, ref.Bucket, key, ref.Version)
	if err != nil {
		return nil, err
	}
	if mode == nil || *mode != minio.Compliance || end == nil || end.Before(until) || (exact && !end.Equal(until)) {
		return nil, ErrConflict
	}
	obj, fetched, _, err := (minio.Core{Client: s.Client}).GetObject(ctx, ref.Bucket, key, opts)
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	if fetched.VersionID != ref.Version || fetched.Size != info.Size {
		return nil, ErrConflict
	}
	raw, err := io.ReadAll(io.LimitReader(obj, info.Size+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != info.Size {
		return nil, ErrConflict
	}
	return raw, nil
}

func (s S3) DeleteExpired(ctx context.Context, id string, ref Reference) error {
	key := "evidence/v1/" + id
	info, err := s.Client.StatObject(ctx, ref.Bucket, key, minio.StatObjectOptions{VersionID: ref.Version})
	if err != nil {
		code := minio.ToErrorResponse(err).Code
		if code == "NoSuchVersion" || code == "NoSuchKey" {
			return nil
		}
		return err
	}
	if info.VersionID != ref.Version {
		return ErrConflict
	}
	mode, end, err := s.Client.GetObjectRetention(ctx, ref.Bucket, key, ref.Version)
	if err != nil {
		return err
	}
	if mode == nil || *mode != minio.Compliance || end == nil || time.Now().Before(*end) {
		return ErrConflict
	}
	hold, err := s.Client.GetObjectLegalHold(ctx, ref.Bucket, key, minio.GetObjectLegalHoldOptions{VersionID: ref.Version})
	if err != nil {
		return err
	}
	if hold == nil || *hold != minio.LegalHoldDisabled {
		return ErrConflict
	}
	return s.Client.RemoveObject(ctx, ref.Bucket, key, minio.RemoveObjectOptions{VersionID: ref.Version})
}
