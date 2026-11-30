// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package verifylink

import (
	"bytes"
	"context"
	"crypto/ed25519"

	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/hakobune8/arun/internal/rdad/gittool"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(b)) > limit {
		return nil, errors.New("verification data exceeds size limit")
	}
	return b, err
}

// ServeJob consumes one job and writes one Ed25519-signed response.
func ServeJob(ctx context.Context, in io.Reader, out io.Writer, store, outputs string, key ed25519.PrivateKey) error {
	if runtime.GOOS != "linux" {
		return errors.New("independent worker requires Linux")
	}
	if len(key) != ed25519.PrivateKeySize {
		return errors.New("invalid verification key")
	}
	b, err := readLimited(in, MaxFrameBytes)
	if err != nil {
		return err
	}
	line := bytes.TrimSuffix(b, []byte("\n"))
	if bytes.ContainsAny(line, "\r\n") {
		return errors.New("job must occupy one line")
	}
	var j Job
	if err := json.Unmarshal(line, &j); err != nil {
		return fmt.Errorf("decode job: %w", err)
	}
	oid, err := hex.DecodeString(j.Request.Commit)
	if err != nil || (len(oid) != 20 && len(oid) != 32) || hex.EncodeToString(oid) != j.Request.Commit {
		return errors.New("expected a full lowercase commit object ID")
	}
	version := Version
	if j.ReadOnly {
		version = lookupVersion
	}
	if j.Version != version || j.Contract.TargetOS != "linux" {
		return errors.New("unsupported job version or target")
	}
	if _, err := verify.ContractDigest(j.Contract); err != nil {
		return err
	}
	id, err := JobID(&j)
	if err != nil {
		return err
	}
	dir := filepath.Join(store, id)
	if j.ReadOnly {
		// A canceled or revoked run may only read a completed, signed receipt.
		response, err := readReceipt(filepath.Join(dir, "result.json"), id, key.Public().(ed25519.PublicKey))
		if err != nil {
			return err
		}
		_, err = out.Write(append(response, '\n'))
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Redelivery after a controller restart may arrive while the original
	// verifier still uses the browser. Serialize the same job before checking
	// its cached receipt or touching its workspace.
	lock, err := os.OpenFile(filepath.Join(dir, ".worker.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := lockEvidence(lock); err != nil {
		return err
	}
	cached := filepath.Join(dir, "result.json")
	response, err := readReceipt(cached, id, key.Public().(ed25519.PublicKey))
	if errors.Is(err, os.ErrNotExist) {
		response, err = produce(ctx, &j, id, dir, cached, outputs, key)
	}
	if err != nil {
		return err
	}
	_, err = out.Write(append(response, '\n'))
	return err
}

func readReceipt(path, id string, key ed25519.PublicKey) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := readLimited(f, MaxFrameBytes-1)
	if err != nil {
		return nil, err
	}
	var env Envelope
	var p Payload
	if json.Unmarshal(b, &env) != nil || !ed25519.Verify(key, env.Payload, env.Signature) ||
		json.Unmarshal(env.Payload, &p) != nil || p.Version != Version || p.JobID != id ||
		(p.Result.Status != verify.Pass && p.Result.Status != verify.Fail) {
		return nil, errors.New("invalid cached verification")
	}
	return b, nil
}

func produce(ctx context.Context, j *Job, id, dir, cached, outputs string, key ed25519.PrivateKey) ([]byte, error) {
	tmp, err := os.MkdirTemp(dir, ".work-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	repo := filepath.Join(tmp, "repo.git")
	if err := importCommit(ctx, repo, j.Request.Commit, j.Pack); err != nil {
		return nil, err
	}
	evidence := filepath.Join(tmp, "evidence")
	if err := os.Mkdir(evidence, 0o700); err != nil {
		return nil, err
	}
	res, err := verify.RunWithPolicy(ctx, repo, evidence, j.Contract, j.Request, outputs, verify.StoragePolicy{LimitBytes: MaxFrameBytes})
	if err != nil {
		return nil, err
	}
	switch res.Status {
	case verify.Pass:
		if err := verify.CheckEvidence(ctx, evidence, j.Contract, j.Request, res.ManifestSHA256); err != nil {
			return nil, err
		}
	case verify.Fail, verify.Blocked:
	default:
		return nil, errors.New("unrecognized verifier result")
	}
	files, err := collectEvidence(evidence)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(Payload{Version: Version, JobID: id, Result: res, Files: files})
	if err != nil {
		return nil, err
	}
	frame, err := json.Marshal(Envelope{Payload: body, Signature: ed25519.Sign(key, body)})
	if err != nil {
		return nil, err
	}
	if len(frame)+1 > MaxFrameBytes {
		return nil, errors.New("signed evidence exceeds frame size")
	}
	// Link a complete immutable file without replacing a concurrent winner.
	// The signed envelope includes all evidence needed after a lost reply.
	if res.Status == verify.Blocked {
		// A protected output can appear later. No terminal job record exists yet.
		return frame, nil
	}
	staged := filepath.Join(tmp, "receipt")
	if err := os.WriteFile(staged, frame, 0o600); err != nil {
		return nil, err
	}
	if err := os.Link(staged, cached); err != nil {
		if errors.Is(err, os.ErrExist) {
			return readReceipt(cached, id, key.Public().(ed25519.PublicKey))
		}
		return nil, err
	}
	return frame, nil
}

func importCommit(ctx context.Context, repo, oid string, pack []byte) error {
	format := "sha1"
	if len(oid) == 64 {
		format = "sha256"
	}
	git := func(input io.Reader, args ...string) ([]byte, error) {
		// #nosec G204 -- import uses fixed Git operations, a verifier-created repository and a validated hexadecimal object ID.
		cmd := exec.CommandContext(ctx, gittool.CommandName(), args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "HOME=/nonexistent",
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_NO_REPLACE_OBJECTS=1"}
		cmd.Stdin = input
		return cmd.Output()
	}
	if _, err := git(nil, "init", "-q", "--bare", "--template=", "--object-format="+format, repo); err != nil {
		return fmt.Errorf("initialize verifier repository: %w", err)
	}
	if _, err := git(bytes.NewReader(pack), "-C", repo, "index-pack", "--stdin"); err != nil {
		return fmt.Errorf("import candidate pack: %w", err)
	}
	kind, err := git(nil, "-C", repo, "cat-file", "-t", oid)
	if err != nil || strings.TrimSpace(string(kind)) != "commit" {
		return errors.New("candidate commit missing from pack")
	}
	if _, err := git(nil, "-C", repo, "update-ref", "HEAD", oid); err != nil {
		return fmt.Errorf("bind verifier HEAD: %w", err)
	}
	return nil
}

func collectEvidence(dir string) (map[string][]byte, error) {
	files := make(map[string][]byte)
	remaining := int64(MaxFrameBytes)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return errors.New("non-regular verification evidence")
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		b, err := readLimited(f, remaining)
		if err != nil {
			return err
		}
		remaining -= int64(len(b))
		files[filepath.ToSlash(name)] = b
		return nil
	})
	return files, err
}
