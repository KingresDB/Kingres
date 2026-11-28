// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package ledgerwitness is the publisher side of the witnesses of the ledger (design phase8-multinode-ledger.md 3.3 and 5.1, ADR 0033, increment
// L-3): the witnesses the operator listed, the job that asks them for a cosignature of every new aggregate checkpoint, the store of the
// cosignatures, the alerts, and the operations of the REST contract that list and change them.
//
// What this package decides, and the library kingres/verifier/witness does not:
//
//   - Every write is a transaction that begins with the term guard of the scheduler (Store methods take the term), so a deposed leader writes
//     nothing and a follower never asks a witness (its scheduler holds no term, so no job runs).
//   - A cosignature is stored only after it verified under the key of the witness over the text of the checkpoint that was sent. What a
//     witness answers is data until then.
//   - The checkpoint in the log is never changed: the cosignatures are served as extra signature lines of the same text (internal/ledgerpub).
//   - A request is idempotent. The witness holds the size it last cosigned, the store holds the cosignatures, and a pass after a leader change
//     asks for what is missing; a repeated request gets the same answer or a cosignature of a later time of the same checkpoint.
//   - Requests go to the hosts that the settings of a witness name and to no other, and follow no redirect (the egress rule of the anchoring).
//
// This is not a consensus protocol. Each witness acts alone; the guarantee comes from the verifier's policy (k of n, quorums that intersect, the
// age of a cosignature). Witnesses run by the project are one trust domain with the log operator, and the console and the API say so.
package ledgerwitness

import (
	"context"
	"errors"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// Errors a caller tests with errors.Is.
var (
	// ErrNotFound: no such witness.
	ErrNotFound = errors.New("ledgerwitness: not found")
	// ErrExists: a witness with this name or this key exists.
	ErrExists = errors.New("ledgerwitness: a witness with this name or key exists")
	// ErrConflict: the row changed since it was read (its revision is not the one given).
	ErrConflict = errors.New("ledgerwitness: the row changed since it was read")
)

// Row is a row of kingres_cp.ledger_witness. It holds no secret.
type Row struct {
	ID            int64
	Name          string
	SubmissionURL string
	MonitorURL    *string
	VKey          string
	Operator      string
	Independent   bool
	Enabled       bool
	EnabledSince  *time.Time
	Revision      int64
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Settings are the settings of the policy (kingres_cp.ledger_cluster).
type Settings struct {
	Threshold        int
	MaxAgeSeconds    int
	MaxSkewSeconds   int
	AssumedColluding int
}

// DefaultSettings are the settings of a cluster that has not changed them.
func DefaultSettings() Settings { return Settings{MaxAgeSeconds: 86400, MaxSkewSeconds: 300} }

// State is what the leader knows of one witness for one log.
type State struct {
	WitnessID     int64
	LogID         int64
	CosignedSize  int64
	CosignedAt    int64 // POSIX seconds, from the cosignature
	LastAttemptAt *time.Time
	LastError     string
	Refused       bool
	Refusal       string
	// Evidence is "", "fork" or "rollback".
	Evidence string
}

// Cosignature is a stored, verified cosignature.
type Cosignature struct {
	WitnessID int64
	LogID     int64
	Size      int64
	Name      string // the cosigner name inside the key
	KeyID     uint32
	Time      int64
	Sig       []byte
	StoredAt  time.Time
}

// Store keeps witnesses, states and cosignatures. Every write names the term of the leader and begins with the term guard.
type Store interface {
	Witnesses(ctx context.Context) ([]Row, error)
	Witness(ctx context.Context, id int64) (Row, error)
	// Create inserts a witness (its ID and times are set by the store); ErrExists for a name or a key in use.
	Create(ctx context.Context, term scheduler.Term, r Row) (Row, error)
	// Update replaces name, urls, operator, independent and enabled of the row whose revision is expect and raises the revision (ErrConflict
	// otherwise, ErrExists for a name in use, ErrNotFound). The key never changes.
	Update(ctx context.Context, term scheduler.Term, r Row, expect int64) (Row, error)
	// Delete removes the witness with its states and its cosignatures.
	Delete(ctx context.Context, term scheduler.Term, id int64) error
	Settings(ctx context.Context) (Settings, error)
	SetSettings(ctx context.Context, term scheduler.Term, s Settings) error
	States(ctx context.Context) ([]State, error)
	// PutCosignature stores the cosignature (replacing one of the same witness, log and size when its time is newer) and the state, in one
	// transaction, when the witness still has the revision rev (ErrConflict otherwise, ErrNotFound for a deleted witness): a result of a call
	// made for an old configuration is never credited to the new one.
	PutCosignature(ctx context.Context, term scheduler.Term, c Cosignature, st State, rev int64) error
	// PutState stores the state of a failed or refused attempt under the same revision rule.
	PutState(ctx context.Context, term scheduler.Term, st State, rev int64) error
	// Cosignatures lists the stored cosignatures of a log at a size, ordered by cosigner name.
	Cosignatures(ctx context.Context, logID, size int64) ([]Cosignature, error)
}
