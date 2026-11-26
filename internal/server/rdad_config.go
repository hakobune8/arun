// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/verify"
)

// rdadConfig is an owner-installed grant. An HTTP request names an operation;
// it cannot supply a checkout, a grant, a test definition or a storage path.
type rdadConfig struct {
	StartKey          string               `json:"startKey,omitempty"`
	ProposalDirectory string               `json:"proposalDirectory,omitempty"`
	EvidencePolicy    verify.StoragePolicy `json:"evidencePolicy,omitempty"`
	OutputsDirectory  string               `json:"outputsDirectory,omitempty"`
	Repository        string               `json:"repository"`
	Directory         string               `json:"directory"`
	Plan              rdad.Plan            `json:"plan"`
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
	var config rdadConfig
	path, err := rdadRealPath(path)
	if err != nil {
		return config, err
	}
	file, err := os.Open(path)
	if err != nil {
		return config, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return config, err
	}
	const maxBytes = 8 << 20
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() > maxBytes {
		return config, errors.New("RDAD grant must be a protected regular file within the size limit")
	}
	decode := json.NewDecoder(io.LimitReader(file, maxBytes+1))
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
	for _, target := range []*string{&config.Repository, &config.Directory} {
		*target, err = rdadRealPath(*target)
		if err != nil {
			return config, err
		}
	}
	st, err := os.Stat(config.Directory)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return config, errors.New("RDAD storage requires a private existing directory")
	}
	if rdadWithin(config.Directory, config.Repository) || rdadWithin(config.Repository, config.Directory) ||
		rdadWithin(path, config.Repository) || rdadWithin(path, config.Directory) {
		return config, errors.New("keep the grant, candidate repository and storage separate")
	}
	roots := []string{config.Directory, config.Repository, path}
	for _, sidecar := range []*string{&config.OutputsDirectory, &config.ProposalDirectory} {
		if *sidecar == "" {
			continue
		}
		*sidecar, err = rdadRealPath(*sidecar)
		if err != nil {
			return config, err
		}
		st, err := os.Stat(*sidecar)
		if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
			return config, errors.New("RDAD input requires a private directory")
		}
		for _, other := range roots {
			if rdadWithin(*sidecar, other) || rdadWithin(other, *sidecar) {
				return config, errors.New("publisher, proposal, grant, repository and state must be separate")
			}
		}
		roots = append(roots, *sidecar)
	}
	if config.EvidencePolicy.LimitBytes < 0 || config.EvidencePolicy.LimitBytes > verify.DefaultLimit || config.EvidencePolicy.MinFreeBytes < 0 {
		return config, errors.New("invalid evidence budget")
	}
	return config, nil
}
