// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package applier

import (
	"errors"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// Progress is the committed state of an applier: where the last committed cluster transaction ended, the term of the leader that wrote it and the counter of
// committed cluster transactions (E2 of the cdc design: the counter rises by one at every commit).
type Progress struct {
	Position cce.Position
	Term     int64
	Seq      int64
}

// RowScanner is the row that the fence's read returns (pgx.Row).
type RowScanner interface{ Scan(dest ...any) error }

// ProgressStore is where an applier keeps its position. The fence is two statements of the same cluster transaction as the changes: FenceFirst reads the row with
// FOR UPDATE (it waits for an in-doubt two-phase transaction of an earlier applier; a plain read would be an MVCC read and see the old value), FenceLast moves the
// row only from the value that was read and only for the applier's own term. Zero rows from FenceLast aborts the transaction.
type ProgressStore interface {
	// FenceFirst is the first statement of every cluster transaction.
	FenceFirst() (sql string, args []any)
	// Read turns the row that FenceFirst returned into the progress.
	Read(r RowScanner) (Progress, error)
	// FenceLast is the last statement: the new progress, written only if the row still holds prev and the applier's term (next.Term). When the guard fails the
	// statement MUST raise an error on the server: the COMMIT is queued behind it in the same pipeline and the client sees the results only afterwards.
	FenceLast(prev, next Progress) (sql string, args []any)
	// Advance gives the progress after the transaction at position, which committed with the group (seq rises by one).
	Advance(prev Progress, last cce.Position) Progress
}

// ErrFenced is the reason a cluster transaction is aborted by the fence: a newer leader holds the transfer, or the transactions were applied already.
var ErrFenced = errors.New("applier: the applier is fenced")

// CheckFence applies the rule to what the fence read: the term of the row must not be newer than the applier's own. (A transaction that was applied already is
// not an error: it is dropped by Filter, which is what makes a replay after a crash harmless.)
func CheckFence(row Progress, myTerm int64) error {
	if row.Term > myTerm {
		return fmt.Errorf("%w: a newer leader (term %d) holds the transfer, this one is %d", ErrFenced, row.Term, myTerm)
	}
	return nil
}

// Filter drops the transactions that the progress covers (a replay after a crash that happened after the commit) and returns the rest in order, with the number
// that were dropped. The check is the kind's own (cce.Covered).
func Filter(p Progress, txns []*cce.Txn) (rest []*cce.Txn, skipped int, err error) {
	for _, t := range txns {
		if p.Position.Kind != "" {
			c, err := cce.Covered(p.Position, t.Position, t.ID)
			if err != nil {
				return nil, 0, err
			}
			if c {
				skipped++
				continue
			}
		}
		rest = append(rest, t)
	}
	return rest, skipped, nil
}

// PGTransferStore is the progress row of phase 24: schema kingres_transfer, one row per transfer, the position a pg_lsn, kind postgres. It is a plain local table on
// the map group's primary; the cluster transaction that writes it and the distributed tables is one two-phase transaction (ADR 0009).
//
//	CREATE TABLE kingres_transfer.progress (transfer_id bigint PRIMARY KEY, commit_lsn pg_lsn NOT NULL, term bigint NOT NULL, commit_seq bigint NOT NULL DEFAULT 0)
type PGTransferStore struct {
	TransferID int64
}

// FenceFirst implements ProgressStore.
func (s PGTransferStore) FenceFirst() (string, []any) {
	return "SELECT commit_lsn::text, term, commit_seq FROM kingres_transfer.progress WHERE transfer_id = $1 FOR UPDATE", []any{s.TransferID}
}

// Read implements ProgressStore.
func (s PGTransferStore) Read(r RowScanner) (Progress, error) {
	var lsn string
	var p Progress
	if err := r.Scan(&lsn, &p.Term, &p.Seq); err != nil {
		return Progress{}, err
	}
	v, err := parseLSN(lsn)
	if err != nil {
		return Progress{}, err
	}
	p.Position = cce.PostgresPosition(v)
	return p, nil
}

// FenceLast implements ProgressStore.
func (s PGTransferStore) FenceLast(prev, next Progress) (string, []any) {
	prevLSN, _ := cce.OrderLSN(prev.Position.Order)
	nextLSN, _ := cce.OrderLSN(next.Position.Order)
	// The guard is inside the statement: the new position is NULL (a not-null violation, 23502, which aborts the cluster transaction on the server, before the COMMIT
	// that is queued behind it in the same pipeline) unless the row still holds the position and sequence that were read and the applier's own term.
	return "UPDATE kingres_transfer.progress SET commit_lsn = CASE WHEN commit_lsn = $3::pg_lsn AND term = $4 AND commit_seq = $5 THEN $1::pg_lsn END, commit_seq = commit_seq + 1 WHERE transfer_id = $2",
		[]any{lsnText(nextLSN), s.TransferID, lsnText(prevLSN), next.Term, prev.Seq}
}

// Advance implements ProgressStore.
func (s PGTransferStore) Advance(prev Progress, last cce.Position) Progress {
	return Progress{Position: last, Term: prev.Term, Seq: prev.Seq + 1}
}

func lsnText(v uint64) string { return fmt.Sprintf("%X/%X", uint32(v>>32), uint32(v)) }

func parseLSN(s string) (uint64, error) {
	var hi, lo uint32
	if _, err := fmt.Sscanf(s, "%X/%X", &hi, &lo); err != nil {
		return 0, fmt.Errorf("applier: not an LSN: %q", s)
	}
	return uint64(hi)<<32 | uint64(lo), nil
}
