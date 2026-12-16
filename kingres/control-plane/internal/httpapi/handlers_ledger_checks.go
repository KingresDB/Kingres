// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// LedgerAuditor is what the HTTP layer needs of the scheduled audit of the publication (internal/ledgeraudit). Its state is in the system database
// of the manager leader, so every operation is answered by the leader (forward.go).
type LedgerAuditor interface {
	Status(ctx context.Context) (api.LedgerPublicationAudit, error)
	Update(ctx context.Context, in api.LedgerPublicationAuditUpdate) (api.LedgerPublicationAudit, error)
	RunNow(ctx context.Context) (api.LedgerPublicationAudit, error)
	Acknowledge(ctx context.Context, db string, group *int32, reason, by string) (api.LedgerPublicationAudit, error)
}

func (s *Server) ledgerCheckHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"getLedgerPublicationAudit":              s.getLedgerPublicationAudit,
		"updateLedgerPublicationAudit":           s.updateLedgerPublicationAudit,
		"runLedgerPublicationAudit":              s.runLedgerPublicationAudit,
		"acknowledgeLedgerPublicationAlteration": s.acknowledgeLedgerPublicationAlteration,
		"listLedgerCheckReports":                 s.listLedgerCheckReports,
		"getLedgerCheckReport":                   s.getLedgerCheckReport,
	}
}

func (s *Server) needLedgerAuditor() (LedgerAuditor, error) {
	if s.deps.LedgerAudit == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server does not publish the ledger (no managed instance), so there is no publication to audit.")
	}
	return s.deps.LedgerAudit, nil
}

func (s *Server) getLedgerPublicationAudit(_ *call, w http.ResponseWriter, r *http.Request) error {
	a, err := s.needLedgerAuditor()
	if err != nil {
		return err
	}
	out, err := a.Status(r.Context())
	if err != nil {
		return s.publicationProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) acknowledgeLedgerPublicationAlteration(c *call, w http.ResponseWriter, r *http.Request) error {
	a, err := s.needLedgerAuditor()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.LedgerPublicationAcknowledge
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	c.addDetails(map[string]any{"databaseName": db, "reason": req.Reason, "shardGroupId": req.ShardGroupID})
	out, err := a.Acknowledge(r.Context(), db, req.ShardGroupID, req.Reason, c.session.Username)
	if err != nil {
		return s.publicationProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) updateLedgerPublicationAudit(c *call, w http.ResponseWriter, r *http.Request) error {
	a, err := s.needLedgerAuditor()
	if err != nil {
		return err
	}
	var req api.LedgerPublicationAuditUpdate
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	c.addDetails(map[string]any{"enabled": req.Enabled, "intervalSeconds": req.IntervalSeconds})
	out, err := a.Update(r.Context(), req)
	if err != nil {
		return s.publicationProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) runLedgerPublicationAudit(c *call, w http.ResponseWriter, r *http.Request) error {
	a, err := s.needLedgerAuditor()
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"requested": true})
	out, err := a.RunNow(r.Context())
	if err != nil {
		return s.publicationProblem(r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listLedgerCheckReports(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	kind := pp.enum("kind", api.CheckKindAnchors, api.CheckKindPublication)
	taskID := pp.int64Query("taskId", 1)
	page := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	var tid int64
	if taskID != nil {
		tid = *taskID
	}
	out, err := o.ListCheckReports(r.Context(), db, kind, tid, page)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getLedgerCheckReport(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	id := pp.pathInt64Min("reportId", 1)
	if p := pp.err(); p != nil {
		return p
	}
	out, err := o.GetCheckReport(r.Context(), db, id)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}
