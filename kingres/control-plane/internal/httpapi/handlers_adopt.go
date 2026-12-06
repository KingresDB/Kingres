// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// The adoption of an existing database (issue 59, ADR 0070; contract 0.91.0, a placeholder revision).

func (s *Server) adoptHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"listUnmanagedDatabases": s.listUnmanagedDatabases,
		"getDatabaseAdoption":    s.getDatabaseAdoption,
		"adoptDatabase":          s.adoptDatabase,
	}
}

func (s *Server) listUnmanagedDatabases(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	out, err := o.ListUnmanagedDatabases(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getDatabaseAdoption(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	name := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := o.GetDatabaseAdoption(r.Context(), name)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) adoptDatabase(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	name := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	// the audit event is written also when the request is refused, with the database
	c.details = map[string]any{"database": name}
	var req api.AdoptDatabaseRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	in, details, err := o.PrepareAdoptDatabase(r.Context(), c.session.Username, name, req)
	if err != nil {
		return err
	}
	c.details = details
	t, err := o.StartTask(r.Context(), ops.KindDatabaseAdopt, "database", name, in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	s.accepted(w, r, t)
	return nil
}
