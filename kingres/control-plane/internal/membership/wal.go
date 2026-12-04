// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// WalServer is the server side of the internal calls of the WAL root (phase 20, design section 8): the checks of the root on this machine and the phases
// of the move of the WAL of one of its instances.
type WalServer interface {
	WalCheck(ctx context.Context, req wire.WalCheckRequest) wire.WalCheckResponse
	WalPrepare(ctx context.Context, req wire.WalPrepareRequest) (wire.WalPrepareResponse, error)
	WalMove(ctx context.Context, req wire.WalMoveRequest) (wire.WalMoveResponse, error)
}

// handleWalCall answers POST /wal/check, /wal/prepare, /wal/move and /wal/state (all leader-only, see internalapi.Calls). The first three that change
// files need the fence header of a task run; /wal/state reads only (the phases inspect and status) and is made by the reads of the console and of the
// alerts, which are no task.
func (r *Receiver) handleWalCall(ctx context.Context, key string, body []byte) (any, bool, error) {
	switch key {
	case "POST /wal/check", "POST /wal/prepare", "POST /wal/move", "POST /wal/state":
	default:
		return nil, false, nil
	}
	w := r.M.Wal
	if w == nil {
		return nil, true, &internalapi.CallError{Status: http.StatusNotImplemented, Code: "not_available", Message: "this server has no WAL root"}
	}
	switch key {
	case "POST /wal/check":
		req, err := decode[wire.WalCheckRequest](body)
		if err != nil {
			return nil, true, err
		}
		return w.WalCheck(ctx, req), true, nil
	case "POST /wal/prepare":
		req, err := decode[wire.WalPrepareRequest](body)
		if err != nil {
			return nil, true, err
		}
		out, err := w.WalPrepare(ctx, req)
		if err != nil {
			return nil, true, &internalapi.CallError{Status: http.StatusUnprocessableEntity, Code: "wal_prepare_failed", Message: err.Error()}
		}
		return out, true, nil
	default:
		req, err := decode[wire.WalMoveRequest](body)
		if err != nil {
			return nil, true, err
		}
		if key == "POST /wal/state" && req.Phase != wire.WalMoveInspect && req.Phase != wire.WalMoveStatus {
			return nil, true, &internalapi.CallError{Status: http.StatusBadRequest, Code: "invalid_phase", Message: "POST /wal/state answers the phases inspect and status only"}
		}
		out, err := w.WalMove(ctx, req)
		if err != nil {
			code := "wal_move_failed"
			if c, ok := err.(interface{ Code() string }); ok {
				code = c.Code()
			}
			return nil, true, &internalapi.CallError{Status: http.StatusConflict, Code: code, Message: err.Error()}
		}
		return out, true, nil
	}
}

// WalCheck asks a server to check its WAL root.
func (m *Manager) WalCheck(ctx context.Context, server string, req wire.WalCheckRequest) (wire.WalCheckResponse, error) {
	var out wire.WalCheckResponse
	err := m.do(ctx, server, "POST", "/wal/check", req, &out)
	return out, err
}

// WalPrepare asks a server to prepare its WAL root (the checks again, and the root marker).
func (m *Manager) WalPrepare(ctx context.Context, server string, req wire.WalPrepareRequest) (wire.WalPrepareResponse, error) {
	var out wire.WalPrepareResponse
	err := m.do(ctx, server, "POST", "/wal/prepare", req, &out)
	return out, err
}

// WalState asks a server for the state of the WAL of one of its instances (the phases inspect and status, no file changes): the call of a read that is no
// run of a task, so it carries no fence header.
func (m *Manager) WalState(ctx context.Context, server string, req wire.WalMoveRequest) (wire.WalMoveResponse, error) {
	var out wire.WalMoveResponse
	err := m.do(ctx, server, "POST", "/wal/state", req, &out)
	return out, err
}

// WalMove asks a server for a phase of the move of the WAL of one of its instances.
func (m *Manager) WalMove(ctx context.Context, server string, req wire.WalMoveRequest) (wire.WalMoveResponse, error) {
	var out wire.WalMoveResponse
	err := m.do(ctx, server, "POST", "/wal/move", req, &out)
	return out, err
}
