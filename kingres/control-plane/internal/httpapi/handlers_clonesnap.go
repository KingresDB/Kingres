// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// CloneSnapshotSettings is what the HTTP layer needs of the settings of clone and snapshot (phase 23, section 6): internal/ops reads and writes the document in the system database.
type CloneSnapshotSettings interface {
	CloneSnapshotSettings(ctx context.Context) (clonesnap.Settings, error)
	// UpdateCloneSnapshotSettings returns the settings before and after the change.
	UpdateCloneSnapshotSettings(ctx context.Context, u clonesnap.Update) (before, after clonesnap.Settings, err error)
}

func (s *Server) cloneSnapshotHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"getCloneSnapshotSettings":    s.getCloneSnapshotSettings,
		"updateCloneSnapshotSettings": s.updateCloneSnapshotSettings,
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
