// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// LedgerWitnesses is what the HTTP layer needs of the witnesses of the ledger (internal/ledgerwitness, contract 0.51.0). Every operation runs
// on the manager leader (the guard forwards it): the witnesses, their states and the cosignatures are in its system database.
type LedgerWitnesses interface {
	List(ctx context.Context) (api.LedgerWitnessList, error)
	Add(ctx context.Context, actor string, in api.LedgerWitnessCreate) (api.LedgerWitness, error)
	Update(ctx context.Context, id int64, in api.LedgerWitnessUpdate) (api.LedgerWitness, error)
	Remove(ctx context.Context, id int64) error
	UpdateSettings(ctx context.Context, in api.LedgerWitnessSettingsUpdate) (api.LedgerWitnessSettings, error)
	Policy(ctx context.Context) (api.LedgerWitnessPolicy, error)
}

func (s *Server) ledgerWitnessHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"listLedgerWitnesses":         s.listLedgerWitnesses,
		"addLedgerWitness":            s.addLedgerWitness,
		"updateLedgerWitness":         s.updateLedgerWitness,
		"removeLedgerWitness":         s.removeLedgerWitness,
		"updateLedgerWitnessSettings": s.updateLedgerWitnessSettings,
		"getLedgerWitnessPolicy":      s.getLedgerWitnessPolicy,
	}
}

func (s *Server) needLedgerWitnesses() (LedgerWitnesses, error) {
	if s.deps.LedgerWitnesses == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server does not run the witnesses of the ledger (no managed instance).")
	}
	return s.deps.LedgerWitnesses, nil
}

// witnessProblem keeps a problem as it is and hides every other error behind a 503; the text of an internal error is logged, never sent.
func (s *Server) witnessProblem(r *http.Request, err error) error {
	var p *problem.Problem
	if errors.As(err, &p) {
		return p
	}
	s.log.Error("ledger witnesses", "request_id", stateOf(r).id, "error", err.Error())
	return problem.New(problem.ServiceUnavailable, "The witnesses of the ledger cannot be read or changed now.").WithRetryAfter(5)
}

func (s *Server) listLedgerWitnesses(_ *call, w http.ResponseWriter, r *http.Request) error {
	lw, err := s.needLedgerWitnesses()
	if err != nil {
		return err
	}
	out, err := lw.List(r.Context())
	if err != nil {
		return s.witnessProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) addLedgerWitness(c *call, w http.ResponseWriter, r *http.Request) error {
	lw, err := s.needLedgerWitnesses()
	if err != nil {
		return err
	}
	var in api.LedgerWitnessCreate
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	out, err := lw.Add(r.Context(), c.session.Username, in)
	if err != nil {
		return s.witnessProblem(r, err)
	}
	c.addDetails(map[string]any{"witnessId": out.ID, "name": out.Name, "enabled": out.Enabled, "independentOfLogOperator": out.IndependentOfLogOperator})
	w.Header().Set("Location", "/api/v1/ledger/witnesses/"+strconv.FormatInt(out.ID, 10))
	s.writeJSON(w, r, http.StatusCreated, out)
	return nil
}

func (s *Server) updateLedgerWitness(c *call, w http.ResponseWriter, r *http.Request) error {
	lw, err := s.needLedgerWitnesses()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64Min("witnessId", 1)
	if p := pp.err(); p != nil {
		return p
	}
	var in api.LedgerWitnessUpdate
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	out, err := lw.Update(r.Context(), id, in)
	if err != nil {
		return s.witnessProblem(r, err)
	}
	c.addDetails(map[string]any{"witnessId": id, "enabled": out.Enabled, "independentOfLogOperator": out.IndependentOfLogOperator})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) removeLedgerWitness(c *call, w http.ResponseWriter, r *http.Request) error {
	lw, err := s.needLedgerWitnesses()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64Min("witnessId", 1)
	if p := pp.err(); p != nil {
		return p
	}
	if err := lw.Remove(r.Context(), id); err != nil {
		return s.witnessProblem(r, err)
	}
	c.addDetails(map[string]any{"witnessId": id})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) updateLedgerWitnessSettings(c *call, w http.ResponseWriter, r *http.Request) error {
	lw, err := s.needLedgerWitnesses()
	if err != nil {
		return err
	}
	var in api.LedgerWitnessSettingsUpdate
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	out, err := lw.UpdateSettings(r.Context(), in)
	if err != nil {
		return s.witnessProblem(r, err)
	}
	c.addDetails(map[string]any{"threshold": out.Threshold, "maxCosignatureAgeSeconds": out.MaxCosignatureAgeSeconds, "assumedColluding": out.AssumedColluding})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getLedgerWitnessPolicy(_ *call, w http.ResponseWriter, r *http.Request) error {
	lw, err := s.needLedgerWitnesses()
	if err != nil {
		return err
	}
	out, err := lw.Policy(r.Context())
	if err != nil {
		return s.witnessProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}
