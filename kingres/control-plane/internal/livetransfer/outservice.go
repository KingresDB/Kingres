// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"time"
)

// OutService is what the REST operations of an outgoing transfer need from the code that owns the records and the keeper. The handlers
// know only this interface, so they are tested with a fake; the implementation over the system database and the tasks follows the pure
// parts of this package.

// Actor is the role that asked.
type Actor struct {
	Name string
	OID  int64
}

// Summary is a transfer as the REST operations show it. It holds no secret and no text of another server.
type Summary struct {
	ID         int64
	Direction  string // out or in
	Mode       string // push, pull or empty
	Database   string
	Connection *int64
	State      string
	Detail     *string
	CreatedBy  string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	ExpiresAt  *time.Time
	// SequencesSetAt and SequencesResult are the time and the result ("ok" or the first failure) of the last setting of the sequences of the target (review F4).
	SequencesSetAt  *time.Time
	SequencesResult *string
}

// StartRequest is the body of startLiveTransfer after the handler has checked its shape.
type StartRequest struct {
	Database     string
	ConnectionID int64
	AdoptTables  []string
	// TargetAddresses are the canonical networks that the target connects from (instance.ParseTargetAddresses); none: the role is admitted from every address that the rules of the administrator admit.
	TargetAddresses []string
	Acknowledge     []string
	Digest          string // the digest of the report that the person read; empty when none was
}

// AbandonRequest is the body of abandonLiveTransfer.
type AbandonRequest struct {
	RemoveTargetTables bool
	DropUntrackedSlots []string
	// TargetGone: the administrator says the target will never answer again; the abandon does not touch it and ends with the objects left on it listed (review F7).
	TargetGone bool
}

// The errors that the handlers map to answers. Anything else is an internal error.
var (
	ErrNotFound     = errors.New("livetransfer: no such transfer")
	ErrEnded        = errors.New("livetransfer: the transfer is over")
	ErrActive       = errors.New("livetransfer: the database has an active transfer")
	ErrStale        = errors.New("livetransfer: the preflight is out of date")
	ErrUnavailable  = errors.New("livetransfer: this build cannot run a transfer")
	ErrNoConnection = errors.New("livetransfer: no such target connection")
)

// PreflightError is returned by Start when the report has a blocker or an open acknowledgement.
type PreflightError struct{ Report Report }

func (e *PreflightError) Error() string { return "livetransfer: the preflight does not allow a start" }

// OutService is the service of the outgoing transfers.
type OutService interface {
	List(ctx context.Context) ([]Summary, error)
	Get(ctx context.Context, id int64) (Summary, error)
	// Start runs the preflight and records the transfer when it passes (PreflightError otherwise).
	Start(ctx context.Context, by Actor, req StartRequest) (Summary, error)
	// Abandon moves the transfer to the state abandoning; the keeper removes what it made.
	Abandon(ctx context.Context, id int64, req AbandonRequest) (Summary, error)
	// RotateSecret moves the transfer to the next generation of its replication role and password (ErrNotRotatable, ErrTargetUnreachable).
	RotateSecret(ctx context.Context, id int64) (Summary, error)
	// SetSequences sets the sequences of the target now and returns the result per sequence (review F4; ErrSequencesNotNow, ErrTargetUnreachable). A sequence that fails is in the
	// result and is not an error of the call; an error means that nothing could be read or set.
	SetSequences(ctx context.Context, id int64) (Summary, SyncResult, time.Time, error)
}

// ErrBusy is the error of an operation that needs the one task of a transfer while another task of it runs (an abandon during a prepare, for instance).
var ErrBusy = errors.New("livetransfer: a task of the transfer is running")

// RefusedError is an operation that could not be done now for a reason that is a code or a short sentence of this cluster (never a text of another server): it
// answers 409 with the reason.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return "livetransfer: refused: " + e.Reason }
