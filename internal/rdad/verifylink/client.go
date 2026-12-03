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
	"sort"
	"strings"

	"time"

	"github.com/hakobune8/arun/internal/rdad/gittool"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

// Config belongs to the operator grant, outside the repository and build worker.
type Config struct {
	Executable string   `json:"executable"`
	Args       []string `json:"args,omitempty"`
	PublicKey  string   `json:"publicKey"`
	TargetOS   string   `json:"targetOS"`
}

func (c Config) Validate() error {
	k, err := hex.DecodeString(c.PublicKey)
	if err != nil || len(k) != ed25519.PublicKeySize || hex.EncodeToString(k) != c.PublicKey || c.TargetOS != "linux" || !filepath.IsAbs(c.Executable) {
		return errors.New("invalid independent verifier installation")
	}
	return nil
}

type Client struct {
	Config        Config
	GitDir, Store string
	Policy        verify.StoragePolicy
}

// limitedOutput drains only one bounded frame. Closing the pipe also unblocks
// a child which attempted to write past the limit.
func limitedOutput(cmd *exec.Cmd, limit int64) ([]byte, error) {
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	b, readErr := io.ReadAll(io.LimitReader(out, limit+1))
	_ = out.Close()
	if int64(len(b)) > limit {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New("verifier transport size limit exceeded")
	}
	return b, errors.Join(readErr, cmd.Wait())
}

func (c *Client) pack(ctx context.Context, commit string) ([]byte, error) {
	id, err := hex.DecodeString(commit)
	if err != nil || (len(id) != 20 && len(id) != 32) || hex.EncodeToString(id) != commit {
		return nil, errors.New("invalid candidate commit")
	}
	git := func(input []byte, limit int64, args ...string) ([]byte, error) {
		// #nosec G204 -- rev-list takes the validated object ID; pack-objects reads IDs from stdin.
		cmd := exec.CommandContext(ctx, gittool.CommandName(), append([]string{"--no-replace-objects", "--git-dir", c.GitDir}, args...)...)
		cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1"}
		cmd.Stdin = bytes.NewReader(input)
		return limitedOutput(cmd, limit)
	}
	// Starting the walk at the tree omits all parent commits and their contents.
	oids, err := git(nil, 1<<20, "rev-list", "--objects", "--no-object-names", commit+"^{tree}", "--")
	if err != nil {
		return nil, err
	}
	return git(append([]byte(commit+"\n"), oids...), 12<<20, "pack-objects", "--stdout")
}

func (c *Client) authenticate(j *Job, raw []byte) (Payload, error) {
	if err := c.Config.Validate(); err != nil {
		return Payload{}, err
	}
	return authenticateReceipt(c.Config.PublicKey, c.Config.TargetOS, j, raw)
}

func authenticateReceipt(publicKey, targetOS string, j *Job, raw []byte) (Payload, error) {
	var env Envelope
	var p Payload
	pub, err := hex.DecodeString(publicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize || len(raw) > MaxFrameBytes || json.Unmarshal(raw, &env) != nil || !ed25519.Verify(pub, env.Payload, env.Signature) {
		return p, errors.New("independent verifier signature unavailable")
	}
	id, err := JobID(j)
	if err != nil {
		return p, err
	}
	if json.Unmarshal(env.Payload, &p) != nil || p.Version != Version {
		return p, errors.New("invalid independent verifier receipt")
	}
	if p.JobID != id {
		if p.Result.Manifest.Commit != j.Request.Commit {
			return p, errors.New("receipt belongs to a different candidate")
		}
		digest, _ := verify.ContractDigest(j.Contract)
		if p.Result.Manifest.ContractSHA256 != digest {
			return p, errors.New("receipt belongs to a different contract")
		}
		return p, errors.New("receipt belongs to a different verification")
	}
	digest, err := verify.ContractDigest(j.Contract)
	m := p.Result.Manifest
	if err != nil || m.Request != j.Request || m.ContractSHA256 != digest || m.ContractVersion != j.Contract.Version || m.ActualOS != targetOS || m.TargetOS != j.Contract.TargetOS || m.ActualOS != m.TargetOS || m.Status != p.Result.Status {
		return p, errors.New("independent verifier receipt binding mismatch")
	}
	return p, nil
}

func readEnvelope(dir string) ([]byte, error) {
	f, err := os.Open(filepath.Join(dir, "receipt.json"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxFrameBytes+1))
	if len(b) > MaxFrameBytes {
		return nil, errors.New("oversize verifier receipt")
	}
	return b, err
}

func (c *Client) location(j *Job) (string, error) {
	id, err := JobID(j)
	if err != nil {
		return "", err
	}
	return filepath.Join(c.Store, c.Config.PublicKey, id), nil
}

func (c *Client) cached(ctx context.Context, j *Job, dest string) (verify.Result, error) {
	var zero verify.Result
	raw, err := readEnvelope(dest)
	if err != nil {
		return zero, err
	}
	p, err := c.authenticate(j, raw)
	if err != nil {
		return zero, err
	}
	if p.Result.Status == verify.Pass {
		if err := verify.CheckEvidence(ctx, filepath.Join(dest, "evidence"), j.Contract, j.Request, p.Result.ManifestSHA256); err != nil {
			return zero, fmt.Errorf("cached verifier evidence: %w", err)
		}
	}
	return p.Result, nil
}

func (c *Client) Check(ctx context.Context, contract verify.Contract, req verify.Request, digest string) error {
	j := &Job{Version: Version, Contract: contract, Request: req}
	dir, err := c.location(j)
	if err != nil {
		return err
	}
	r, err := c.cached(ctx, j, dir)
	if err != nil {
		return err
	}
	if r.Status != verify.Pass || r.ManifestSHA256 != digest {
		return errors.New("verification evidence differs from accepted result")
	}
	return nil
}

// ReadArtifact reads retained bytes from the local cache for a specific job.
func (c *Client) ReadArtifact(contract verify.Contract, req verify.Request, digest string) ([]byte, error) {
	dir, err := c.location(&Job{Version: Version, Contract: contract, Request: req})
	if err != nil {
		return nil, err
	}
	return verify.ReadArtifact(filepath.Join(dir, "evidence"), digest)
}

func (c *Client) Run(ctx context.Context, contract verify.Contract, req verify.Request) (verify.Result, error) {
	return c.run(ctx, contract, req, false)
}

// Read retrieves an existing signed receipt, without a Git pack or a new verification.
func (c *Client) Read(ctx context.Context, contract verify.Contract, req verify.Request) (verify.Result, error) {
	return c.run(ctx, contract, req, true)
}

func (c *Client) run(ctx context.Context, contract verify.Contract, req verify.Request, readOnly bool) (verify.Result, error) {
	var zero verify.Result
	j := &Job{Version: Version, Contract: contract, Request: req, ReadOnly: readOnly}
	if readOnly {
		j.Version = lookupVersion
	}
	if err := c.Config.Validate(); err != nil {
		return zero, err
	}
	if contract.TargetOS != c.Config.TargetOS {
		return zero, errors.New("contract requires another verifier OS")
	}
	dest, err := c.location(j)
	if err != nil {
		return zero, err
	}
	if _, err = os.Lstat(dest); err == nil {
		return c.cached(ctx, j, dest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return zero, err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if !readOnly {
		j.Pack, err = c.pack(ctx, req.Commit)
		if err != nil {
			return zero, err
		}
	}
	frame, err := json.Marshal(j)
	if err != nil {
		return zero, err
	}
	// #nosec G204 -- the owner installation specifies the absolute executable and its fixed arguments; the job is sent on stdin.
	cmd := exec.CommandContext(ctx, c.Config.Executable, c.Config.Args...)
	cmd.Stdin = bytes.NewReader(append(frame, '\n'))
	raw, err := limitedOutput(cmd, MaxFrameBytes)
	if err != nil {
		return zero, fmt.Errorf("independent verifier transport: %w", err)
	}
	p, err := c.authenticate(j, raw)
	if err != nil {
		return zero, err
	}
	if p.Result.Status == verify.Blocked {
		return zero, fmt.Errorf("independent verifier blocked: %s", p.Result.Reason)
	}
	if p.Result.Status != verify.Pass && p.Result.Status != verify.Fail {
		return zero, errors.New("unknown independent verifier status")
	}
	if err := c.install(ctx, j, dest, raw, &p); err != nil {
		return zero, err
	}
	return c.cached(ctx, j, dest)
}

// Publish the signature and its evidence in one rename. Serializing installation
// keeps the shared evidence budget effective when two controllers finish together.
func (c *Client) install(ctx context.Context, j *Job, dest string, raw []byte, p *Payload) error {
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(c.Store, ".install.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := lockEvidence(lock); err != nil {
		return err
	}
	if _, err = os.Lstat(dest); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	usage := int64(len(raw))
	if len(p.Files) > 8192 {
		return errors.New("too many verifier artifacts")
	}
	paths := make([]string, 0, len(p.Files))
	for path, data := range p.Files {
		if !fs.ValidPath(path) || path == "." || strings.Contains(path, "\\") {
			return errors.New("invalid verifier artifact path")
		}
		usage += int64(len(data))
		paths = append(paths, path)
	}
	sort.Strings(paths)
	free, err := verify.AvailableBytes(c.Store)
	if err != nil {
		return err
	}
	if free-usage < c.Policy.MinFreeBytes {
		return errors.New("verifier free-space reservation unavailable")
	}
	limit := c.Policy.LimitBytes
	if limit == 0 {
		limit = verify.DefaultLimit
	}
	if err := filepath.WalkDir(c.Store, func(path string, e fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if e.Type().IsRegular() {
			info, e := e.Info()
			if e != nil {
				return e
			}
			usage += info.Size()
		}
		if usage > limit {
			return errors.New("verifier evidence budget exceeded")
		}
		return nil
	}); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".result-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	root := filepath.Join(tmp, "evidence")
	if err := os.Mkdir(root, 0o700); err != nil {
		return err
	}
	for _, path := range paths {
		target := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(target, p.Files[path], 0o600); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, "receipt.json"), raw, 0o600); err != nil {
		return err
	}
	if _, err = c.cached(ctx, j, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}
