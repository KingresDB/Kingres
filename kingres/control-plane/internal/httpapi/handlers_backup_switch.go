// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
)

// enableBackup starts the task backup.enable (contract 0.49.0). The audit details hold the choices and never a secret: the repository, the restore point mode and the
// number of servers with a choice for the shared WAL device.
func (s *Server) enableBackup(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	var req service.EnableRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	mode := ""
	if req.RestorePointSchedule != nil {
		mode = req.RestorePointSchedule.Mode
	}
	c.addDetails(map[string]any{"repositoryId": req.RepositoryID, "restorePointMode": mode, "walDeviceChoices": len(req.WalDevicePolicy)})
	t, err := b.StartEnable(r.Context(), req, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"repositoryId": req.RepositoryID, "restorePointMode": mode, "walDeviceChoices": len(req.WalDevicePolicy), "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

// disableBackup starts the task backup.disable.
func (s *Server) disableBackup(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	var req service.DisableRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	t, err := b.StartDisable(r.Context(), req, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}
