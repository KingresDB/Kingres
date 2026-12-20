// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"time"
)

// InService is what the REST operations of an incoming transfer need from the code that owns the records, the tasks and the keeper (design
// sections 8 to 11). The handlers know only this interface, so they are tested with a fake. List, Get and Abandon are the operations that both
// directions share (OutService): the record carries the direction and the abandon task branches on it.
type InService interface {
	// Preview connects to the source (read only), reads its facts and returns the report of section 13 and the proposal of the distribution
	// assistant. It records nothing and makes nothing on any server.
	Preview(ctx context.Context, req InStartRequest) (InPreview, error)
	// Start runs the preview again, refuses with *PreflightError when the report has a blocker or an open acknowledgement (ErrStale when the digest
	// that the person read is not the current one), writes the record and submits transfer.in.prepare.
	Start(ctx context.Context, by Actor, req InStartRequest) (Summary, error)
	// Report returns the report of the transfer as it is now: the tables with their path and reason, the progress and the level.
	Report(ctx context.Context, id int64) (InReport, error)
	// Cutover asks for the cutover: the confirmation is checked (ErrNotConfirmed), the transfer must be streaming (ErrNotStreaming), and the task
	// transfer.in.cutover is submitted.
	Cutover(ctx context.Context, id int64, req InCutoverRequest) (Summary, error)
	// Pause stops the stream (or the copy) of a copying or streaming transfer at the next pass of the keeper; the slot stays and its WAL cap still runs. Resume goes back.
	Pause(ctx context.Context, id int64) (Summary, error)
	Resume(ctx context.Context, id int64) (Summary, error)
}

// ConfirmWritersStopped is the text that the cutover of an incoming transfer must carry (rule R7); the console shows it and the person types it.
const ConfirmWritersStopped = "the writers of the source are stopped"

// The verification modes of the cutover. There is no "none" (section 11).
const (
	VerifyCounts    = "counts"
	VerifyChecksums = "checksums"
)

// The errors of the incoming service, besides those of OutService.
var (
	ErrNotConfirmed = errors.New("livetransfer: the confirmation text is not the one asked for")
	ErrNotStreaming = errors.New("livetransfer: the transfer is not streaming")
	ErrNoSource     = errors.New("livetransfer: no such source connection")
)

// InDistribution is the distribution the administrator chose for a table (section 11, the distribution assistant).
type InDistribution struct {
	Column       string `json:"column,omitempty"`
	ColocateWith string `json:"colocateWith,omitempty"`
	BucketCount  int    `json:"bucketCount,omitempty"`
}

// InTableChoice is the choice for one table of the source. Kind is local, reference or distributed; Excluded leaves the table out.
type InTableChoice struct {
	Schema       string          `json:"schema"`
	Name         string          `json:"name"`
	Kind         string          `json:"kind,omitempty"`
	Distribution *InDistribution `json:"distribution,omitempty"`
	Excluded     bool            `json:"excluded,omitempty"`
	// Ledger makes the table a ledger table at the finish: append_only or updatable. Its history starts there (ADR 0028); the request must acknowledge it.
	Ledger string `json:"ledger,omitempty"`
}

// The modes of a ledger table that a transfer may enable at its finish.
const (
	LedgerAppendOnly = "append_only"
	LedgerUpdatable  = "updatable"
)

// InStartRequest is the body of the preview and of the start of an incoming transfer after the handler has checked its shape.
type InStartRequest struct {
	Database     string // the final name of the new database
	ConnectionID int64  // a connection of purpose source
	// SourceDatabase overrides the database that the connection names (one connection may serve several).
	SourceDatabase string
	// Tables is empty for "every table of the selected schemas that the source has"; otherwise one choice per table (a table not listed is excluded).
	Tables      []InTableChoice
	Acknowledge []string
	// SourcePublication names a publication that the source's administrator made (section 11); empty: the transfer makes its own.
	SourcePublication string
	Digest            string // the digest of the report that the person read; empty when none was
}

// InTableReport is one table in the preview and in the report of a transfer.
type InTableReport struct {
	Schema    string `json:"schema"`
	Name      string `json:"name"`
	Kind      string `json:"kind"` // local, reference, distributed
	SizeBytes int64  `json:"sizeBytes"`
	HasKey    bool   `json:"hasKey"`
	// KeyColumns are the columns of the key (the primary key, or the index of the replica identity), in order; empty without a key. A distribution column must be one of them.
	KeyColumns []string `json:"keyColumns,omitempty"`
	// Proposal is the kind and distribution that the assistant proposes; the choice of the request is applied when it is given.
	Proposal *InTableChoice `json:"proposal,omitempty"`
	// Path is how the applier writes the table: net or rowwise (the complete row-moving path; section 24); empty before the target table is made.
	Path string `json:"path,omitempty"`
	// PathReason is the reason ChoosePath gave for the path (referenced_by_foreign_key, user_triggers, ledger_table, ...).
	PathReason string `json:"pathReason,omitempty"`
	State      string `json:"state,omitempty"` // pending, copying, copied, excluded, failed
	RowsCopied int64  `json:"rowsCopied,omitempty"`
	// RowsApplied counts the rows of the stream applied after the copy.
	RowsApplied int64  `json:"rowsApplied,omitempty"`
	LastCode    string `json:"lastCode,omitempty"`
}

// InPreview is what Preview returns: the report and the tables with the proposed distribution.
type InPreview struct {
	Report        Report          `json:"report"`
	SourceVersion int             `json:"sourceVersion"`
	Tables        []InTableReport `json:"tables"`
}

// InReport is the report of a running or ended incoming transfer.
type InReport struct {
	Summary Summary         `json:"summary"`
	Report  Report          `json:"report"`
	Tables  []InTableReport `json:"tables"`
	// LagBytes is the distance between the WAL end of the source that the receiver has seen and the position of the last committed cluster transaction;
	// LagSeconds is the age of the oldest transaction that was received and not applied. Both are nil while the stream does not run.
	LagBytes   *int64 `json:"lagBytes,omitempty"`
	LagSeconds *int64 `json:"lagSeconds,omitempty"`
	// RetainedBytes is the WAL the source keeps for the main slot.
	RetainedBytes *int64 `json:"retainedBytes,omitempty"`
	// Level is true when the last cutover reached the level (section 11); Verification is the mode and the tables that differed.
	Level        bool      `json:"level"`
	Verification string    `json:"verification,omitempty"`
	Differing    []string  `json:"differing,omitempty"`
	At           time.Time `json:"at"`
}

// InCutoverRequest is the body of the cutover of an incoming transfer.
type InCutoverRequest struct {
	Confirm      string
	Verification string // counts (default) or checksums
	// AcknowledgeLedgerRestart is given when the request enabled ledger tables: their history starts at the finish (phase 14c).
	AcknowledgeLedgerRestart bool
	// Acknowledge lists not_valid_constraints:<name> for each foreign key that may stay NOT VALID because the copied rows violate it (design section 13).
	Acknowledge []string
}
