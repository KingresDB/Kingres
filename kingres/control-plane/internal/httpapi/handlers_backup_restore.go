// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The operations of the restores (contract 0.42.0): planRestore, startRestore, listRestores and getRestore.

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
