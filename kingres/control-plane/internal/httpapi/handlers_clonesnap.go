// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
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
	DatabaseClonePlanOf(ctx context.Context, db, mode, from, strategy, purpose string) (clonesnap.Plan, error)
	// ReopenDatabase starts the task database.reopen (always allowed; 404 when the database is not closed, 409 closure_task_running while the closing task is alive).
	ReopenDatabase(ctx context.Context, db, actor string) (task.Task, error)
	// CloneDatabase starts the task database.clone after the checks of design 10.1.
	CloneDatabase(ctx context.Context, req clonesnap.CloneRequest, actor string) (task.Task, error)
	// The snapshots of a database (design 12): the reads and the update are allowed with the part off, a delete too; a snapshot is found by the name its row records.
	ListDatabaseSnapshots(ctx context.Context, db string) (api.DatabaseSnapshotList, error)
	ListOrphanDatabaseSnapshots(ctx context.Context) (api.OrphanSnapshotList, error)
	GetDatabaseSnapshot(ctx context.Context, db string, id int64) (api.DatabaseSnapshot, error)
	CreateDatabaseSnapshot(ctx context.Context, req clonesnap.SnapshotRequest, actor string) (task.Task, error)
	UpdateDatabaseSnapshot(ctx context.Context, db string, id int64, u clonesnap.SnapshotUpdate) (api.DatabaseSnapshot, error)
	DeleteDatabaseSnapshot(ctx context.Context, db string, id int64, confirm, actor string) (task.Task, error)
	// Going back to a snapshot (design 13): the plan, and the task database.snapshot.revert after the checks of 13.2.
	DatabaseSnapshotGoBackPlan(ctx context.Context, db string, id int64) (api.GoBackPlan, error)
	RevertDatabaseToSnapshot(ctx context.Context, req clonesnap.GoBackRequest, actor string) (task.Task, error)
	// The snapshots of a table (design 14): the reads and the update are allowed with the part off, a delete too.
	ListTableSnapshots(ctx context.Context, db, schema, table string) (api.TableSnapshotList, error)
	TableSnapshotPlan(ctx context.Context, db, schema, table string) (api.TableSnapshotPlan, error)
	CreateTableSnapshot(ctx context.Context, req clonesnap.TableSnapshotRequest, actor string) (task.Task, error)
	GetTableSnapshot(ctx context.Context, db, schema, table string, id int64) (api.TableSnapshot, error)
	UpdateTableSnapshot(ctx context.Context, db, schema, table string, id int64, u clonesnap.SnapshotUpdate) (api.TableSnapshot, error)
	DeleteTableSnapshot(ctx context.Context, db, schema, table string, id int64, confirm, actor string) (task.Task, error)
	TableSnapshotGoBackPlan(ctx context.Context, db, schema, table string, id int64, keepBefore bool) (api.TableGoBackPlan, error)
	RevertTableToSnapshot(ctx context.Context, req clonesnap.TableGoBackRequest, actor string) (task.Task, error)
}

func (s *Server) cloneSnapshotHandlers() map[string]handlerFunc {
	m := map[string]handlerFunc{
		"getCloneSnapshotSettings":      s.getCloneSnapshotSettings,
		"updateCloneSnapshotSettings":   s.updateCloneSnapshotSettings,
		"getDatabaseClonePlan":          s.getDatabaseClonePlan,
		"reopenDatabase":                s.reopenDatabase,
		"cloneDatabase":                 s.cloneDatabase,
		"cloneDatabaseFromSnapshot":     s.cloneDatabaseFromSnapshot,
		"listDatabaseSnapshots":         s.listDatabaseSnapshots,
		"createDatabaseSnapshot":        s.createDatabaseSnapshot,
		"getDatabaseSnapshot":           s.getDatabaseSnapshot,
		"updateDatabaseSnapshot":        s.updateDatabaseSnapshot,
		"deleteDatabaseSnapshot":        s.deleteDatabaseSnapshot,
		"getDatabaseSnapshotGoBackPlan": s.getDatabaseSnapshotGoBackPlan,
		"listOrphanDatabaseSnapshots":   s.listOrphanDatabaseSnapshots,
		"revertDatabaseToSnapshot":      s.revertDatabaseToSnapshot,
	}
	for k, v := range s.tableSnapshotHandlers() {
		m[k] = v
	}
	return m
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
	purpose := pp.enum("for", "clone", "snapshot")
	from := pp.maxLen("from", 128)
	if p := pp.err(); p != nil {
		return p
	}
	out, err := cs.DatabaseClonePlanOf(r.Context(), db, mode, from, strategy, purpose)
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

// cloneDatabaseFromSnapshot is cloneDatabase with the snapshot of the path as its source (design 12.5): the body has no confirmation of a closure, because nothing is closed.
func (s *Server) cloneDatabaseFromSnapshot(c *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	id := pp.pathInt64Min("snapshotId", 1)
	if p := pp.err(); p != nil {
		return p
	}
	var body clonesnap.CloneFromSnapshotRequest
	if err := s.bodyClosed(w, r, &body); err != nil {
		return err
	}
	req := clonesnap.CloneRequest{Source: db, Snapshot: id, Name: body.Name, Mode: body.Mode, Owner: body.Owner, CopyGrants: body.CopyGrants, CopySettings: body.CopySettings,
		ConnectionLimit: body.ConnectionLimit, Strategy: body.Strategy}
	t, err := cs.CloneDatabase(r.Context(), req, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "name": req.Name, "snapshot": id})
	s.accepted(w, r, t)
	return nil
}

// ---------------------------------------------------------------- the snapshots of a database (design 12, contract 0.50.0)

func (s *Server) listDatabaseSnapshots(_ *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := cs.ListDatabaseSnapshots(r.Context(), db)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getDatabaseSnapshot(_ *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	id := pp.pathInt64Min("snapshotId", 1)
	if p := pp.err(); p != nil {
		return p
	}
	out, err := cs.GetDatabaseSnapshot(r.Context(), db, id)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// createDatabaseSnapshot starts the snapshot of a database (design 12.1): the body is closed, the checks and the plan are the service's.
func (s *Server) createDatabaseSnapshot(c *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	var req clonesnap.SnapshotRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	req.Database = db
	t, err := cs.CreateDatabaseSnapshot(r.Context(), req, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "label": req.Label})
	s.accepted(w, r, t)
	return nil
}

// snapshotUpdateBody is the body of updateDatabaseSnapshot; ExpiresAt keeps the raw value so that "absent" and null differ.
type snapshotUpdateBody struct {
	Label     *string         `json:"label"`
	Note      *string         `json:"note"`
	ExpiresAt json.RawMessage `json:"expiresAt"`
}

func (s *Server) updateDatabaseSnapshot(c *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	id := pp.pathInt64Min("snapshotId", 1)
	if p := pp.err(); p != nil {
		return p
	}
	var b snapshotUpdateBody
	if err := s.bodyClosed(w, r, &b); err != nil {
		return err
	}
	u := clonesnap.SnapshotUpdate{Label: b.Label, Note: b.Note}
	if len(b.ExpiresAt) > 0 {
		u.ExpiresSet = true
		if string(b.ExpiresAt) != "null" {
			var t string
			if err := json.Unmarshal(b.ExpiresAt, &t); err != nil {
				return problem.Validation("The request is invalid.", problem.FieldError{Field: "/expiresAt", Message: "must be a time in RFC 3339 or null", Code: "invalid"})
			}
			u.ExpiresAt = &t
		}
	}
	out, err := cs.UpdateDatabaseSnapshot(r.Context(), db, id, u)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"snapshot": id})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) deleteDatabaseSnapshot(c *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	id := pp.pathInt64Min("snapshotId", 1)
	confirm := pp.maxLen("confirm", 128)
	if confirm == "" {
		pp.fail("confirm", "is required: the label of the snapshot, or its id when it has none", "required")
	}
	if p := pp.err(); p != nil {
		return p
	}
	t, err := cs.DeleteDatabaseSnapshot(r.Context(), db, id, confirm, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "snapshot": id})
	s.accepted(w, r, t)
	return nil
}

// getDatabaseSnapshotGoBackPlan is the plan of going back (design 13.1, 13.5): the checks, what is lost and the three methods side by side.
func (s *Server) getDatabaseSnapshotGoBackPlan(_ *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	id := pp.pathInt64Min("snapshotId", 1)
	if p := pp.err(); p != nil {
		return p
	}
	out, err := cs.DatabaseSnapshotGoBackPlan(r.Context(), db, id)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// revertDatabaseToSnapshot starts the going back (design 13.3): the body is closed, the method has no default, the checks and the plan are the service's.
func (s *Server) revertDatabaseToSnapshot(c *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	id := pp.pathInt64Min("snapshotId", 1)
	if p := pp.err(); p != nil {
		return p
	}
	var req clonesnap.GoBackRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	if req.Method == "" {
		return problem.Validation("The request is invalid.", problem.FieldError{Field: "/method", Message: "is required: swap, copy or copyOpen; there is no default, the administrator chooses at every going back", Code: "required"})
	}
	req.Database, req.Snapshot = db, id
	t, err := cs.RevertDatabaseToSnapshot(r.Context(), req, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "snapshot": id, "method": req.Method})
	s.accepted(w, r, t)
	return nil
}

// listOrphanDatabaseSnapshots lists the snapshots of databases that no longer exist (design 25, "Orphan snapshots"): they can only be deleted.
func (s *Server) listOrphanDatabaseSnapshots(_ *call, w http.ResponseWriter, r *http.Request) error {
	cs, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	out, err := cs.ListOrphanDatabaseSnapshots(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}
