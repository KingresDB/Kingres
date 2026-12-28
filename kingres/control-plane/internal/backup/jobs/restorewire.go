// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
)

// The two internal calls of the restore of an instance (design 19): the fence (the marker and the mirror of the journal) and the steps that act on the instances of a
// group. Both are made by the leader inside a task run, carry its fence header, and can be repeated.
const (
	CallRestoreFence = "POST /backup/restore/fence"
	CallRestoreStep  = "POST /backup/restore/instance"

	PathRestoreFence = "/backup/restore/fence"
	PathRestoreStep  = "/backup/restore/instance"
)

// The operations of CallRestoreFence.
const (
	FencePut    = "put"
	FenceDelete = "delete"
	// FenceGet reads the journal that the server holds (the takeover of a restore asks every server which journal is the newest).
	FenceGet = "get"
)

// RestoreFenceRequest puts the marker (and, when given, the mirror of the journal) on a server, or removes them.
type RestoreFenceRequest struct {
	Op        string                `json:"op"`
	RestoreID int64                 `json:"restoreId"`
	Marker    *restorestate.Marker  `json:"marker,omitempty"`
	Journal   *restorestate.Journal `json:"journal,omitempty"`
	// KeepJournal leaves the journal when the marker is removed (the journal is removed with the end of the task, after its report was recorded).
	KeepJournal bool `json:"keepJournal,omitempty"`
}

// RestoreFenceReply is the answer.
type RestoreFenceReply struct {
	Server string `json:"server"`
	// Held is true when the server holds the marker after the call.
	Held bool `json:"held"`
	// Journal is the journal of the restore on the server (FenceGet), nil when it holds none.
	Journal *restorestate.Journal `json:"journal,omitempty"`
}

// RestoreTarget is where recovery ends, on the wire.
type RestoreTarget struct {
	Kind     string `json:"kind"`
	Value    string `json:"value,omitempty"`
	Timeline uint32 `json:"timeline,omitempty"`
}

// RestoreStepRequest is one step on a server (restoreinst.StepRequest on the wire).
type RestoreStepRequest struct {
	Step             string        `json:"step"`
	RestoreID        int64         `json:"restoreId"`
	Group            int           `json:"group"`
	Repo             RepoSpec      `json:"repo"`
	SystemIdentifier string        `json:"systemIdentifier"`
	Label            string        `json:"label,omitempty"`
	Target           RestoreTarget `json:"target"`
	WantLSN          string        `json:"wantLsn,omitempty"`
	NeedBytes        int64         `json:"needBytes,omitempty"`
	StandbysOnly     bool          `json:"standbysOnly,omitempty"`
	Start            bool          `json:"start,omitempty"`
	ExtraOptions     []string      `json:"extraOptions,omitempty"`
	// Adopt is what the step adopt makes the instance directory of a group from (a server that was reinstalled, design 14).
	Adopt *restoreinst.AdoptRequest `json:"adopt,omitempty"`
	// Hold keeps the clients out of the restored instance from the swap on (the restore of a cluster).
	Hold bool `json:"hold,omitempty"`
	// Network is the network rules in force when the restore began.
	Network *restorestate.NetworkSnapshot `json:"network,omitempty"`
}

// ErrNoRestorer is returned by a Worker that was made without the restore of instances.
var ErrNoRestorer = errors.New("this server cannot restore an instance")

// RestoreFence puts or removes the marker and the journal mirror on this server.
func (w *Worker) RestoreFence(_ context.Context, req RestoreFenceRequest) (RestoreFenceReply, error) {
	rep := RestoreFenceReply{Server: w.Self}
	switch req.Op {
	case FencePut:
		if req.Marker == nil {
			return rep, errors.New("a fence needs its marker")
		}
		// a restore that was rolled back here does not hold this server again
		if cur, ok, err := restorestate.ReadJournal(w.DataDir); err != nil {
			return rep, err
		} else if ok && cur.RestoreID == req.RestoreID && cur.RolledBack() {
			return rep, fmt.Errorf("%w (restore %d)", restoreinst.ErrRolledBack, req.RestoreID)
		}
		if req.Journal != nil {
			if err := restorestate.StoreMirror(w.DataDir, *req.Journal); err != nil && !errors.Is(err, restorestate.ErrOlderJournal) {
				return rep, err
			}
		}
		if err := restorestate.WriteMarker(w.DataDir, *req.Marker); err != nil {
			return rep, err
		}
		rep.Held = true
	case FenceDelete:
		if err := restorestate.RemoveMarker(w.DataDir, req.RestoreID); err != nil {
			return rep, err
		}
		// the restore has ended on this server: the state files of its restore commands go (nothing starts with them any more)
		if err := archive.RemoveRestoreStates(w.DataDir, req.RestoreID); err != nil {
			return rep, err
		}
		if !req.KeepJournal {
			if err := restorestate.RemoveJournal(w.DataDir, req.RestoreID); err != nil {
				return rep, err
			}
		}
		_, held, err := restorestate.ReadMarker(w.DataDir)
		rep.Held = held && err == nil
	case FenceGet:
		j, ok, err := restorestate.ReadJournal(w.DataDir)
		if err != nil {
			return rep, err
		}
		if ok && j.RestoreID == req.RestoreID {
			rep.Journal = &j
		}
		_, held, merr := restorestate.ReadMarker(w.DataDir)
		rep.Held = held && merr == nil
	default:
		return rep, errors.New("the fence operation is put, delete or get")
	}
	return rep, nil
}

// RestoreStep runs one step of the restore on this server.
func (w *Worker) RestoreStep(ctx context.Context, req RestoreStepRequest) (restoreinst.StepReply, error) {
	if w.Restore == nil {
		return restoreinst.StepReply{}, ErrNoRestorer
	}
	lin := engine.Lineage{Repository: w.repository(req.Repo), GroupID: req.Group, SystemIdentifier: req.SystemIdentifier}
	return w.Restore.Run(ctx, restoreinst.StepRequest{Step: req.Step, RestoreID: req.RestoreID, Group: req.Group, Lineage: lin, Label: req.Label,
		Target: engine.RecoveryTarget{Kind: req.Target.Kind, Value: req.Target.Value, Timeline: req.Target.Timeline}, WantLSN: req.WantLSN, NeedBytes: req.NeedBytes,
		StandbysOnly: req.StandbysOnly, Start: req.Start, ExtraOptions: req.ExtraOptions, Adopt: req.Adopt, Hold: req.Hold, Network: req.Network})
}

func (w *Worker) handleRestore(ctx context.Context, key string, body []byte) (any, error) {
	bad := &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: errBadBody.Error()}
	switch key {
	case CallRestoreFence:
		var req RestoreFenceRequest
		if err := strict(body, &req); err != nil {
			return nil, bad
		}
		out, err := w.RestoreFence(ctx, req)
		if errors.Is(err, restorestate.ErrOtherRestore) {
			return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "restore_in_progress", Message: err.Error()}
		}
		if errors.Is(err, restoreinst.ErrRolledBack) {
			return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "restore_rolled_back", Message: err.Error()}
		}
		return out, err
	default:
		var req RestoreStepRequest
		if err := strict(body, &req); err != nil {
			return nil, bad
		}
		out, err := w.RestoreStep(ctx, req)
		switch {
		case errors.Is(err, restoreinst.ErrNoInstance):
			return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "no_instance_here", Message: err.Error()}
		case errors.Is(err, restoreinst.ErrNoRoom):
			return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "scratch_no_room", Message: err.Error()}
		case errors.Is(err, restoreinst.ErrPromoted):
			return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "restore_promoted", Message: err.Error()}
		case errors.Is(err, native.ErrFirstWAL):
			return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "wal_missing", Message: err.Error()}
		case errors.Is(err, restoreinst.ErrRolledBack):
			return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "restore_rolled_back", Message: err.Error()}
		}
		return out, err
	}
}

// RestorePeers is what the restore task needs of the servers (Dispatcher implements it).
type RestorePeers interface {
	Fence(ctx context.Context, server string, req RestoreFenceRequest) (RestoreFenceReply, error)
	RestoreStep(ctx context.Context, server string, req RestoreStepRequest) (restoreinst.StepReply, error)
}

var _ RestorePeers = (*Dispatcher)(nil)

// Fence puts or removes the marker on a server.
func (d *Dispatcher) Fence(ctx context.Context, server string, req RestoreFenceRequest) (RestoreFenceReply, error) {
	if server == d.Self {
		return d.Worker.RestoreFence(ctx, req)
	}
	var out RestoreFenceReply
	if err := d.remote(server); err != nil {
		return out, err
	}
	err := d.Call(ctx, server, "POST", PathRestoreFence, req, &out)
	return out, err
}

// RestoreStep runs a step on a server.
func (d *Dispatcher) RestoreStep(ctx context.Context, server string, req RestoreStepRequest) (restoreinst.StepReply, error) {
	if server == d.Self {
		return d.Worker.RestoreStep(ctx, req)
	}
	var out restoreinst.StepReply
	if err := d.remote(server); err != nil {
		return out, err
	}
	err := d.Call(ctx, server, "POST", PathRestoreStep, req, &out)
	return out, err
}
