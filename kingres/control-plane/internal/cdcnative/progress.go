// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"encoding/json"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// ProgressLockSQL takes the advisory lock that orders the making and the dropping of kingres_mirror.progress in one database; it is released when the connection ends.
const ProgressLockSQL = `SELECT pg_catalog.pg_advisory_lock(pg_catalog.hashtextextended('kingres_mirror.progress', 0))`

// ProgressDDL is made in the target database by the task cdc.prepare (design section 14): the schema that only the service role may change, and the progress row table. A
// local table on the map group's primary (phase 24's choice, E9), so the row and the changes of a cluster transaction commit together.
//
// The first statement takes ProgressLockSQL, a lock of the session that the connection of the router holds until it is closed, so the statements of one prepare (the table and
// the row of its mirror) and the end of the last mirror of the database (its row, the check that the table is empty, the drop) never interleave: a drop that came between the
// table and the row would take the table away from the prepare.
var ProgressDDL = []string{
	ProgressLockSQL,
	`CREATE SCHEMA IF NOT EXISTS kingres_mirror`,
	`CREATE TABLE IF NOT EXISTS kingres_mirror.progress (
	mirror_id        bigint PRIMARY KEY,
	term             bigint NOT NULL,
	commit_seq       bigint NOT NULL DEFAULT 0,
	position         jsonb  NOT NULL,
	"order"          bytea  NOT NULL,
	restore_epoch    bigint NOT NULL DEFAULT 0,
	snapshot_cursors jsonb,
	updated_at       timestamptz NOT NULL DEFAULT now()
)`,
}

// MirrorStore is the progress row of a mirror (applier.ProgressStore, design E2). The fence reads the row FOR UPDATE; the last statement moves it only from the value
// that was read, for the applier's own term and for the restore epoch the applier started with: a row that a restore brought back to another epoch is not written by an
// applier that does not know it (design section 22).
type MirrorStore struct {
	MirrorID     int64
	RestoreEpoch int64
	// Log, when set, gives the snapshot cursors that go into the row with the group that commits up to a position (design section 7, the resume of a snapshot).
	Log *CursorLog
}

// positionJSON is the text of a position in the row: complete (a delta for a large position is not made: the positions of PostgreSQL are small).
type positionJSON struct {
	Kind  string   `json:"kind"`
	Order []byte   `json:"order"` // base64 by encoding/json
	Ties  []string `json:"ties,omitempty"`
	GTID  string   `json:"gtid,omitempty"`
	Token []byte   `json:"token,omitempty"`
}

// EncodePosition is the jsonb text of a position.
func EncodePosition(p cce.Position) string {
	b, _ := json.Marshal(positionJSON{Kind: string(p.Kind), Order: p.Order, Ties: p.Ties, GTID: p.GTID, Token: p.Token})
	return string(b)
}

// DecodePosition reads the text that EncodePosition made.
func DecodePosition(s string) (cce.Position, error) {
	var j positionJSON
	if err := json.Unmarshal([]byte(s), &j); err != nil {
		return cce.Position{}, fmt.Errorf("cdcnative: the position of the progress row is not readable: %w", err)
	}
	return cce.Position{Kind: cce.Kind(j.Kind), Order: j.Order, Ties: j.Ties, GTID: j.GTID, Token: j.Token}, nil
}

// InsertSQL is the statement that makes the progress row at the position where the stream starts (the slot's consistent point for PostgreSQL), as the service role.
func (s MirrorStore) InsertSQL(start cce.Position, term int64) (string, []any) {
	return `INSERT INTO kingres_mirror.progress (mirror_id, term, commit_seq, position, "order", restore_epoch) VALUES ($1, $2, 0, $3::jsonb, $4, $5)`,
		[]any{s.MirrorID, term, EncodePosition(start), start.Order, s.RestoreEpoch}
}

// FenceFirst implements applier.ProgressStore.
func (s MirrorStore) FenceFirst() (string, []any) {
	return `SELECT position::text, term, commit_seq, restore_epoch FROM kingres_mirror.progress WHERE mirror_id = $1 FOR UPDATE`, []any{s.MirrorID}
}

// ErrRestoreEpoch: the row belongs to another restore epoch than the applier's; the mirror must not go on until an administrator decides (design section 22).
type ErrRestoreEpoch struct{ Row, Mine int64 }

func (e *ErrRestoreEpoch) Error() string {
	return fmt.Sprintf("cdcnative: the progress row is of restore epoch %d, the applier of %d", e.Row, e.Mine)
}

// Read implements applier.ProgressStore.
func (s MirrorStore) Read(r applier.RowScanner) (applier.Progress, error) {
	var pos string
	var p applier.Progress
	var epoch int64
	if err := r.Scan(&pos, &p.Term, &p.Seq, &epoch); err != nil {
		return applier.Progress{}, err
	}
	if epoch != s.RestoreEpoch {
		return applier.Progress{}, &ErrRestoreEpoch{Row: epoch, Mine: s.RestoreEpoch}
	}
	var err error
	if p.Position, err = DecodePosition(pos); err != nil {
		return applier.Progress{}, err
	}
	return p, nil
}

// FenceLast implements applier.ProgressStore. The guard is inside the statement: the new order is NULL (a not-null violation, 23502, which aborts the cluster
// transaction on the server before the COMMIT that is queued behind it) unless the row still holds the order, the sequence, the epoch and the applier's own term.
func (s MirrorStore) FenceLast(prev, next applier.Progress) (string, []any) {
	if s.Log != nil {
		if c, ok := s.Log.At(next.Position.Order); ok {
			return `UPDATE kingres_mirror.progress SET "order" = CASE WHEN "order" = $3::bytea AND term = $4::bigint AND commit_seq = $5::bigint AND restore_epoch = $6::bigint THEN $1::bytea END, position = $2::jsonb, commit_seq = commit_seq + 1, snapshot_cursors = $8::jsonb, updated_at = now() WHERE mirror_id = $7::bigint`,
				[]any{next.Position.Order, EncodePosition(next.Position), prev.Position.Order, next.Term, prev.Seq, s.RestoreEpoch, s.MirrorID, string(c.JSON())}
		}
	}
	return `UPDATE kingres_mirror.progress SET "order" = CASE WHEN "order" = $3::bytea AND term = $4::bigint AND commit_seq = $5::bigint AND restore_epoch = $6::bigint THEN $1::bytea END, position = $2::jsonb, commit_seq = commit_seq + 1, updated_at = now() WHERE mirror_id = $7::bigint`,
		[]any{next.Position.Order, EncodePosition(next.Position), prev.Position.Order, next.Term, prev.Seq, s.RestoreEpoch, s.MirrorID}
}

// Advance implements applier.ProgressStore.
// For MySQL with GTID and for MariaDB the position of the row carries the executed set: the GTID of the last transaction (or the set a heartbeat carries) is added to it.
// The set of the row only grows; the order is the producer's counter (cdcrun.Debezium) that fences the row.
func (s MirrorStore) Advance(prev applier.Progress, last cce.Position) applier.Progress {
	if (last.Kind == cce.KindMySQL || last.Kind == cce.KindMariaDB) && last.GTID != "" {
		if merged, err := cce.GTIDUnion(last.Kind, prev.Position.GTID, last.GTID); err == nil {
			last.GTID = merged
		}
	} else if last.Kind == cce.KindMySQL || last.Kind == cce.KindMariaDB {
		last.GTID = prev.Position.GTID
	}
	return applier.Progress{Position: last, Term: prev.Term, Seq: prev.Seq + 1}
}

var _ applier.ProgressStore = MirrorStore{}
