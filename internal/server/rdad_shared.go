// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"time"

	"github.com/hakobune8/arun/internal/rdad"
)

// BindControl is for the active controller before serving. The standby
// forwards authenticated requests and must not run a local writable server.
func (s *Server) BindControl(ctx context.Context, w *rdad.Writer) error {
	if w == nil || s.control != nil || s.projects == nil || !s.auth.enabled() || s.auth.SessionSecret == "" {
		return rdad.ErrInvalid
	}
	if _, err := w.Registrations(ctx); err != nil {
		return err
	}
	s.control = w
	return nil
}

func (s *Server) sharedRegistration(id int64) (rdad.Registration, error) {
	regs, err := s.control.Registrations(context.Background())
	if err != nil {
		return rdad.Registration{}, err
	}
	r, ok := regs[id]
	if !ok {
		return rdad.Registration{}, rdad.ErrForbidden
	}
	return r, nil
}

func (op *issueOperation) sharedIssue(ctx context.Context, s *Server, g *remoteRepositoryGrant, p *remotePending, result string) error {
	if s.control == nil || p == nil {
		return nil
	}
	r, err := s.sharedRegistration(g.RepositoryID)
	if err != nil {
		return err
	}
	in := rdad.Send{ID: p.OperationID, Kind: "issue", Digest: p.RequestSHA256, Project: r.ID, Generation: op.input.Generation}
	if result != "" {
		return s.control.SettleSend(ctx, &in, result, 0)
	}
	return s.control.ConsumeSend(ctx, &in, func(now time.Time, repo, installation int64) bool {
		return now.Before(op.expires) && g.AllowCreate && repo == g.RepositoryID && installation == g.InstallationID
	})
}
