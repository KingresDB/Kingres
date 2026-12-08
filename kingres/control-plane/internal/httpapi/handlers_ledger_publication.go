// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

// LedgerPublisher is what the HTTP layer needs of the publication of the ledger (internal/ledgerround): the aggregate of a database, the
// list of its aggregates and the state of the publication. The data is in the system database of the manager leader, so these reads are
// answered by the leader (forward.go). Nothing in an answer holds a secret or a row of a user database.
type LedgerPublisher interface {
	Aggregate(ctx context.Context, db string, size *int64) (api.LedgerAggregate, error)
	Aggregates(ctx context.Context, db string, p store.Page) (api.LedgerAggregatePage, error)
	Publication(ctx context.Context) (api.LedgerPublication, error)
	// AggregateEpoch and StartAggregateEpochRequest serve the new epoch of the aggregate log after a restore (contract 0.51.0).
	AggregateEpoch(ctx context.Context, db string) (api.LedgerAggregateEpoch, error)
	StartAggregateEpochRequest(ctx context.Context, db, actor string, in api.LedgerAggregateEpochRequest) (api.LedgerAggregateEpochResult, error)
	// AbandonAggregateEpochRequest and ResendAggregateEpochRequest end the freeze of a start that did not complete, and send the closing statement again.
	AbandonAggregateEpochRequest(ctx context.Context, db, actor string, in api.LedgerAggregateEpochAbandonRequest) (api.LedgerAggregateEpoch, error)
	ResendAggregateEpochRequest(ctx context.Context, db string) (api.LedgerAggregateEpochResult, error)
}

func (s *Server) ledgerPublicationHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"getLedgerPublication":              s.getLedgerPublication,
		"getLedgerAggregate":                s.getLedgerAggregate,
		"listLedgerAggregates":              s.listLedgerAggregates,
		"getLedgerAggregateEpoch":           s.getLedgerAggregateEpoch,
		"startLedgerAggregateEpoch":         s.startLedgerAggregateEpoch,
		"abandonLedgerAggregateEpochStart":  s.abandonLedgerAggregateEpochStart,
		"resendLedgerAggregateEpochClosing": s.resendLedgerAggregateEpochClosing,
	}
}

func (s *Server) needLedgerPublisher() (LedgerPublisher, error) {
	if s.deps.LedgerPublication == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server does not publish the ledger (no managed instance).")
	}
	return s.deps.LedgerPublication, nil
}

// publicationProblem keeps a problem and hides every other error behind a 503.
func (s *Server) publicationProblem(r *http.Request, err error) error {
	var p *problem.Problem
	if errors.As(err, &p) {
		return p
	}
	s.log.Error("ledger publication", "request_id", stateOf(r).id, "error", err)
	return problem.New(problem.ServiceUnavailable, "The publication of the ledger cannot be read now.").WithRetryAfter(5)
}

func (s *Server) getLedgerPublication(_ *call, w http.ResponseWriter, r *http.Request) error {
	lp, err := s.needLedgerPublisher()
	if err != nil {
		return err
	}
	out, err := lp.Publication(r.Context())
	if err != nil {
		return s.publicationProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getLedgerAggregate(_ *call, w http.ResponseWriter, r *http.Request) error {
	lp, err := s.needLedgerPublisher()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	size := pp.int64Query("size", 1)
	if p := pp.err(); p != nil {
		return p
	}
	out, err := lp.Aggregate(r.Context(), db, size)
	if err != nil {
		return s.publicationProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listLedgerAggregates(_ *call, w http.ResponseWriter, r *http.Request) error {
	lp, err := s.needLedgerPublisher()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	page := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	out, err := lp.Aggregates(r.Context(), db, page)
	if err != nil {
		return s.publicationProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getLedgerAggregateEpoch(_ *call, w http.ResponseWriter, r *http.Request) error {
	lp, err := s.needLedgerPublisher()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := lp.AggregateEpoch(r.Context(), db)
	if err != nil {
		return s.publicationProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) startLedgerAggregateEpoch(c *call, w http.ResponseWriter, r *http.Request) error {
	lp, err := s.needLedgerPublisher()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	var in api.LedgerAggregateEpochRequest
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	c.addDetails(map[string]any{"kind": in.Kind})
	out, err := lp.StartAggregateEpochRequest(r.Context(), db, c.session.Username, in)
	if err != nil {
		return s.publicationProblem(r, err)
	}
	c.addDetails(map[string]any{"epoch": out.NextEpoch, "accepted": len(out.Accepted), "behind": len(out.Behind)})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) abandonLedgerAggregateEpochStart(c *call, w http.ResponseWriter, r *http.Request) error {
	lp, err := s.needLedgerPublisher()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	var in api.LedgerAggregateEpochAbandonRequest
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	out, err := lp.AbandonAggregateEpochRequest(r.Context(), db, c.session.Username, in)
	if err != nil {
		return s.publicationProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) resendLedgerAggregateEpochClosing(c *call, w http.ResponseWriter, r *http.Request) error {
	lp, err := s.needLedgerPublisher()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := lp.ResendAggregateEpochRequest(r.Context(), db)
	if err != nil {
		return s.publicationProblem(r, err)
	}
	c.addDetails(map[string]any{"resent": len(out.Resent), "behind": len(out.Behind)})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}
