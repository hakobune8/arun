// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"github.com/hakobune8/arun/internal/rdad/protectedfs"

	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/codexbridge"
	"github.com/hakobune8/arun/internal/rdad/verify"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

type sharedNativeQueue struct {
	Socket       string `json:"socket"`
	Worker       string `json:"worker"`
	BinarySHA256 string `json:"binarySHA256"`
}

// rdadConfig is an owner-installed grant. An HTTP request names an operation;
// it cannot supply a checkout, a grant, a test definition or a storage path.
type rdadConfig struct {
	SharedNativeQueue        *sharedNativeQueue                    `json:"sharedNativeQueue,omitempty"`
	Archive                  *archiveConfig                        `json:"evidenceArchive,omitempty"`
	ExecutionEnvironment     string                                `json:"executionEnvironment,omitempty"`
	PlanRevisionEnvironments []planRevisionEnvironment             `json:"planRevisionEnvironments,omitempty"`
	RecoveryAgent            *recoveryAgentConfig                  `json:"recoveryAgent,omitempty"`
	WorkerLifecycle          map[string]*codexbridge.LifecycleTool `json:"workerLifecycle,omitempty"`
	IndependentVerifier      *verifylink.Config                    `json:"independentVerifier,omitempty"`
	NativeDirectory          string                                `json:"nativeDirectory,omitempty"`
	CodexDirectory           string                                `json:"codexDirectory,omitempty"`
	StartKey                 string                                `json:"startKey,omitempty"`
	ProposalDirectory        string                                `json:"proposalDirectory,omitempty"`
	EvidencePolicy           verify.StoragePolicy                  `json:"evidencePolicy,omitempty"`
	OutputsDirectory         string                                `json:"outputsDirectory,omitempty"`
	Repository               string                                `json:"repository"`
	Directory                string                                `json:"directory"`
	Plan                     rdad.Plan                             `json:"plan"`
}

func rdadWithin(path, parent string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func rdadRealPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("RDAD paths must be absolute")
	}
	return filepath.EvalSymlinks(filepath.Clean(path))
}

func readRDADConfig(path string) (rdadConfig, error) {
	config, _, err := readRDADConfigSnapshot(path)
	return config, err
}

// Read and identify exactly the bytes from which the runtime grant is parsed.
func readRDADConfigSnapshot(path string) (rdadConfig, string, error) {
	var config rdadConfig
	resolved, err := rdadRealPath(path)
	if err != nil {
		return config, "", err
	}
	raw, err := readWorkerRecord(resolved, 8<<20)
	if err != nil {
		return config, "", err
	}
	config, err = decodeRDADConfig(resolved, raw)
	sum := sha256.Sum256(raw)
	return config, hex.EncodeToString(sum[:]), err
}

func decodeRDADConfig(path string, raw []byte) (rdadConfig, error) {
	var config rdadConfig
	var err error
	decode := json.NewDecoder(bytes.NewReader(raw))
	decode.DisallowUnknownFields()
	if err := decode.Decode(&config); err != nil {
		return config, fmt.Errorf("read RDAD grant: %w", err)
	}
	if err := decode.Decode(&struct{}{}); err != io.EOF {
		return config, errors.New("trailing data in RDAD grant")
	}
	if config.Plan.Owner == "" || strings.TrimSpace(config.Plan.Owner) != config.Plan.Owner {
		return config, errors.New("RDAD grant requires an owner")
	}
	if a := config.RecoveryAgent; a != nil && (!projectIDPattern.MatchString(a.ID) || !isWorkerDigest(a.PublicKey)) {
		return config, errors.New("recovery agent requires an ID and a hex Ed25519 public key")
	}
	for _, target := range []*string{&config.Repository, &config.Directory} {
		*target, err = rdadRealPath(*target)
		if err != nil {
			return config, err
		}
	}
	st, err := os.Stat(config.Directory)
	if err != nil || !st.IsDir() || !protectedfs.Private(config.Directory, st) {
		return config, errors.New("RDAD storage requires a private existing directory")
	}
	if rdadWithin(config.Directory, config.Repository) || rdadWithin(config.Repository, config.Directory) ||
		rdadWithin(path, config.Repository) || rdadWithin(path, config.Directory) {
		return config, errors.New("keep the grant, candidate repository and storage separate")
	}
	roots := []string{config.Directory, config.Repository, path}
	for _, sidecar := range []*string{&config.OutputsDirectory, &config.ProposalDirectory, &config.CodexDirectory, &config.NativeDirectory} {
		if *sidecar == "" {
			continue
		}
		*sidecar, err = rdadRealPath(*sidecar)
		if err != nil {
			return config, err
		}
		st, err := os.Stat(*sidecar)
		if err != nil || !st.IsDir() || !protectedfs.Private(*sidecar, st) {
			return config, errors.New("RDAD input requires a private directory")
		}
		for _, other := range roots {
			if rdadWithin(*sidecar, other) || rdadWithin(other, *sidecar) {
				return config, errors.New("worker, publisher, proposal, grant, repository and state must be separate")
			}
		}
		roots = append(roots, *sidecar)
	}
	if q := config.SharedNativeQueue; q != nil {
		if config.NativeDirectory == "" || !filepath.IsAbs(q.Socket) || filepath.Clean(q.Socket) != q.Socket || q.Worker == "" || !isWorkerDigest(q.BinarySHA256) {
			return config, errors.New("invalid shared Native queue")
		}
		for _, root := range roots {
			if rdadWithin(q.Socket, root) {
				return config, errors.New("shared Native socket must be outside project resources")
			}
		}
	}
	for engine, tool := range config.WorkerLifecycle {
		if tool == nil || engine != "native" && engine != "codex" || engine == "native" && config.NativeDirectory == "" || engine == "codex" && config.CodexDirectory == "" {
			return config, errors.New("invalid registered lifecycle observer")
		}
		resolved, err := rdadRealPath(tool.Executable)
		if err != nil || filepath.Clean(tool.Executable) != resolved || !isWorkerDigest(tool.SHA256) {
			return config, errors.New("invalid lifecycle observer executable or pin")
		}
		for _, root := range roots {
			if rdadWithin(resolved, root) {
				return config, errors.New("lifecycle observer must be installed outside build and exchange directories")
			}
		}
	}
	if config.EvidencePolicy.LimitBytes < 0 || config.EvidencePolicy.LimitBytes > verify.DefaultLimit || config.EvidencePolicy.MinFreeBytes < 0 {
		return config, errors.New("invalid evidence budget")
	}
	if err := config.checkVerifier(); err != nil {
		return config, err
	}
	return config, nil
}

func (cfg *rdadConfig) checkVerifier() error {
	if cfg.Archive != nil && (!cfg.Archive.valid() || cfg.IndependentVerifier == nil) {
		return errors.New("archive requires a signed verifier and a versioned evidence installation")
	}
	key := ""
	if cfg.IndependentVerifier != nil {
		if err := cfg.IndependentVerifier.Validate(); err != nil {
			return err
		}
		key = cfg.IndependentVerifier.PublicKey
		for _, src := range append([]string{cfg.IndependentVerifier.Executable}, cfg.IndependentVerifier.Args...) {
			if filepath.IsAbs(src) && (rdadWithin(src, cfg.Repository) || rdadWithin(src, cfg.Directory)) {
				return errors.New("verifier transport must be installed outside the repository and run storage")
			}
		}
	}
	for i := range cfg.Plan.Packages {
		wp := &cfg.Plan.Packages[i]
		count := 0
		for _, cap := range wp.Capabilities {
			if strings.HasPrefix(cap, "verifier:") {
				if key == "" || cap != "verifier:"+key {
					return errors.New("independent verifier differs from grant")
				}
				count++
			}
		}
		if key != "" && (count != 1 || wp.Contract.TargetOS != cfg.IndependentVerifier.TargetOS) {
			return errors.New("package must pin the installed verifier and target OS")
		}
	}
	return nil
}
