// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The incoming transfers over REST (contract 0.55.0). The handlers hold the shape of the requests and the mapping of the answers; the service behind
// them (Deps.LiveIn) owns the records, the tasks and the keeper. List, get and abandon are the operations of the outgoing direction and serve both.

func (s *Server) liveInHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"previewIncomingTransfer":   s.previewIncomingTransfer,
		"startIncomingTransfer":     s.startIncomingTransfer,
		"getIncomingTransferReport": s.getIncomingTransferReport,
		"cutoverIncomingTransfer":   s.cutoverIncomingTransfer,
		"pauseLiveTransfer":         s.pauseLiveTransfer,
		"resumeLiveTransfer":        s.resumeLiveTransfer,
	}
}

// liveInErr maps what the incoming service returns; what it does not know goes through the outgoing mapping.
func liveInErr(err error) error {
	switch {
	case errors.Is(err, livetransfer.ErrNotConfirmed):
		p := problem.New(problem.AcknowledgementMissing, "The confirmation text is not the one asked for.")
		p.Errors = append(p.Errors, problem.FieldError{Field: "/confirm", Message: "must be exactly: " + livetransfer.ConfirmWritersStopped, Code: "acknowledgement_missing"})
		return p
	case errors.Is(err, livetransfer.ErrNotStreaming):
		return problem.New(problem.TransferNotReady, "The transfer is not streaming, so it cannot be cut over now.")
	case errors.Is(err, livetransfer.ErrNoSource):
		return problem.Validation("The connection is not valid.", problem.FieldError{Field: "/connectionId", Message: "there is no such connection of purpose source", Code: "not_found"})
	}
	return liveOutErr(err)
}

// inRequestOf checks the shape of a preview or start body.
func inRequestOf(req api.LiveTransferIncomingStart) (livetransfer.InStartRequest, error) {
	var errs []problem.FieldError
	if req.DatabaseName == "" || len(req.DatabaseName) > 63 {
		errs = append(errs, problem.FieldError{Field: "/databaseName", Message: "must be 1 to 63 bytes", Code: "out_of_range"})
	}
	if req.ConnectionID < 1 {
		errs = append(errs, problem.FieldError{Field: "/connectionId", Message: "must be the id of a connection", Code: "required"})
	}
	out := livetransfer.InStartRequest{Database: req.DatabaseName, ConnectionID: req.ConnectionID, SourceDatabase: req.SourceDatabase,
		Acknowledge: req.Acknowledge, SourcePublication: req.SourcePublication, Digest: req.PreflightDigest}
	for i, t := range req.Tables {
		if t.Schema == "" || t.Name == "" {
			errs = append(errs, problem.FieldError{Field: "/tables/" + itoa(i), Message: "needs a schema and a name", Code: "required"})
			continue
		}
		switch t.Kind {
		case "", "local", "reference", "distributed":
		default:
			errs = append(errs, problem.FieldError{Field: "/tables/" + itoa(i) + "/kind", Message: "must be local, reference or distributed", Code: "invalid_value"})
		}
		switch t.Ledger {
		case "", livetransfer.LedgerAppendOnly, livetransfer.LedgerUpdatable:
		default:
			errs = append(errs, problem.FieldError{Field: "/tables/" + itoa(i) + "/ledger", Message: "must be append_only or updatable", Code: "invalid_value"})
		}
		c := livetransfer.InTableChoice{Schema: t.Schema, Name: t.Name, Kind: t.Kind, Excluded: t.Excluded, Ledger: t.Ledger}
		if t.Distribution != nil {
			if t.Distribution.BucketCount < 0 || t.Distribution.BucketCount > 4096 {
				errs = append(errs, problem.FieldError{Field: "/tables/" + itoa(i) + "/distribution/bucketCount", Message: "must be 1 to 4096", Code: "out_of_range"})
			}
			c.Distribution = &livetransfer.InDistribution{Column: t.Distribution.Column, ColocateWith: t.Distribution.ColocateWith, BucketCount: t.Distribution.BucketCount}
		}
		out.Tables = append(out.Tables, c)
	}
	if len(errs) > 0 {
		return out, problem.Validation("The transfer is not valid.", errs...)
	}
	return out, nil
}

func itoa(i int) string { return strconv.Itoa(i) }

func choiceOf(c *livetransfer.InTableChoice) *api.LiveTransferIncomingChoice {
	if c == nil {
		return nil
	}
	o := &api.LiveTransferIncomingChoice{Schema: c.Schema, Name: c.Name, Kind: c.Kind, Excluded: c.Excluded, Ledger: c.Ledger}
	if c.Distribution != nil {
		o.Distribution = &api.LiveTransferIncomingDistribution{Column: c.Distribution.Column, ColocateWith: c.Distribution.ColocateWith, BucketCount: c.Distribution.BucketCount}
	}
	return o
}

func inTablesOf(in []livetransfer.InTableReport) []api.LiveTransferIncomingTable {
	out := make([]api.LiveTransferIncomingTable, 0, len(in))
	for _, t := range in {
		out = append(out, api.LiveTransferIncomingTable{Schema: t.Schema, Name: t.Name, Kind: t.Kind, SizeBytes: t.SizeBytes, HasKey: t.HasKey, KeyColumns: t.KeyColumns, Proposal: choiceOf(t.Proposal),
			Path: t.Path, PathReason: t.PathReason, State: t.State, RowsCopied: t.RowsCopied, RowsApplied: t.RowsApplied, LastCode: t.LastCode})
	}
	return out
}

func inReportOf(r livetransfer.Report) api.LiveTransferIncomingPreflight {
	out := api.LiveTransferIncomingPreflight{Digest: r.Digest, CanStart: r.CanStart, Items: []api.LiveTransferIncomingReportItem{}}
	for _, it := range r.Items {
		out.Items = append(out.Items, api.LiveTransferIncomingReportItem{ID: it.ID, Severity: string(it.Severity), Subject: it.Subject, Detail: it.Detail, Statement: it.Statement, Given: it.Given})
	}
	return out
}

func (s *Server) liveIn() (livetransfer.InService, error) {
	if s.deps.LiveIn == nil {
		return nil, problem.New(problem.ServiceUnavailable, "This server cannot run an incoming live transfer.")
	}
	return s.deps.LiveIn, nil
}

func (s *Server) previewIncomingTransfer(c *call, w http.ResponseWriter, r *http.Request) error {
	var body api.LiveTransferIncomingStart
	if err := s.decodeStrict(w, r, &body); err != nil {
		return err
	}
	req, err := inRequestOf(body)
	if err != nil {
		return err
	}
	svc, err := s.liveIn()
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"databaseName": req.Database, "connectionId": req.ConnectionID})
	p, err := svc.Preview(r.Context(), req)
	if err != nil {
		return liveInErr(err)
	}
	s.writeJSON(w, r, http.StatusOK, api.LiveTransferIncomingPreview{Report: inReportOf(p.Report), SourceVersion: p.SourceVersion, Tables: inTablesOf(p.Tables)})
	return nil
}

func (s *Server) startIncomingTransfer(c *call, w http.ResponseWriter, r *http.Request) error {
	var body api.LiveTransferIncomingStart
	if err := s.decodeStrict(w, r, &body); err != nil {
		return err
	}
	req, err := inRequestOf(body)
	if err != nil {
		return err
	}
	svc, err := s.liveIn()
	if err != nil {
		return err
	}
	by, err := s.actor(r.Context(), c)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"databaseName": req.Database, "connectionId": req.ConnectionID, "tables": len(req.Tables), "acknowledge": req.Acknowledge})
	t, err := svc.Start(r.Context(), livetransfer.Actor{Name: by.Name, OID: by.OID}, req)
	if err != nil {
		return liveInErr(err)
	}
	c.addDetails(map[string]any{"transferId": t.ID, "databaseName": t.Database})
	s.writeJSON(w, r, http.StatusCreated, transferOf(t))
	return nil
}

func (s *Server) getIncomingTransferReport(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := transferID(r)
	if err != nil {
		return err
	}
	if s.deps.LiveIn == nil {
		return problem.New(problem.NotFound, "There is no such transfer.")
	}
	rep, err := s.deps.LiveIn.Report(r.Context(), id)
	if err != nil {
		return liveInErr(err)
	}
	s.writeJSON(w, r, http.StatusOK, api.LiveTransferIncomingReport{Summary: transferOf(rep.Summary), Report: inReportOf(rep.Report), Tables: inTablesOf(rep.Tables),
		LagBytes: rep.LagBytes, LagSeconds: rep.LagSeconds, RetainedBytes: rep.RetainedBytes, Level: rep.Level, Verification: rep.Verification, Differing: rep.Differing, At: rep.At})
	return nil
}

func (s *Server) cutoverIncomingTransfer(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := transferID(r)
	if err != nil {
		return err
	}
	var body api.LiveTransferIncomingCutover
	if err := s.decodeStrict(w, r, &body); err != nil {
		return err
	}
	switch body.Verification {
	case "":
		body.Verification = livetransfer.VerifyCounts
	case livetransfer.VerifyCounts, livetransfer.VerifyChecksums:
	default:
		return problem.Validation("The cutover is not valid.", problem.FieldError{Field: "/verification", Message: "must be counts or checksums; there is no way to skip the check", Code: "invalid_value"})
	}
	for i, a := range body.Acknowledge {
		if name, ok := strings.CutPrefix(a, "not_valid_constraints:"); !ok || name == "" {
			return problem.Validation("The cutover is not valid.", problem.FieldError{Field: "/acknowledge/" + itoa(i), Message: "must be not_valid_constraints:<name>", Code: "invalid_value"})
		}
	}
	if s.deps.LiveIn == nil {
		return problem.New(problem.NotFound, "There is no such transfer.")
	}
	c.addDetails(map[string]any{"transferId": id, "verification": body.Verification, "acknowledgeLedgerRestart": body.AcknowledgeLedgerRestart})
	t, err := s.deps.LiveIn.Cutover(r.Context(), id, livetransfer.InCutoverRequest{Confirm: body.Confirm, Verification: body.Verification, AcknowledgeLedgerRestart: body.AcknowledgeLedgerRestart, Acknowledge: body.Acknowledge})
	if err != nil {
		return liveInErr(err)
	}
	s.writeJSON(w, r, http.StatusOK, transferOf(t))
	return nil
}

// pauseLiveTransfer and resumeLiveTransfer stop and start again the copy or the stream of an incoming transfer.
func (s *Server) pauseLiveTransfer(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.pauseOrResume(c, w, r, true)
}

func (s *Server) resumeLiveTransfer(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.pauseOrResume(c, w, r, false)
}

func (s *Server) pauseOrResume(c *call, w http.ResponseWriter, r *http.Request, pause bool) error {
	id, err := transferID(r)
	if err != nil {
		return err
	}
	svc, err := s.liveIn()
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"transferId": id})
	var t livetransfer.Summary
	if pause {
		t, err = svc.Pause(r.Context(), id)
	} else {
		t, err = svc.Resume(r.Context(), id)
	}
	if err != nil {
		return liveInErr(err)
	}
	s.writeJSON(w, r, http.StatusOK, transferOf(t))
	return nil
}
