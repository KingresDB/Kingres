// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/clusterhooks"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
)

// The two internal calls of the restore of a cluster that act on one server (design 19): the sequences of the primary of a group that runs there, and the exit of its kingresd
// (step 10: the unit starts it again). Both carry the fence header of the task run; the exit is repeatable (a second one for a server that has not exited yet changes nothing).
const (
	CallRestoreSequences = "POST /backup/restore/sequences"
	CallRestoreExit      = "POST /backup/restore/exit"

	PathRestoreSequences = "/backup/restore/sequences"
	PathRestoreExit      = "/backup/restore/exit"
)

// The operations of CallRestoreSequences.
const (
	SequencesRead  = "read"
	SequencesRaise = "raise"
)

// SequenceHost reads and raises the sequences of the primary of a group that runs on this server (internal/backup/clusterhooks does the work on a connection).
type SequenceHost interface {
	Read(ctx context.Context, group int) ([]clusterhooks.Sequence, error)
	Raise(ctx context.Context, group int, to []clusterhooks.Sequence) error
}

// ErrNoSequenceHost is returned by a Worker that was made without a SequenceHost.
var ErrNoSequenceHost = errors.New("this server cannot read or raise the sequences of a restore")

// SequencesRequest is the body of CallRestoreSequences.
type SequencesRequest struct {
	Op        string                  `json:"op"`
	RestoreID int64                   `json:"restoreId,omitempty"`
	Group     int                     `json:"group"`
	Sequences []clusterhooks.Sequence `json:"sequences,omitempty"`
}

// SequencesReply is the answer of CallRestoreSequences.
type SequencesReply struct {
	Server    string                  `json:"server"`
	Sequences []clusterhooks.Sequence `json:"sequences,omitempty"`
}

// RestoreExitRequest is the body of CallRestoreExit.
type RestoreExitRequest struct {
	RestoreID int64 `json:"restoreId,omitempty"`
}

// RestoreExitReply is the answer of CallRestoreExit: the server will exit after it has answered.
type RestoreExitReply struct {
	Server string `json:"server"`
	Exits  bool   `json:"exits"`
}

func (w *Worker) handleRestoreCluster(ctx context.Context, key string, body []byte) (any, error) {
	bad := &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: errBadBody.Error()}
	switch key {
	case CallRestoreSequences:
		var req SequencesRequest
		if err := strict(body, &req); err != nil || req.Group < 0 {
			return nil, bad
		}
		if w.Sequences == nil {
			return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "sequences_unavailable", Message: ErrNoSequenceHost.Error()}
		}
		switch req.Op {
		case SequencesRead:
			rows, err := w.Sequences.Read(ctx, req.Group)
			if err != nil {
				return nil, err
			}
			return SequencesReply{Server: w.Self, Sequences: rows}, nil
		case SequencesRaise:
			if err := w.Sequences.Raise(ctx, req.Group, req.Sequences); err != nil {
				return nil, err
			}
			return SequencesReply{Server: w.Self}, nil
		}
		return nil, bad
	default:
		var req RestoreExitRequest
		if err := strict(body, &req); err != nil {
			return nil, bad
		}
		if w.Exit == nil {
			return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "exit_unavailable", Message: "this server cannot be asked to exit"}
		}
		w.Exit()
		return RestoreExitReply{Server: w.Self, Exits: true}, nil
	}
}

// ClusterPeers is what the hooks of a cluster restore need of the servers (Dispatcher implements it).
type ClusterPeers interface {
	ReadSequences(ctx context.Context, server string, group int) ([]clusterhooks.Sequence, error)
	RaiseSequences(ctx context.Context, server string, group int, to []clusterhooks.Sequence) error
	ExitManager(ctx context.Context, server string) error
}

var _ ClusterPeers = (*Dispatcher)(nil)

// ReadSequences reads the sequences of the primary of a group on a server.
func (d *Dispatcher) ReadSequences(ctx context.Context, server string, group int) ([]clusterhooks.Sequence, error) {
	if server == d.Self {
		if d.Worker == nil || d.Worker.Sequences == nil {
			return nil, ErrNoSequenceHost
		}
		return d.Worker.Sequences.Read(ctx, group)
	}
	if err := d.remote(server); err != nil {
		return nil, err
	}
	var out SequencesReply
	if err := d.Call(ctx, server, "POST", PathRestoreSequences, SequencesRequest{Op: SequencesRead, Group: group}, &out); err != nil {
		return nil, err
	}
	return out.Sequences, nil
}

// RaiseSequences raises the sequences of the primary of a group on a server.
func (d *Dispatcher) RaiseSequences(ctx context.Context, server string, group int, to []clusterhooks.Sequence) error {
	if server == d.Self {
		if d.Worker == nil || d.Worker.Sequences == nil {
			return ErrNoSequenceHost
		}
		return d.Worker.Sequences.Raise(ctx, group, to)
	}
	if err := d.remote(server); err != nil {
		return err
	}
	var out SequencesReply
	return d.Call(ctx, server, "POST", PathRestoreSequences, SequencesRequest{Op: SequencesRaise, Group: group, Sequences: to}, &out)
}

// ExitManager asks the kingresd of another server to exit (the unit starts it again). It is never used for this server: the executor exits itself, last.
func (d *Dispatcher) ExitManager(ctx context.Context, server string) error {
	if server == d.Self {
		return errors.New("this kingresd exits itself, last")
	}
	if err := d.remote(server); err != nil {
		return err
	}
	var out RestoreExitReply
	return d.Call(ctx, server, "POST", PathRestoreExit, RestoreExitRequest{}, &out)
}
