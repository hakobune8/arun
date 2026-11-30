// Package verify observes immutable candidate objects against a contract supplied
// by the trusted controller. It never executes candidate code or reads its worktree.
package verify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	Pass    = "Pass"
	Fail    = "Fail"
	Blocked = "Blocked"
	// DefaultLimit counts the contents of the private verifier store. The caller
	// is responsible for its broader Goal budget and for reserving filesystem space.
	DefaultLimit    int64 = 2 << 30
	maxBlob               = 1 << 20
	maxInput              = 4 << 20
	maxManifest           = 64 << 10
	verifierVersion       = "git-blob-sha256/v1"
)

type Condition struct {
	VerifierSHA256 string `json:"verifierSHA256,omitempty"`
	ID             string `json:"id"`
	Path           string `json:"path"`
	SHA256         string `json:"sha256"`
}
type Contract struct {
	Version    string      `json:"version"`
	TargetOS   string      `json:"target_os"`
	Conditions []Condition `json:"conditions"`
}
type Request struct {
	Commit      string `json:"commit"`
	ExecutionID string `json:"execution_id"`
	AttemptID   string `json:"attempt_id"`
	Retry       bool   `json:"retry"`
}
type ConditionResult struct {
	VerifierSHA256 string `json:"verifier_sha256,omitempty"`
	ID             string `json:"id"`
	Path           string `json:"path"`
	ExpectedSHA256 string `json:"expected_sha256"`
	ArtifactSHA256 string `json:"artifact_sha256,omitempty"`
	Status         string `json:"status"`
	Reason         string `json:"reason,omitempty"`
}
type Output struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type Manifest struct {
	Outputs []Output `json:"outputs,omitempty"`
	Request
	Verifier        string            `json:"verifier"`
	ObservedAt      time.Time         `json:"observed_at"`
	ContractVersion string            `json:"contract_version"`
	ContractSHA256  string            `json:"contract_sha256"`
	TargetOS        string            `json:"target_os"`
	ActualOS        string            `json:"actual_os"`
	Arch            string            `json:"arch"`
	GitVersion      string            `json:"git_version,omitempty"`
	Conditions      []ConditionResult `json:"conditions"`
	Status          string            `json:"status"`
	Reason          string            `json:"reason,omitempty"`
	ExitCode        int               `json:"exit_code"`
}
type Result struct {
	Status         string   `json:"status"`
	Reason         string   `json:"reason,omitempty"`
	ManifestSHA256 string   `json:"manifest_sha256,omitempty"`
	Manifest       Manifest `json:"manifest"`
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:@/-]{0,127}$`)
var digest = regexp.MustCompile(`^[0-9a-f]{64}$`)
var gitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ContractDigest validates the protected definitions and returns their stable identity.
func ContractDigest(c Contract) (string, error) {
	_, id, err := canonical(c)
	return id, err
}

func canonical(c Contract) (Contract, string, error) {
	if !identifier.MatchString(c.Version) || !identifier.MatchString(c.TargetOS) {
		return c, "", errors.New("invalid contract version or target platform")
	}
	if len(c.Conditions) == 0 || len(c.Conditions) > 32 {
		return c, "", errors.New("require 1 to 32 approved artifact conditions")
	}
	c.Conditions = append([]Condition(nil), c.Conditions...)
	sort.Slice(c.Conditions, func(i, j int) bool { return c.Conditions[i].ID < c.Conditions[j].ID })
	for i, k := range c.Conditions {
		if !identifier.MatchString(k.ID) || (i > 0 && c.Conditions[i-1].ID == k.ID) || !safePath(k.Path) || !validCheck(k) {
			return c, "", errors.New("invalid or duplicate condition, artifact path or SHA-256")
		}
	}
	data, err := json.Marshal(c)
	return c, hash(data), err
}

func safePath(p string) bool {
	if len(p) > 512 || p == "." || !fs.ValidPath(p) || strings.ContainsAny(p, "\\:") {
		return false
	}
	for _, r := range p {
		if r < 32 || r == 127 {
			return false
		}
	}
	for _, part := range strings.Split(p, "/") {
		lower := strings.ToLower(part)
		if lower == ".git" || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || strings.HasPrefix(lower, "git~") {
			return false
		}
	}
	return true
}

// Run requires a private, existing evidence directory outside the trusted
// repository. Its owner must exclude candidate writes to both locations.
func Run(ctx context.Context, repoDir, evidenceDir string, approved Contract, in Request) (Result, error) {
	return RunWithLimit(ctx, repoDir, evidenceDir, approved, in, DefaultLimit)
}

// RunWithLimit applies a smaller store budget, e.g. after a Goal reservation.
// Infrastructure failures never return a publishable Pass.
func RunWithLimit(ctx context.Context, repoDir, evidenceDir string, approved Contract, in Request, limit int64) (Result, error) {
	return run(ctx, repoDir, evidenceDir, approved, in, limit, "", 0)
}

// RunWithOutputs additionally verifies a protected build's receipt for this
// exact candidate. The HTTP client and Native worker cannot choose the source.
func RunWithOutputs(ctx context.Context, repoDir, evidenceDir string, approved Contract, in Request, outputsDir string) (Result, error) {
	return run(ctx, repoDir, evidenceDir, approved, in, DefaultLimit, outputsDir, 0)
}

type StoragePolicy struct {
	LimitBytes   int64 `json:"limitBytes,omitempty"`
	MinFreeBytes int64 `json:"minFreeBytes,omitempty"`
}

func RunWithPolicy(ctx context.Context, repoDir, evidenceDir string, approved Contract, in Request, outputsDir string, p StoragePolicy) (Result, error) {
	if p.LimitBytes == 0 {
		p.LimitBytes = DefaultLimit
	}
	if p.MinFreeBytes < 0 {
		return Result{Status: Blocked}, errors.New("invalid minimum free space")
	}
	return run(ctx, repoDir, evidenceDir, approved, in, p.LimitBytes, outputsDir, p.MinFreeBytes)
}

func run(ctx context.Context, repoDir, evidenceDir string, approved Contract, in Request, limit int64, outputsDir string, minimumFree int64) (Result, error) {
	block := func(err error) (Result, error) { return Result{Status: Blocked, Reason: err.Error()}, err }
	if !identifier.MatchString(in.ExecutionID) || !identifier.MatchString(in.AttemptID) || !gitID.MatchString(in.Commit) {
		return block(errors.New("invalid execution, attempt or full commit ID"))
	}
	c, contractHash, err := canonical(approved)
	if err != nil {
		return block(err)
	}
	repo, err := filepath.EvalSymlinks(repoDir)
	if err != nil {
		return block(err)
	}
	repo, err = filepath.Abs(repo)
	if err != nil {
		return block(err)
	}
	s, err := openStore(evidenceDir, repo, limit)
	if err != nil {
		return block(err)
	}
	defer s.unlock()
	s.minimumFree = minimumFree

	// One durable pointer per execution/attempt. Redelivery recovers exactly
	// the same observation and checks every referenced byte before reusing it.
	idData, _ := json.Marshal([2]string{in.ExecutionID, in.AttemptID})
	key := hash(idData)
	prior, found, err := s.previous(key)
	if err != nil {
		return block(err)
	}
	if found {
		if prior.Manifest.Request != in || prior.Manifest.ContractSHA256 != contractHash {
			return block(errors.New("attempt ID already binds a different verification input"))
		}
		return prior, nil
	}
	m := Manifest{Request: in, Verifier: verifierVersion, ObservedAt: time.Now().UTC(), ContractVersion: c.Version, ContractSHA256: contractHash, TargetOS: c.TargetOS, ActualOS: runtime.GOOS, Arch: runtime.GOARCH, Status: Pass}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	source := gitSource{repo: repo}
	setup := ""
	if (runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows") || c.TargetOS != runtime.GOOS {
		setup = "required target OS unavailable"
	} else {
		version, e := source.prepare(ctx, in.Commit)
		m.GitVersion = version
		if e != nil {
			setup = e.Error()
		}
	}
	remaining := maxInput
	blobs := make(map[string][]byte)
	var outputs []Output
	var outputErr error
	if outputsDir != "" {
		outputs, blobs, outputErr = readOutputs(outputsDir, in.Commit, contractHash, c, remaining)
		if blobs == nil {
			blobs = make(map[string][]byte)
		}
		for _, data := range blobs {
			remaining -= len(data)
		}
	}
	reports := map[string]bool{}
	for _, k := range c.Conditions {
		row := ConditionResult{ID: k.ID, Path: k.Path, ExpectedSHA256: k.SHA256, VerifierSHA256: k.VerifierSHA256, Status: Blocked, Reason: setup}
		if k.VerifierSHA256 != "" {
			reports[k.Path] = true
			if setup == "" {
				row.Status, row.ArtifactSHA256, row.Reason = observeCheck(k, outputs, blobs, in.Commit, contractHash, c.TargetOS)
			}
		} else if setup == "" {
			data, status, reason := source.artifact(ctx, in.Commit, k.Path, remaining)
			row.Status, row.Reason = status, reason
			if status == Pass {
				remaining -= len(data)
				row.ArtifactSHA256 = hash(data)
				blobs[row.ArtifactSHA256] = data
				if row.ArtifactSHA256 != k.SHA256 {
					row.Status, row.Reason = Fail, "artifact SHA-256 differs from approved condition"
				}
			}
		}
		if row.Status == Blocked || (m.Status == Pass && row.Status == Fail) {
			m.Status, m.Reason = row.Status, row.Reason
		}
		m.Conditions = append(m.Conditions, row)
	}
	if outputErr != nil && m.Status == Pass {
		m.Status, m.Reason = Blocked, outputErr.Error()
	}
	for _, o := range outputs {
		if !reports[o.Path] {
			m.Outputs = append(m.Outputs, o)
		}
	}
	if ctx.Err() != nil {
		m.Status, m.Reason = Blocked, "verification context ended"
	}
	switch m.Status {
	case Fail:
		m.ExitCode = 1
	case Blocked:
		m.ExitCode = 2
	}
	data, err := json.Marshal(m)
	if err != nil {
		return block(err)
	}
	manifestID := hash(data)
	if err = s.publish(key, blobs, manifestID, data); err != nil {
		return block(fmt.Errorf("evidence publication: %w", err))
	}
	return Result{Status: m.Status, Reason: m.Reason, ManifestSHA256: manifestID, Manifest: m}, nil
}
