// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// AtomicVisibilityService is what the HTTP layer needs of atomic visibility of distributed transactions (internal/atomicvis; phase 8, not released; contract 0.51.0,
// a placeholder number). Every operation runs on the manager leader (the reads too: the state is in its system database and the keeper runs there). A refusal is a
// *problem.Problem with the reasons; no answer holds a password, a connection string or the text of a driver error.
type AtomicVisibilityService interface {
	Status(ctx context.Context, db string) (api.AtomicVisibility, error)
	RequestSet(ctx context.Context, actor, db string, req api.SetAtomicVisibilityRequest) (task.Task, error)
	SetKill(ctx context.Context, actor string, on bool) (api.AtomicVisibilityKill, error)
}

func (s *Server) atomicVisibilityHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"getAtomicVisibility":    s.getAtomicVisibility,
		"setAtomicVisibility":    s.setAtomicVisibility,
		"killAtomicVisibility":   s.killAtomicVisibility,
		"unkillAtomicVisibility": s.unkillAtomicVisibility,
	}
}

func (s *Server) needAtomicVisibility() (AtomicVisibilityService, error) {
	if s.deps.AtomicVisibility == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server does not run atomic visibility of distributed transactions (no managed instance, or the feature is not built in).")
	}
	return s.deps.AtomicVisibility, nil
}

// avProblem keeps a problem as it is and hides every other error behind a 503: the text of an internal error is logged, never sent.
func (s *Server) avProblem(r *http.Request, err error) error {
	var p *problem.Problem
	if errors.As(err, &p) {
		return p
	}
	if errors.Is(err, task.ErrSubjectBusy) {
		return problem.New(problem.OperationInProgress, "Another operation on this database is still running.")
	}
	s.log.Error("atomic visibility", "request_id", stateOf(r).id, "error", err)
	return problem.New(problem.ServiceUnavailable, "The atomic visibility state cannot be read or changed now.").WithRetryAfter(5)
}

// avDatabase reads the name of the database and checks that it exists (404 otherwise).
func (s *Server) avDatabase(r *http.Request) (string, error) {
	pp := newParams(r)
	name := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return "", p
	}
	if _, err := s.deps.Store.Database(r.Context(), name); err != nil {
		return "", s.storeProblem(r, err, "Database \""+name+"\" does not exist.")
	}
	return name, nil
}

func (s *Server) getAtomicVisibility(_ *call, w http.ResponseWriter, r *http.Request) error {
	av, err := s.needAtomicVisibility()
	if err != nil {
		return err
	}
	db, err := s.avDatabase(r)
	if err != nil {
		return err
	}
	out, err := av.Status(r.Context(), db)
	if err != nil {
		return s.avProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) setAtomicVisibility(c *call, w http.ResponseWriter, r *http.Request) error {
	av, err := s.needAtomicVisibility()
	if err != nil {
		return err
	}
	db, err := s.avDatabase(r)
	if err != nil {
		return err
	}
	var req api.SetAtomicVisibilityRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	t, err := av.RequestSet(r.Context(), c.session.Username, db, req)
	if err != nil {
		return s.avProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "mode": req.Mode})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) killAtomicVisibility(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.setKill(c, w, r, true)
}

func (s *Server) unkillAtomicVisibility(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.setKill(c, w, r, false)
}

func (s *Server) setKill(c *call, w http.ResponseWriter, r *http.Request, on bool) error {
	av, err := s.needAtomicVisibility()
	if err != nil {
		return err
	}
	out, err := av.SetKill(r.Context(), c.session.Username, on)
	if err != nil {
		return s.avProblem(r, err)
	}
	c.addDetails(map[string]any{"kill": on, "pendingServers": len(out.PendingServerIds)})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}
