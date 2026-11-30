// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
	"github.com/hakobune8/arun/internal/rdad/protectedfs"
)

type recoveryAgentConfig struct {
	ID        string `json:"id"`
	PublicKey string `json:"publicKey"`
}

type recoveryAgentMessage struct {
	Kind          string                  `json:"kind"`
	RequestDigest string                  `json:"requestDigest"`
	Agent         string                  `json:"agent"`
	At            time.Time               `json:"at"`
	Outcome       string                  `json:"outcome,omitempty"`
	Detail        string                  `json:"detail,omitempty"`
	Draft         *rdad.RecoveryPlanDraft `json:"draft,omitempty"`
}

type recoveryAgentEnvelope struct {
	Message   recoveryAgentMessage `json:"message"`
	Signature string               `json:"signature"`
}

type recoveryMailbox struct {
	project string
	grant   func() (rdadConfig, error)
}

func (m recoveryMailbox) Identity() (name, publicKey string) {
	cfg, err := m.grant()
	if err != nil || cfg.RecoveryAgent == nil {
		return "", ""
	}
	return cfg.RecoveryAgent.ID, cfg.RecoveryAgent.PublicKey
}

func (m recoveryMailbox) authorized(job *rdad.RecoveryJob) (string, error) {
	cfg, err := m.grant()
	if err != nil || job.ProjectID != m.project || cfg.RecoveryAgent == nil ||
		cfg.RecoveryAgent.ID != job.Agent || cfg.RecoveryAgent.PublicKey != job.AgentKey ||
		!strings.EqualFold(cfg.Plan.Owner, job.Actor) || cfg.Plan.Phase != job.Phase || !cfg.Plan.MatchesDigest(job.PlanSHA256) ||
		cfg.Plan.Revoked || !time.Now().Before(cfg.Plan.Expires) {
		return "", errors.New("the assigned recovery agent or project grant is no longer available")
	}
	return filepath.Join(cfg.Directory, "recovery-exchange"), nil
}

func recoveryExchangeDirectories(root string) error {
	for _, dir := range []string{root, filepath.Join(root, "requests"), filepath.Join(root, "receipts"), filepath.Join(root, "results")} {
		if err := os.Mkdir(dir, 0o700); err == nil {
			if err := protectedfs.SyncParent(dir); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || !protectedfs.Private(dir, info) {
			return errors.New("recovery exchange requires private directories")
		}
	}
	return nil
}

func signedRecoveryMessage(dir, kind string, job *rdad.RecoveryJob) (*recoveryAgentMessage, error) {
	var envelope recoveryAgentEnvelope
	limit := int64(32 << 10)
	if job.Purpose == "prepare_plan" {
		// JSON escapes can use six bytes for each byte of draft text.
		limit = 160 << 10
	}
	if err := decodeProtectedRecord(filepath.Join(dir, job.ID+".json"), limit, &envelope); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errors.New("recovery agent record is unreadable")
	}
	msg := &envelope.Message
	key, keyErr := hex.DecodeString(job.AgentKey)
	signature, sigErr := hex.DecodeString(envelope.Signature)
	body, err := json.Marshal(msg)
	if err != nil || keyErr != nil || sigErr != nil || len(key) != ed25519.PublicKeySize ||
		msg.Agent != job.Agent || msg.RequestDigest != job.Digest() || msg.Kind != kind || msg.At.IsZero() || msg.At.Before(job.RequestedAt) || msg.At.After(time.Now()) ||
		!ed25519.Verify(key, body, signature) {
		return nil, errors.New("recovery agent signature or request binding differs")
	}
	if kind == "received" {
		if msg.Outcome != "" || msg.Detail != "" || msg.Draft != nil {
			return nil, errors.New("invalid recovery agent receipt")
		}
		return msg, nil
	}
	if kind != "result" || strings.TrimSpace(msg.Detail) == "" || len(msg.Detail) > 4096 {
		return nil, errors.New("invalid recovery agent outcome")
	}
	if job.Purpose == "prepare_plan" {
		hasDraft := msg.Outcome == "draft" && msg.Draft.Valid()
		blocked := msg.Outcome == "blocked" && msg.Draft == nil
		if !hasDraft && !blocked {
			return nil, errors.New("invalid plan preparation result")
		}
	} else if (msg.Outcome != "recheck" && msg.Outcome != "proposal") || msg.Draft != nil {
		return nil, errors.New("invalid recovery agent outcome")
	}
	return msg, nil
}

// Exchange publishes one immutable request and reads only locally retained,
// signed messages. A file appearing in requests is not an acknowledgement.
func (m recoveryMailbox) Exchange(ctx context.Context, job rdad.RecoveryJob) (rdad.RecoveryObservation, error) { //nolint:gocritic // Interface takes an immutable job snapshot.
	var obs rdad.RecoveryObservation
	root, err := m.authorized(&job)
	if err != nil {
		return obs, err
	}
	prefix := "recovery-"
	switch job.Purpose {
	case "":
	case "prepare_plan":
		parent, ok := strings.CutPrefix(job.ParentRequestID, "recovery-")
		if !ok || !isWorkerDigest(parent) || !isWorkerDigest(job.ProposalDigest) || job.Review == nil ||
			job.Review.Action != "approve" || job.Review.ProposalDigest != job.ProposalDigest || !strings.EqualFold(job.Review.Actor, job.Actor) {
			return obs, errors.New("plan preparation does not bind its approved proposal")
		}
		prefix = "prepare-"
	default:
		return obs, errors.New("unknown recovery job purpose")
	}
	id, ok := strings.CutPrefix(job.ID, prefix)
	if !ok || !isWorkerDigest(id) {
		return obs, errors.New("invalid recovery request ID")
	}
	if err := recoveryExchangeDirectories(root); err != nil {
		return obs, errors.New("recovery exchange is unavailable")
	}
	data, err := json.Marshal(job)
	if err != nil {
		return obs, err
	}
	dest := filepath.Join(root, "requests", job.ID+".json")
	if err := publishWorkerJob(ctx, dest, data, func() error {
		_, err := m.authorized(&job)
		return err
	}); err != nil {
		return obs, errors.New("recovery request could not be delivered to the registered exchange")
	}
	receipt, err := signedRecoveryMessage(filepath.Join(root, "receipts"), "received", &job)
	if err != nil || receipt == nil {
		return obs, err
	}
	obs.Agent, obs.RequestDigest, obs.ReceivedAt = receipt.Agent, receipt.RequestDigest, receipt.At
	result, err := signedRecoveryMessage(filepath.Join(root, "results"), "result", &job)
	if err != nil || result == nil {
		return obs, err
	}
	if result.At.Before(receipt.At) {
		return obs, errors.New("recovery result predates the agent receipt")
	}
	obs.Outcome, obs.Detail, obs.Draft = result.Outcome, result.Detail, result.Draft
	return obs, nil
}
