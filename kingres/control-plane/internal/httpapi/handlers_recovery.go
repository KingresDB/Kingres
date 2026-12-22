// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/recovery"
)

// Recoverer is what the HTTP layer needs of the recovery reports (internal/recovery, issue 118). The records are in the leader's system database,
// so the reads go to the leader like the failover reports.
type Recoverer interface {
	FailoverRecovery(ctx context.Context, id int64) (recovery.FailoverRecovery, error)
	Episodes(ctx context.Context, group int32, onlyOpen bool, limit int, cursor string) (recovery.EpisodePage, error)
	Record(ctx context.Context, actor string, req recovery.ObservationRequest) (recovery.Observation, error)
	Drill(ctx context.Context, id int64) (recovery.RestoreDrill, error)
	Drills(ctx context.Context, limit int, cursor string) (recovery.RestoreDrillPage, error)
}

func (s *Server) recoveryHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"getFailoverRecoveryReport": s.getFailoverRecoveryReport,
		"listRedundancyEpisodes":    s.listRedundancyEpisodes,
		"recordRecoveryObservation": s.recordRecoveryObservation,
		"getRestoreDrill":           s.getRestoreDrill,
		"listRestoreDrills":         s.listRestoreDrills,
	}
}

func (s *Server) needRecovery() (Recoverer, error) {
	if s.deps.Recovery == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server cannot report recovery drills (no managed instance).")
	}
	return s.deps.Recovery, nil
}

func (s *Server) getFailoverRecoveryReport(_ *call, w http.ResponseWriter, r *http.Request) error {
	rc, err := s.needRecovery()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("reportId")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := rc.FailoverRecovery(r.Context(), id)
	if err != nil {
		return s.failoverProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listRedundancyEpisodes(_ *call, w http.ResponseWriter, r *http.Request) error {
	rc, err := s.needRecovery()
	if err != nil {
		return err
	}
	pp := newParams(r)
	group := int32(-1)
	if g := pp.int32Query("group"); g != nil {
		if *g < 0 {
			pp.fail("group", "must not be negative", "out_of_range")
		} else {
			group = *g
		}
	}
	open := false
	if o := pp.boolQuery("open"); o != nil {
		open = *o
	}
	pg := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	out, err := rc.Episodes(r.Context(), group, open, pg.Limit, pg.Cursor)
	if err != nil {
		return s.failoverProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) recordRecoveryObservation(c *call, w http.ResponseWriter, r *http.Request) error {
	rc, err := s.needRecovery()
	if err != nil {
		return err
	}
	var req recovery.ObservationRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	out, err := rc.Record(r.Context(), c.session.Username, req)
	if err != nil {
		return s.failoverProblem(r, err)
	}
	c.addDetails(map[string]any{"subjectType": out.SubjectType, "subjectId": out.SubjectID, "kind": out.Kind, "observationId": out.ID})
	s.writeJSON(w, r, http.StatusCreated, out)
	return nil
}

func (s *Server) getRestoreDrill(_ *call, w http.ResponseWriter, r *http.Request) error {
	rc, err := s.needRecovery()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("restoreId")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := rc.Drill(r.Context(), id)
	if err != nil {
		return s.failoverProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listRestoreDrills(_ *call, w http.ResponseWriter, r *http.Request) error {
	rc, err := s.needRecovery()
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	out, err := rc.Drills(r.Context(), pg.Limit, pg.Cursor)
	if err != nil {
		return s.failoverProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}
