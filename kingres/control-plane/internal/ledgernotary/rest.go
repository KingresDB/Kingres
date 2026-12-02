// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"context"
	"errors"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// Get is getLedgerNotary: a copy of what the leader knows, in the shape of the contract. With the switch off the list of logs is empty and nothing is
// asked. The request never reaches the notary: it shows what the last pass saw.
func (s *Service) Get(ctx context.Context) (api.LedgerNotary, error) {
	on, err := s.cfg.Store.Enabled(ctx)
	if err != nil {
		return api.LedgerNotary{}, err
	}
	st := s.Status()
	out := api.LedgerNotary{Enabled: on, Configured: s.cfg.Client() != nil, NodeError: st.NodeError, NodeCheckedAt: st.NodeCheckedAt,
		DownSeconds: int64(st.Down.Seconds()), Logs: []api.LedgerNotaryLog{}, Statement: Statement}
	if !on {
		out.NodeError, out.NodeCheckedAt, out.DownSeconds = "", nil, 0
		return out, nil
	}
	if st.Node != nil {
		out.Node = &api.LedgerNotaryNode{ChainID: st.Node.ChainID, Height: st.Node.Height, CatchingUp: st.Node.CatchingUp,
			ValidatorAddress: st.Node.ValidatorAddress, VotingPower: st.Node.VotingPower}
	}
	if sv := st.Supervisor; sv != nil {
		o := &api.LedgerNotarySupervisor{Running: sv.Running, Restarts: sv.Restarts, LastExit: sv.LastExit, Held: s.cfg.Supervisor.Held()}
		if !sv.Since.IsZero() && sv.Running {
			t := sv.Since
			o.Since = &t
		}
		if !sv.LastExitAt.IsZero() {
			t := sv.LastExitAt
			o.LastExitAt = &t
		}
		out.Supervisor = o
	}
	for _, l := range st.Logs {
		out.Logs = append(out.Logs, api.LedgerNotaryLog{Database: l.Database, Origin: l.Origin, Size: l.Size, RegisteredSize: l.RegisteredSize,
			Phase: l.Phase, LastSubmitAt: l.LastSubmitAt, LastError: l.LastError, ProofSize: l.ProofSize, ProofAt: l.ProofAt})
	}
	return out, nil
}

// UpdateSettings is updateLedgerNotarySettings.
func (s *Service) UpdateSettings(ctx context.Context, in api.LedgerNotarySettingsUpdate) (api.LedgerNotarySettings, error) {
	if in.Enabled == nil {
		return api.LedgerNotarySettings{}, problem.Validation("The request is not valid.", problem.FieldError{Field: "/enabled", Message: "required", Code: "required"})
	}
	t, ok := s.cfg.Term()
	if !ok {
		return api.LedgerNotarySettings{}, problem.New(problem.ServiceUnavailable, "This server holds no term as the manager leader now; try again.").WithRetryAfter(5)
	}
	if err := s.cfg.Store.SetEnabled(ctx, t, *in.Enabled); err != nil {
		if errors.Is(err, scheduler.ErrDeposed) {
			return api.LedgerNotarySettings{}, problem.New(problem.ServiceUnavailable, "This server is no longer the manager leader; try again.").WithRetryAfter(5)
		}
		return api.LedgerNotarySettings{}, err
	}
	return api.LedgerNotarySettings{Enabled: *in.Enabled}, nil
}
