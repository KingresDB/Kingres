// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// LedgerNotary is what the HTTP layer needs of the notary of the ledger (internal/ledgernotary, contract 0.51.0). Both operations run on the manager
// leader (the guard forwards them): the switch is in its system database and the status is what its submitter saw.
type LedgerNotary interface {
	Get(ctx context.Context) (api.LedgerNotary, error)
	// Policy is the value of the member notary_policy of a trust file; it reads the system database only, so any server answers it.
	Policy(ctx context.Context) (map[string]any, error)
	UpdateSettings(ctx context.Context, in api.LedgerNotarySettingsUpdate) (api.LedgerNotarySettings, error)
}

func (s *Server) ledgerNotaryHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"getLedgerNotary":            s.getLedgerNotary,
		"updateLedgerNotarySettings": s.updateLedgerNotarySettings,
	}
}

func (s *Server) needLedgerNotary() (LedgerNotary, error) {
	if s.deps.LedgerNotary == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server does not run the notary of the ledger (no managed instance).")
	}
	return s.deps.LedgerNotary, nil
}

func (s *Server) getLedgerNotary(_ *call, w http.ResponseWriter, r *http.Request) error {
	ln, err := s.needLedgerNotary()
	if err != nil {
		return err
	}
	out, err := ln.Get(r.Context())
	if err != nil {
		return s.witnessProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) updateLedgerNotarySettings(c *call, w http.ResponseWriter, r *http.Request) error {
	ln, err := s.needLedgerNotary()
	if err != nil {
		return err
	}
	var in api.LedgerNotarySettingsUpdate
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	out, err := ln.UpdateSettings(r.Context(), in)
	if err != nil {
		return s.witnessProblem(r, err)
	}
	c.addDetails(map[string]any{"enabled": out.Enabled})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}
