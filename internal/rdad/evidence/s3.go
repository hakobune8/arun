// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package evidence

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verifylink"
	"github.com/minio/minio-go/v7"
)

type S3 struct{ Client *minio.Client }

// S3Originals binds the versioned transport to the documents bucket. A document
// uses its own namespace and does not use the verifier's receipt format.
type S3Originals struct {
	S3     S3
	Bucket string
}

func (s S3Originals) OriginalStoreID() string {
	if s.S3.Client == nil || s.Bucket == "" {
		return ""
	}
	return digest([]byte(s.S3.Client.EndpointURL().String() + "\x00" + s.Bucket))
}

func (s S3Originals) EnsureOriginal(ctx context.Context, id string, raw []byte, until time.Time) (string, error) {
	key, err := originalObjectKey(id)
	if err != nil || s.S3.Client == nil || s.Bucket == "" || len(raw) == 0 || until.IsZero() {
		return "", ErrConflict
	}
	return s.S3.ensureKey(ctx, s.Bucket, key, "application/octet-stream", raw, until)
}

func (s S3Originals) ReadOriginal(ctx context.Context, id, version string, until time.Time, size int) ([]byte, error) {
	key, err := originalObjectKey(id)
	if err != nil || s.S3.Client == nil || s.Bucket == "" || version == "" || version == "null" || until.IsZero() || size < 1 {
		return nil, ErrConflict
	}
	return s.S3.readKey(ctx, key, Reference{Bucket: s.Bucket, Version: version}, until, int64(size), false)
}

func originalObjectKey(id string) (string, error) {
	value, err := hex.DecodeString(id)
	if err != nil || len(value) != 32 || hex.EncodeToString(value) != id {
		return "", ErrConflict
	}
	return "originals/v1/" + id, nil
}

func (s S3) Ensure(ctx context.Context, bucket, id string, raw []byte, until time.Time) (string, error) {
	return s.ensureKey(ctx, bucket, "evidence/v1/"+id, "application/json", raw, until)
}

func (s S3) ensureKey(ctx context.Context, bucket, key, contentType string, raw []byte, until time.Time) (string, error) {
	previous, lookupErr := s.lookupKey(ctx, bucket, key)
	if lookupErr == nil {
		return previous, nil
	}
	if !errors.Is(lookupErr, ErrObjectAbsent) {
		return "", lookupErr
	}
	opts := minio.PutObjectOptions{ContentType: contentType, Mode: minio.Compliance, RetainUntilDate: until, DisableMultipart: true, SendContentMd5: true}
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
	version, lookupErr := s.lookupKey(ctx, bucket, key)
	if lookupErr != nil {
		return "", errors.Join(err, lookupErr)
	}
	return version, nil
}

func (s S3) Lookup(ctx context.Context, bucket, id string) (string, error) {
	return s.lookupKey(ctx, bucket, "evidence/v1/"+id)
}

func (s S3) lookupKey(ctx context.Context, bucket, key string) (string, error) {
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
	return s.readKey(ctx, "evidence/v1/"+id, ref, until, verifylink.MaxFrameBytes, false)
}

func (s S3) ReadExactRetention(ctx context.Context, id string, ref Reference, until time.Time) ([]byte, error) {
	return s.readKey(ctx, "evidence/v1/"+id, ref, until, verifylink.MaxFrameBytes, true)
}

func (s S3) readKey(ctx context.Context, key string, ref Reference, until time.Time, maxBytes int64, exact bool) ([]byte, error) {
	opts := minio.GetObjectOptions{VersionID: ref.Version}
	info, err := s.Client.StatObject(ctx, ref.Bucket, key, opts)
	if err != nil {
		return nil, err
	}
	if info.VersionID != ref.Version || info.Size < 1 || info.Size > maxBytes {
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
