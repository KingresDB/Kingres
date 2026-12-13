// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The outgoing transfers over REST (contract 0.52.0). The handlers hold the shape of the requests and the mapping of the answers; the
// service behind them (Deps.LiveOut) owns the records and the keeper. Without a service this build lists nothing and cannot start a
// transfer, which is what 503 says.

func (s *Server) liveOutHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"listLiveTransfers":        s.listLiveTransfers,
		"getLiveTransfer":          s.getLiveTransfer,
		"startLiveTransfer":        s.startLiveTransfer,
		"abandonLiveTransfer":      s.abandonLiveTransfer,
		"rotateLiveTransferSecret": s.rotateLiveTransferSecret,
		"setLiveTransferSequences": s.setLiveTransferSequences,
	}
}

func transferID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("transferId"), 10, 64)
	if err != nil || id < 1 {
		return 0, problem.New(problem.NotFound, "There is no such transfer.")
	}
	return id, nil
}

func transferOf(t livetransfer.Summary) api.LiveTransfer {
	out := api.LiveTransfer{TransferID: t.ID, Direction: t.Direction, DatabaseName: t.Database, ConnectionID: t.Connection, State: t.State,
		StateDetail: t.Detail, CreatedBy: t.CreatedBy, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, ExpiresAt: t.ExpiresAt, SequencesSetAt: t.SequencesSetAt, SequencesResult: t.SequencesResult}
	if t.Mode != "" {
		m := t.Mode
		out.Mode = &m
	}
	return out
}

// liveOutErr maps what the service returns to the answer of the contract. Anything it does not know is passed on, and the server answers
// 500 without the text.
func liveOutErr(err error) error {
	var pf *livetransfer.PreflightError
	var refused *livetransfer.RefusedError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &pf):
		p := problem.New(problem.PreflightFailed, "The preflight has a blocker or an acknowledgement that was not given.")
		for _, it := range pf.Report.Items {
			if it.Severity == livetransfer.Blocker || (it.Severity == livetransfer.Acknowledge && !it.Given) {
				p.Errors = append(p.Errors, problem.FieldError{Field: it.Subject, Message: it.Detail, Code: it.ID})
			}
		}
		return p
	case errors.Is(err, livetransfer.ErrNotFound):
		return problem.New(problem.NotFound, "There is no such transfer.")
	case errors.Is(err, livetransfer.ErrEnded):
		return problem.New(problem.Conflict, "The transfer is already over.")
	case errors.Is(err, livetransfer.ErrActive):
		return problem.New(problem.TransferInProgress, "The database already has an active transfer.")
	case errors.Is(err, livetransfer.ErrStale):
		return problem.New(problem.PreflightStale, "The facts changed since the report was read.")
	case errors.Is(err, livetransfer.ErrNoConnection):
		return problem.Validation("The connection is not valid.", problem.FieldError{Field: "/connectionId", Message: "there is no such connection of purpose target", Code: "not_found"})
	case errors.As(err, &refused):
		return problem.New(problem.Conflict, "The operation could not be done now: "+refused.Reason+".")
	case errors.Is(err, livetransfer.ErrBusy):
		return problem.New(problem.Conflict, "A task of this transfer is running; ask again when it has ended (a prepare that cannot go on ends by itself).")
	case errors.Is(err, livetransfer.ErrNotRotatable):
		return problem.New(problem.Conflict, "The transfer is not copying or streaming, so its password is not rotated now.")
	case errors.Is(err, livetransfer.ErrSequencesNotNow):
		return problem.New(problem.Conflict, "The transfer is not copying or streaming, so its sequences are not set now.")
	case errors.Is(err, livetransfer.ErrOldRoleRemoved):
		return problem.New(problem.Conflict, "An older role of the transfer was still on a group and was removed; no new password was made. Ask again to rotate.")
	case errors.Is(err, livetransfer.ErrOldRoleStays):
		return problem.New(problem.Conflict, "The password was rotated; an older role could not be removed yet and is removed at the next pass or at the next call.")
	case errors.Is(err, livetransfer.ErrRotationStale):
		return problem.New(problem.Conflict, "The password was rotated by another call; read the transfer and ask again if you still want a new one.")
	case errors.Is(err, livetransfer.ErrTargetUnreachable):
		return problem.New(problem.TargetUnreachable, "The target does not answer; nothing was changed.")
	case errors.Is(err, livetransfer.ErrUnavailable):
		return problem.New(problem.ServiceUnavailable, "This server cannot run a live transfer.")
	}
	return err
}

func (s *Server) listLiveTransfers(c *call, w http.ResponseWriter, r *http.Request) error {
	out := api.LiveTransferList{Items: []api.LiveTransfer{}}
	if svc := s.deps.LiveOut; svc != nil {
		list, err := svc.List(r.Context())
		if err != nil {
			return liveOutErr(err)
		}
		for _, t := range list {
			out.Items = append(out.Items, transferOf(t))
		}
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getLiveTransfer(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := transferID(r)
	if err != nil {
		return err
	}
	if s.deps.LiveOut == nil {
		return problem.New(problem.NotFound, "There is no such transfer.")
	}
	t, err := s.deps.LiveOut.Get(r.Context(), id)
	if err != nil {
		return liveOutErr(err)
	}
	s.writeJSON(w, r, http.StatusOK, transferOf(t))
	return nil
}

func (s *Server) startLiveTransfer(c *call, w http.ResponseWriter, r *http.Request) error {
	var req api.LiveTransferStart
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	var errs []problem.FieldError
	if req.DatabaseName == "" || len(req.DatabaseName) > 63 {
		errs = append(errs, problem.FieldError{Field: "/databaseName", Message: "must be 1 to 63 bytes", Code: "out_of_range"})
	}
	switch req.Mode {
	case "push":
	case "pull":
		errs = append(errs, problem.FieldError{Field: "/mode", Message: "pull is not offered by this server", Code: "mode_not_available"})
	default:
		errs = append(errs, problem.FieldError{Field: "/mode", Message: "must be push", Code: "invalid_value"})
	}
	if req.ConnectionID < 1 {
		errs = append(errs, problem.FieldError{Field: "/connectionId", Message: "must be the id of a connection", Code: "required"})
	}
	if req.Acknowledge == nil {
		errs = append(errs, problem.FieldError{Field: "/acknowledge", Message: "is required; name every open acknowledgement", Code: "required"})
	}
	nets, addrErrs := instance.ParseTargetAddresses(req.TargetAddresses)
	for _, e := range addrErrs {
		errs = append(errs, problem.FieldError{Field: "/targetAddresses/" + strconv.Itoa(e.Index), Message: e.Message, Code: e.Code})
	}
	if len(errs) > 0 {
		return problem.Validation("The transfer is not valid.", errs...)
	}
	if s.deps.LiveOut == nil {
		return problem.New(problem.ServiceUnavailable, "This server cannot run a live transfer.")
	}
	by, err := s.actor(r.Context(), c)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"databaseName": req.DatabaseName, "mode": req.Mode, "connectionId": req.ConnectionID, "acknowledge": req.Acknowledge, "targetAddresses": nets})
	t, err := s.deps.LiveOut.Start(r.Context(), livetransfer.Actor{Name: by.Name, OID: by.OID}, livetransfer.StartRequest{Database: req.DatabaseName,
		ConnectionID: req.ConnectionID, AdoptTables: req.AdoptTables, TargetAddresses: nets, Acknowledge: req.Acknowledge, Digest: req.PreflightDigest})
	if err != nil {
		return liveOutErr(err)
	}
	c.addDetails(map[string]any{"transferId": t.ID, "databaseName": t.Database})
	s.writeJSON(w, r, http.StatusCreated, transferOf(t))
	return nil
}

func (s *Server) abandonLiveTransfer(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := transferID(r)
	if err != nil {
		return err
	}
	var req api.LiveTransferAbandon
	// The body is optional: an empty one means the defaults. A body that is there is strict.
	r.Body = http.MaxBytesReader(w, r.Body, s.deps.MaxBodyBytes)
	raw, rerr := io.ReadAll(r.Body)
	if rerr != nil {
		return problem.New(problem.BadRequest, "The request body could not be read.")
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if p := requireJSON(r); p != nil {
			return p
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return problem.New(problem.BadRequest, "The request body does not match the schema of the request.")
		}
	}
	if req.TargetGone && req.RemoveTargetTables {
		return problem.New(problem.Unprocessable, "removeTargetTables cannot be combined with targetGone: the target is not contacted, so no table of it can be removed.")
	}
	if s.deps.LiveOut == nil {
		return problem.New(problem.NotFound, "There is no such transfer.")
	}
	c.addDetails(map[string]any{"transferId": id, "removeTargetTables": req.RemoveTargetTables, "dropUntrackedSlots": req.DropUntrackedSlots, "targetGone": req.TargetGone})
	t, err := s.deps.LiveOut.Abandon(r.Context(), id, livetransfer.AbandonRequest{RemoveTargetTables: req.RemoveTargetTables, DropUntrackedSlots: req.DropUntrackedSlots, TargetGone: req.TargetGone})
	if err != nil {
		return liveOutErr(err)
	}
	s.writeJSON(w, r, http.StatusOK, transferOf(t))
	return nil
}

func (s *Server) rotateLiveTransferSecret(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := transferID(r)
	if err != nil {
		return err
	}
	if s.deps.LiveOut == nil {
		return problem.New(problem.NotFound, "There is no such transfer.")
	}
	c.addDetails(map[string]any{"transferId": id})
	t, err := s.deps.LiveOut.RotateSecret(r.Context(), id)
	if err != nil {
		return liveOutErr(err)
	}
	s.writeJSON(w, r, http.StatusOK, transferOf(t))
	return nil
}

func (s *Server) setLiveTransferSequences(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := transferID(r)
	if err != nil {
		return err
	}
	if s.deps.LiveOut == nil {
		return problem.New(problem.NotFound, "There is no such transfer.")
	}
	c.addDetails(map[string]any{"transferId": id})
	t, res, at, err := s.deps.LiveOut.SetSequences(r.Context(), id)
	if err != nil {
		return liveOutErr(err)
	}
	out := api.LiveTransferSequences{TransferID: t.ID, SetAt: at, OK: len(res.Failed()) == 0, Results: []api.LiveTransferSequenceResult{}}
	for _, x := range res.Results {
		out.Results = append(out.Results, api.LiveTransferSequenceResult{Name: x.Name, Outcome: x.Outcome, Value: x.Value, Detail: x.Detail})
	}
	c.addDetails(map[string]any{"ok": out.OK, "sequences": len(out.Results)})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}
