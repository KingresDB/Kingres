// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
)

// Keys of the internal calls this package answers (see internal-api.md).
const (
	CallPlan    = "POST /standby/plan"
	CallCreate  = "POST /standby/create"
	CallRemove  = "POST /standby/remove"
	CallRebuild = "POST /standby/rebuild"
	CallStatus  = "GET /standby/status"
)

// Calls lists the keys, for registration.
var Calls = []string{CallPlan, CallCreate, CallRemove, CallRebuild, CallStatus, CallRepoint, CallMoveSync}

// HandleCall answers one internal call with the raw JSON body. The caller (the
// leader) was authorized by the internal API; the same function serves the leader's
// calls to itself.
func (a *Agent) HandleCall(ctx context.Context, key string, body []byte) (res any, err error) {
	defer func() {
		if err != nil {
			a.Log.Warn("standby: a call failed", "call", key, "error", err)
		}
	}()
	bad := func(err error) error {
		return &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: err.Error()}
	}
	switch key {
	case CallPlan:
		var r PlanRequest
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, bad(errors.New("the body is not a standby plan"))
		}
		if err := a.Plan(ctx, r); err != nil {
			return nil, bad(err)
		}
		return struct{}{}, nil
	case CallCreate:
		var r CreateRequest
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, bad(errors.New("the body is not a create request"))
		}
		res, err := a.Create(ctx, r.Entry)
		return res, mapErr(err)
	case CallRemove:
		var r RemoveRequest
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, bad(errors.New("the body is not a remove request"))
		}
		return struct{}{}, mapErr(a.Remove(ctx, r.Entry))
	case CallRebuild:
		var r RebuildRequest
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, bad(errors.New("the body is not a rebuild request"))
		}
		res, err := a.rebuildWith(ctx, r.Entry, r.Diverged, r.Term, r.SwitchoverProved)
		return res, mapErr(err)
	case CallStatus:
		return a.Status(ctx), nil
	case CallRepoint:
		return a.handleRepoint(ctx, body)
	case CallFreeze, CallUnfreeze, CallStandbysGone:
		return a.handleFreezeCall(ctx, key, body)
	case CallMoveSync:
		return a.handleMoveSync(ctx, body)
	}
	return nil, &internalapi.CallError{Status: http.StatusNotFound, Code: "not_found", Message: "No such call."}
}

// mapErr turns an error of an operation into the answer of the call: the text of
// an error is never relayed (it may name paths); the log of the receiving server
// has it.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, instance.ErrWalMoveInProgress):
		return &internalapi.CallError{Status: http.StatusConflict, Code: "wal_move_in_progress", Message: "The primary of the group is moving its WAL; the standby is made when the move has ended."}
	case errors.Is(err, ErrOldPrimaryRunning):
		return &internalapi.CallError{Status: http.StatusConflict, Code: "old_primary_running", Message: "The old primary of the group runs on this server; it has to be stopped first."}
	case errors.Is(err, ErrFormerPrimaryHere):
		return &internalapi.CallError{Status: http.StatusConflict, Code: "former_primary_here", Message: "This server still holds the former primary of the group; that instance is turned into the standby."}
	case errors.Is(err, ErrNotFormerPrimary):
		return &internalapi.CallError{Status: http.StatusConflict, Code: "not_former_primary", Message: "The instance is a primary that is not proved to be the former primary of the group, so it is not rebuilt."}
	case errors.Is(err, ErrNotProvedStandby):
		return &internalapi.CallError{Status: http.StatusConflict, Code: "not_a_standby", Message: "The instance is not proved to be a standby, so it is neither deleted nor rebuilt."}
	case errors.Is(err, ErrConnectionRejected):
		// The refusal is named in the message (group, primary, reason, advice): it holds no path, and without it the
		// leader can only say "The call failed." (issue 113).
		return &internalapi.CallError{Status: http.StatusConflict, Code: codeConnectionRejected, Message: strings.TrimSuffix(err.Error(), ": "+ErrConnectionRejected.Error())}
	case errors.Is(err, ErrConflict):
		return &internalapi.CallError{Status: http.StatusConflict, Code: "conflict", Message: "This server already runs another standby of the group."}
	default:
		return err
	}
}
