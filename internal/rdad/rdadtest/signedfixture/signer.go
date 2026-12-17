// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

// Package signedfixture supplies a separate verifier process for synthetic tests.
package signedfixture

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"

	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

func fixtureHash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// Config pins a fresh key for a test binary with a TestArchiveFixtureSigner entry point.
func Config(t *testing.T) *verifylink.Config {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer := t.TempDir()
	if err = os.WriteFile(filepath.Join(signer, "key"), priv, 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return &verifylink.Config{Executable: exe, Args: []string{"-test.run=^TestArchiveFixtureSigner$", "--", "archive-test-signer", signer}, PublicKey: hex.EncodeToString(pub), TargetOS: "linux"}
}

// The fixture runs in a separate process. On Linux it runs the product worker.
// Other hosts exercise the signed delivery protocol with synthetic Linux metadata.
func Serve(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "archive-test-signer" {
		t.Skip("subprocess fixture")
	}
	root := os.Args[len(os.Args)-1]
	key, err := os.ReadFile(filepath.Join(root, "key"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		if err = verifylink.ServeJob(context.Background(), os.Stdin, os.Stdout, root, "", key); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	var j verifylink.Job
	if err = json.NewDecoder(os.Stdin).Decode(&j); err != nil {
		t.Fatal(err)
	}
	id, err := verifylink.JobID(&j)
	if err != nil {
		t.Fatal(err)
	}
	framePath := filepath.Join(root, id+".json")
	if raw, err := os.ReadFile(framePath); err == nil {
		_, _ = os.Stdout.Write(raw)
		os.Exit(0)
	}
	if j.ReadOnly {
		t.Fatal("missing fixture receipt")
	}
	repo := filepath.Join(root, id+".git")
	if out, err := exec.Command("git", "init", "--bare", "-q", repo).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	ingest := exec.Command("git", "-C", repo, "index-pack", "--stdin")
	ingest.Stdin = bytes.NewReader(j.Pack)
	if out, err := ingest.CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	contract, _ := verify.ContractDigest(j.Contract)
	m := verify.Manifest{Request: j.Request, Verifier: "signed-delivery-fixture/v1", ObservedAt: time.Now().UTC(), ContractVersion: j.Contract.Version, ContractSHA256: contract, TargetOS: "linux", ActualOS: "linux", Status: verify.Pass}
	files := map[string][]byte{}
	for _, cond := range j.Contract.Conditions {
		data, err := exec.Command("git", "-C", repo, "cat-file", "blob", j.Request.Commit+":"+cond.Path).Output()
		if err != nil {
			t.Fatal(err)
		}
		hash := fixtureHash(data)
		files["blobs/"+hash] = data
		row := verify.ConditionResult{ID: cond.ID, Path: cond.Path, ExpectedSHA256: cond.SHA256, ArtifactSHA256: hash, Status: verify.Pass}
		if cond.SHA256 != hash {
			row.Status = verify.Fail
			m.Status = verify.Fail
			m.ExitCode = 1
		}
		m.Conditions = append(m.Conditions, row)
	}
	sort.Slice(m.Conditions, func(i, j int) bool { return m.Conditions[i].ID < m.Conditions[j].ID })
	body, _ := json.Marshal(m)
	sha := fixtureHash(body)
	operation, _ := json.Marshal([2]string{j.Request.ExecutionID, j.Request.AttemptID})
	files["attempts/"+fixtureHash(operation)] = []byte(sha)
	files["manifests/"+sha+".json"] = body
	payload, _ := json.Marshal(verifylink.Payload{Version: 1, JobID: id, Result: verify.Result{Status: m.Status, Manifest: m, ManifestSHA256: sha}, Files: files})
	raw, _ := json.Marshal(verifylink.Envelope{Payload: payload, Signature: ed25519.Sign(key, payload)})
	if err = os.WriteFile(framePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _ = os.Stdout.Write(raw)
	os.Exit(0)
}
