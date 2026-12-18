// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestWP07ReviewComparison(t *testing.T) {
	raw, err := os.ReadFile("../../../scripts/v08/review.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Actor, Repo, Action, Doc, Version string
		Revoked, Want                           bool
	}
	if json.Unmarshal(raw, &cases) != nil || len(cases) != 6 {
		t.Fatal("comparison cases")
	}
	for i := range cases {
		c := &cases[i]
		t.Run(c.Name, func(t *testing.T) {
			catalog := NewCatalog(func(actor string, id Identity, role CatalogRole) bool {
				return actor == "operator" && role == CatalogOperator || actor == "owner" && role == CatalogReviewRFC && id.Project == "alpha"
			}, time.Now)
			body := []byte("same synthetic text")
			ref := Original{ID: "source", Version: "1", SHA256: hash(body), Source: "fixture:source"}
			id := Identity{Project: c.Repo, Generation: 1}
			route := "review"
			if c.Repo == "private" {
				route = "internal"
			}
			if err := catalog.RegisterOriginal("operator", id, ref, body, time.Now().Add(time.Hour), map[Permission]string{ReadOriginal: route}); err != nil {
				t.Fatal(err)
			}
			if err := catalog.ApproveOriginal("operator", id, ref); err != nil {
				t.Fatal(err)
			}
			if c.Revoked {
				if err := catalog.RevokeOriginal("operator", id, ref); err != nil {
					t.Fatal(err)
				}
			}
			ref.ID, ref.Version = c.Doc, c.Version
			if got := c.Action == "review" && catalog.CanReviewOriginals(c.Actor, id, "review", []Original{ref}); got != c.Want {
				t.Fatalf("review = %t", got)
			}
		})
	}
}
