// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// CloneSnapshotSettings is what the HTTP layer needs of the settings of clone and snapshot (phase 23, section 6): internal/ops reads and writes the document in the system database.
type CloneSnapshotSettings interface {
	CloneSnapshotSettings(ctx context.Context) (clonesnap.Settings, error)
	// UpdateCloneSnapshotSettings returns the settings before and after the change.
	UpdateCloneSnapshotSettings(ctx context.Context, u clonesnap.Update) (before, after clonesnap.Settings, err error)
	// DatabaseClonePlan makes the plan of a clone (the leader asks every server for its storage report).
	DatabaseClonePlanOf(ctx context.Context, db, mode, from, strategy string) (clonesnap.Plan, error)
	// ReopenDatabase starts the task database.reopen (always allowed; 404 when the database is not closed, 409 closure_task_running while the closing task is alive).
	ReopenDatabase(ctx context.Context, db, actor string) (task.Task, error)
	// CloneDatabase starts the task database.clone after the checks of design 10.1.
	CloneDatabase(ctx context.Context, req clonesnap.CloneRequest, actor string) (task.Task, error)
}

func (s *Server) cloneSnapshotHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"getCloneSnapshotSettings":    s.getCloneSnapshotSettings,
		"updateCloneSnapshotSettings": s.updateCloneSnapshotSettings,
		"getDatabaseClonePlan":        s.getDatabaseClonePlan,
		"reopenDatabase":              s.reopenDatabase,
		"cloneDatabase":               s.cloneDatabase,
	}
}

func (s *Server) needCloneSnapshot() (CloneSnapshotSettings, error) {
	if s.deps.CloneSnapshot == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server is not configured to manage a PostgreSQL instance (pg-bin-dir).")
	}
	return s.deps.CloneSnapshot, nil
}

func (s *Server) getCloneSnapshotSettings(_ *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	out, err := cs.CloneSnapshotSettings(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) updateCloneSnapshotSettings(c *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	var u clonesnap.Update
	if err := s.bodyClosed(w, r, &u); err != nil {
		return err
	}
	if u.Empty() {
		return problem.Validation("The settings update is invalid.", problem.FieldError{Field: "/", Message: "at least one group (clone, databaseSnapshots, tableSnapshots) is required", Code: "required"})
	}
	before, after, err := cs.UpdateCloneSnapshotSettings(r.Context(), u)
	if err != nil {
		return err
	}
	// The audit event names what changed (the settings hold no secret): the old and the new value of every setting that differs.
	if ch := clonesnap.Changes(before, after); len(ch) > 0 {
		c.addDetails(map[string]any{"changed": ch})
	}
	s.writeJSON(w, r, http.StatusOK, after)
	return nil
}

// getDatabaseClonePlan is a GET with a side effect (the probe of every server writes and removes files), so it is limited to one plan per database per ten seconds.
func (s *Server) getDatabaseClonePlan(_ *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	mode := pp.enum("mode", clonesnap.ModeData, clonesnap.ModeStructure)
	strategy := pp.enum("strategy", "auto", clonesnap.StrategyFileCopy, clonesnap.StrategyWalLog)
	from := pp.maxLen("from", 128)
	if p := pp.err(); p != nil {
		return p
	}
	out, err := cs.DatabaseClonePlanOf(r.Context(), db, mode, from, strategy)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// reopenDatabase puts back a database that a closure left closed. It is allowed with the part off (a closed database must be openable, rule 1).
func (s *Server) reopenDatabase(c *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	t, err := cs.ReopenDatabase(r.Context(), db, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	s.accepted(w, r, t)
	return nil
}

// cloneDatabase starts the clone of a database (design 10.1): the body is closed, the checks and the plan are the service's.
func (s *Server) cloneDatabase(c *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	var req clonesnap.CloneRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	req.Source = db
	t, err := cs.CloneDatabase(r.Context(), req, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "name": req.Name})
	s.accepted(w, r, t)
	return nil
}
