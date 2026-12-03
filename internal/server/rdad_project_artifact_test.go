// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"image"
	"image/jpeg"
	"testing"
)

func TestReviewJPEG(t *testing.T) {
	var data bytes.Buffer
	if err := jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 4, 6)), nil); err != nil {
		t.Fatal(err)
	}
	if got := reviewImageType(data.Bytes()); got != "image/jpeg" {
		t.Fatalf("review type = %q, want image/jpeg", got)
	}
	if got := reviewImageType(data.Bytes()[:3]); got != "" {
		t.Fatalf("truncated image was declared as %q", got)
	}
}
