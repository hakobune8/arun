// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package verifylink

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakobune8/arun/internal/rdad/verify"
)

func TestReceiptRequiresPinnedSignerAndExactJob(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := Client{Config: Config{Executable: filepath.Join(t.TempDir(), "verify"), PublicKey: hex.EncodeToString(pub), TargetOS: "linux"}}
	j := Job{Version: Version, Request: verify.Request{Commit: strings.Repeat("1", 40), ExecutionID: "exec-test", AttemptID: "attempt-1"}, Contract: verify.Contract{Version: "v1", TargetOS: "linux", Conditions: []verify.Condition{{ID: "document", Path: "doc.txt", SHA256: strings.Repeat("a", 64)}}}}
	digest, err := verify.ContractDigest(j.Contract)
	if err != nil {
		t.Fatal(err)
	}
	id, err := JobID(&j)
	if err != nil {
		t.Fatal(err)
	}
	p := Payload{Version: Version, JobID: id, Result: verify.Result{Status: verify.Pass, Manifest: verify.Manifest{Request: j.Request, ContractSHA256: digest, ContractVersion: "v1", ActualOS: "linux", TargetOS: "linux", Status: verify.Pass}}}
	encode := func(p Payload, key ed25519.PrivateKey) []byte {
		body, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(Envelope{Payload: body, Signature: ed25519.Sign(key, body)})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	valid := encode(p, key)
	lookup := j
	lookup.Version, lookup.ReadOnly = lookupVersion, true
	if _, err = c.authenticate(&lookup, valid); err != nil {
		t.Fatalf("read-only lookup cannot recover signed job: %v", err)
	}
	lookup.Request.AttemptID = "other"
	if _, err = c.authenticate(&lookup, valid); err == nil {
		t.Fatal("read-only lookup accepted other attempt")
	}
	if _, err = c.authenticate(&j, valid); err != nil {
		t.Fatal(err)
	}
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.authenticate(&j, encode(p, other)); err == nil {
		t.Fatal("unregistered signer accepted")
	}
	for name, change := range map[string]func(*Payload){
		"job":       func(p *Payload) { p.JobID = strings.Repeat("0", 64) },
		"commit":    func(p *Payload) { p.Result.Manifest.Commit = strings.Repeat("2", 40) },
		"contract":  func(p *Payload) { p.Result.Manifest.ContractSHA256 = strings.Repeat("f", 64) },
		"execution": func(p *Payload) { p.Result.Manifest.ExecutionID = "exec-other" },
		"attempt":   func(p *Payload) { p.Result.Manifest.AttemptID = "attempt-other" },
		"os":        func(p *Payload) { p.Result.Manifest.ActualOS = "darwin" },
		"status":    func(p *Payload) { p.Result.Manifest.Status = verify.Fail },
	} {
		t.Run(name, func(t *testing.T) {
			changed := p
			change(&changed)
			if _, err := c.authenticate(&j, encode(changed, key)); err == nil {
				t.Fatal("mismatched receipt accepted")
			}
		})
	}
}
