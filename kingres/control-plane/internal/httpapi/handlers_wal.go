// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// walChecker is implemented by the setup service when it can check the WAL root of this machine (phase 20).
type walChecker interface {
	CheckWalDirectory(dir string, replicas int) wire.WalCheckResponse
}

// checkWalDirectory checks the WAL root named by a setup or join request. It returns the answer of the check (nil when no directory was named) and the
// refusal, 409 wal_directory_unusable with the reasons, when the directory cannot be used.
func (s *Server) checkWalDirectory(dir *string, replicas int) (*wire.WalCheckResponse, error) {
	if dir == nil || *dir == "" {
		return nil, nil
	}
	c, ok := s.deps.SetupService.(walChecker)
	if !ok {
		return nil, problem.New(problem.UnsupportedOp, "This server cannot check a WAL directory.")
	}
	resp := c.CheckWalDirectory(*dir, replicas)
	if resp.OK {
		return &resp, nil
	}
	msg := "The WAL directory cannot be used."
	if len(resp.Reasons) > 0 {
		msg = resp.Reasons[0].Text
	}
	return &resp, problem.New(problem.WalDirectoryUnusable, msg).WithReasons(resp.Reasons)
}

// getWalDirectory is the WAL directory of one server: file metadata and the state of an unfinished move. It works while Warm-up is off.
func (s *Server) getWalDirectory(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathServerID("serverId")
	if p := pp.err(); p != nil {
		return p
	}
	v, err := o.GetWalDirectory(r.Context(), id)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

// moveWalDirectory starts the task wal.move for a server (202). It needs the parts enabled and walMove.
func (s *Server) moveWalDirectory(c *call, w http.ResponseWriter, r *http.Request) error {
	if _, err := s.warmupRequire(r, "moveWalDirectory"); err != nil {
		return err
	}
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathServerID("serverId")
	if p := pp.err(); p != nil {
		return p
	}
	var req ops.MoveWalRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	t, err := o.MoveWalDirectory(r.Context(), c.session.Username, id, req)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"server": id, "directory": req.Directory, "taskId": t.ID, "acknowledgePrimaryOutage": req.AcknowledgePrimaryOutage})
	s.accepted(w, r, t)
	return nil
}
