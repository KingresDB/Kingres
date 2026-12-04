// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// The memory operations of Warm-up (phase 20, design section 13): the advice, its apply (staged), the revert and the what-if calculator.

func (s *Server) computeMemoryAdvice(c *call, w http.ResponseWriter, r *http.Request) error {
	if _, err := s.warmupRequire(r, "computeMemoryAdvice"); err != nil {
		return err
	}
	o, _ := s.needOps()
	var req warmup.AdviceRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	adv, err := o.ComputeMemoryAdvice(r.Context(), req)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"servers": len(adv.Servers), "reset": req.Reset})
	s.writeJSON(w, r, http.StatusOK, adv)
	return nil
}

func (s *Server) applyMemoryAdvice(c *call, w http.ResponseWriter, r *http.Request) error {
	if _, err := s.warmupRequire(r, "applyMemoryAdvice"); err != nil {
		return err
	}
	o, _ := s.needOps()
	var req ops.ApplyAdviceRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	t, err := o.ApplyMemoryAdvice(r.Context(), c.session.Username, req)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "adviceId": req.AdviceID, "acknowledgeLowering": req.AcknowledgeLowering, "servers": len(req.Servers)})
	s.accepted(w, r, t)
	return nil
}

// revertStagedMemory works while the feature is off: a staged change must always be revertible, and it reads only the managed settings of the servers.
func (s *Server) revertStagedMemory(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req struct {
		Servers []string `json:"servers"`
	}
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	t, err := o.RevertStagedMemory(r.Context(), c.session.Username, req.Servers)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "servers": len(req.Servers)})
	s.accepted(w, r, t)
	return nil
}

// calculateMemory computes from the figures of the last report and works while the feature is off; with fresh it refreshes the report first, which
// opens sessions, so it needs the role ops and the parts enabled and manual.
func (s *Server) calculateMemory(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req warmup.CalcRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	if req.Fresh && (c.session == nil || !auth.Allows(c.session.ClusterRoles, auth.RoleOps)) {
		return problem.New(problem.Forbidden, "A fresh calculation reads the servers and needs the role kingres_ops.")
	}
	v, err := o.CalculateMemory(r.Context(), req)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"fresh": req.Fresh})
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}
