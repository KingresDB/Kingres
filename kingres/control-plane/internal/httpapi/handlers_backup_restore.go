// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The operations of the restores (contract 0.49.0): planRestore, startRestore, listRestores and getRestore.

// restoreDetails is what the audit log keeps of a restore request: the names of what is restored and where, never a statement, a row or a secret.
func restoreDetails(req restoreplan.Request) map[string]any {
	d := map[string]any{"kind": req.Kind, "targetType": req.Target.Type}
	if req.Target.RestorePointID != nil {
		d["restorePointId"] = *req.Target.RestorePointID
	}
	if req.GroupID != nil {
		d["groupId"] = *req.GroupID
	}
	if req.Database != "" {
		d["database"] = req.Database
	}
	if req.Table != "" {
		d["table"] = req.Table
	}
	if req.NewName != "" {
		d["newName"] = req.NewName
	}
	return d
}

func (s *Server) planRestore(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	var req restoreplan.Request
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	c.addDetails(restoreDetails(req))
	plan, err := b.PlanRestore(r.Context(), req)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, plan)
	return nil
}

func (s *Server) startRestore(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	var req service.RestoreRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	c.addDetails(restoreDetails(req.Request))
	// the restore of an instance or a cluster replaces data under the instances: it is the administrator's, whatever the role of the operation says
	if (req.Kind == restoreplan.KindCluster || req.Kind == restoreplan.KindInstance) && !auth.Allows(c.session.ClusterRoles, auth.RoleAdmin) {
		return problem.New(problem.Forbidden, "The restore of an instance or of a cluster needs the role kingres_admin.")
	}
	req.Admin = auth.Allows(c.session.ClusterRoles, auth.RoleAdmin)
	t, id, err := b.StartRestore(r.Context(), req, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	d := restoreDetails(req.Request)
	d["taskId"], d["restoreId"] = t.ID, id
	c.addDetails(d)
	s.accepted(w, r, t)
	return nil
}

// restoreEnd is the body of rollbackRestore, takeOverRestore and cleanupRestore: the typed word of the operation.
type restoreEnd struct {
	Confirm string `json:"confirm"`
}

// answerRestoreTask answers 202 with the task of the restore (the paused task that a resume or a takeover continues).
func (s *Server) answerRestoreTask(b BackupService, w http.ResponseWriter, r *http.Request, id int64) error {
	row, err := b.Restore(r.Context(), id)
	if err != nil {
		return backupProblem(err)
	}
	var tid int64
	switch v := row["taskId"].(type) {
	case *int64:
		if v != nil {
			tid = *v
		}
	case int64:
		tid = v
	case int:
		tid = int64(v)
	}
	if tid != 0 {
		if t, terr := s.deps.Store.Task(r.Context(), tid); terr == nil {
			w.Header().Set("Location", "/api/v1/tasks/"+itoa64(t.ID))
			s.writeJSON(w, r, http.StatusAccepted, t)
			return nil
		}
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

func (s *Server) resumeRestore(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("restoreId")
	if p := pp.err(); p != nil {
		return p
	}
	c.addDetails(map[string]any{"restoreId": id})
	if err := b.ResumeRestore(r.Context(), id, c.session.Username); err != nil {
		return backupProblem(err)
	}
	return s.answerRestoreTask(b, w, r, id)
}

func (s *Server) takeOverRestore(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("restoreId")
	if p := pp.err(); p != nil {
		return p
	}
	var req restoreEnd
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	c.addDetails(map[string]any{"restoreId": id})
	if err := b.TakeOverRestore(r.Context(), id, req.Confirm, c.session.Username); err != nil {
		return backupProblem(err)
	}
	return s.answerRestoreTask(b, w, r, id)
}

func (s *Server) rollbackRestore(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.endRestore(c, w, r, func(b BackupService, id int64, word, actor string) (task.Task, error) {
		return b.RollbackRestore(r.Context(), id, word, actor)
	})
}

func (s *Server) cleanupRestore(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.endRestore(c, w, r, func(b BackupService, id int64, word, actor string) (task.Task, error) {
		return b.CleanupRestore(r.Context(), id, word, actor)
	})
}

func (s *Server) endRestore(c *call, w http.ResponseWriter, r *http.Request, start func(b BackupService, id int64, word, actor string) (task.Task, error)) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("restoreId")
	if p := pp.err(); p != nil {
		return p
	}
	var req restoreEnd
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	c.addDetails(map[string]any{"restoreId": id})
	t, err := start(b, id, req.Confirm, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"restoreId": id, "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) listRestores(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Restores(r.Context(), pg.Limit, pg.Cursor)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getRestore(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("restoreId")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Restore(r.Context(), id)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}
