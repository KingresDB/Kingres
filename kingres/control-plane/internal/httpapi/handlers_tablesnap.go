// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The snapshots of a table (contract 0.50.0, phase 23, design section 14).

func (s *Server) tableSnapshotHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"listTableSnapshots":   s.listTableSnapshots,
		"getTableSnapshotPlan": s.getTableSnapshotPlan,
		"createTableSnapshot":  s.createTableSnapshot,
		"getTableSnapshot":     s.getTableSnapshot,
		"updateTableSnapshot":  s.updateTableSnapshot,
		"deleteTableSnapshot":  s.deleteTableSnapshot,

		"getTableSnapshotGoBackPlan": s.getTableSnapshotGoBackPlan,
		"revertTableToSnapshot":      s.revertTableToSnapshot,
	}
}

func (s *Server) listTableSnapshots(_ *call, w http.ResponseWriter, r *http.Request) error {
	ts, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := ts.ListTableSnapshots(r.Context(), db, schema, table)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getTableSnapshotPlan(_ *call, w http.ResponseWriter, r *http.Request) error {
	ts, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := ts.TableSnapshotPlan(r.Context(), db, schema, table)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) createTableSnapshot(c *call, w http.ResponseWriter, r *http.Request) error {
	ts, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	if p := pp.err(); p != nil {
		return p
	}
	var req clonesnap.TableSnapshotRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	req.Database, req.Schema, req.Table = db, schema, table
	t, err := ts.CreateTableSnapshot(r.Context(), req, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "table": schema + "." + table, "label": req.Label})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) getTableSnapshot(_ *call, w http.ResponseWriter, r *http.Request) error {
	ts, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	id := pp.pathInt64Min("snapshotId", 1)
	if p := pp.err(); p != nil {
		return p
	}
	out, err := ts.GetTableSnapshot(r.Context(), db, schema, table, id)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) updateTableSnapshot(c *call, w http.ResponseWriter, r *http.Request) error {
	ts, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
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
	out, err := ts.UpdateTableSnapshot(r.Context(), db, schema, table, id, u)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"snapshot": id, "table": schema + "." + table})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) deleteTableSnapshot(c *call, w http.ResponseWriter, r *http.Request) error {
	ts, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	id := pp.pathInt64Min("snapshotId", 1)
	confirm := pp.maxLen("confirm", clonesnap.SnapshotMaxLabel)
	if confirm == "" {
		pp.fail("confirm", "is required: the label of the snapshot, or its id when it has none", "required")
	}
	if p := pp.err(); p != nil {
		return p
	}
	t, err := ts.DeleteTableSnapshot(r.Context(), db, schema, table, id, confirm, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "snapshot": id, "table": schema + "." + table})
	s.accepted(w, r, t)
	return nil
}

// getTableSnapshotGoBackPlan is the plan of going back a table (design 15.2, 15.3): the refusals, the lock and its estimate, what is lost.
func (s *Server) getTableSnapshotGoBackPlan(_ *call, w http.ResponseWriter, r *http.Request) error {
	ts, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	id := pp.pathInt64Min("snapshotId", 1)
	keepQ := pp.boolQuery("keepBefore")
	if p := pp.err(); p != nil {
		return p
	}
	keep := keepQ == nil || *keepQ
	out, err := ts.TableSnapshotGoBackPlan(r.Context(), db, schema, table, id, keep)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// revertTableToSnapshot is the going back of a table (design 15): the task table.snapshot.revert after the checks of 15.2.
func (s *Server) revertTableToSnapshot(c *call, w http.ResponseWriter, r *http.Request) error {
	ts, err := s.needCloneSnapshot()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	id := pp.pathInt64Min("snapshotId", 1)
	if p := pp.err(); p != nil {
		return p
	}
	var req clonesnap.TableGoBackRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	req.Database, req.Schema, req.Table, req.Snapshot = db, schema, table, id
	t, err := ts.RevertTableToSnapshot(r.Context(), req, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "snapshot": id, "table": schema + "." + table})
	s.accepted(w, r, t)
	return nil
}
