// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdckeeper"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
)

// SlotState is what the source says of the mirror's slot (design section 11: for PostgreSQL the slot holds the log, so the slot is the retention).
type SlotState struct {
	Exists bool
	Active bool
	// WALStatus is reserved, extended, unreserved or lost ("" before PostgreSQL 13, which this feature does not support).
	WALStatus string
	// RestartLSN is the oldest WAL the slot holds; ConfirmedFlush is what the mirror acknowledged; Current is the source's WAL position now.
	RestartLSN, ConfirmedFlush, Current uint64
	InRecovery                          bool
}

// SlotQuery is the one statement of the observer. It reads three catalog views and writes nothing.
const SlotQuery = `SELECT s.active, coalesce(s.wal_status, ''), coalesce(s.restart_lsn::text, '0/0'), coalesce(s.confirmed_flush_lsn::text, '0/0'),
 CASE WHEN pg_is_in_recovery() THEN pg_last_wal_receive_lsn()::text ELSE pg_current_wal_lsn()::text END, pg_is_in_recovery()
FROM pg_replication_slots s WHERE s.slot_name = $1`

// ReadSlot reads the state of the slot of a mirror on a read-only session of the source. A slot that is not there is Exists false (a source failover or a drop: the
// loud stop, position_lost).
func ReadSlot(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, mirrorID int64) (SlotState, error) {
	var s SlotState
	var restart, flush, cur string
	err := q.QueryRow(ctx, SlotQuery, SlotName(mirrorID)).Scan(&s.Active, &s.WALStatus, &restart, &flush, &cur, &s.InRecovery)
	if errors.Is(err, pgx.ErrNoRows) {
		return SlotState{}, nil
	}
	if err != nil {
		return SlotState{}, err
	}
	s.Exists = true
	for _, p := range []struct {
		text string
		to   *uint64
	}{{restart, &s.RestartLSN}, {flush, &s.ConfirmedFlush}, {cur, &s.Current}} {
		l, err := pgoutput.ParseLSN(p.text)
		if err != nil {
			return SlotState{}, fmt.Errorf("cdcnative: not an LSN: %q", p.text)
		}
		*p.to = uint64(l)
	}
	return s, nil
}

// Observe turns the state of a slot into what the keeper publishes. maxRetained is cdc.maxRetainedWalBytes. Lag in bytes is what the source wrote after the last
// acknowledged position; retained is what the slot holds back. headroom is negative here: the time-based headroom needs the commit time of the position and the
// retention of the source, which a PostgreSQL slot does not have (the slot holds the WAL, so the cap is the protection, section 9).
func Observe(s SlotState, maxRetained int64, connectionHint bool) (cdckeeper.Observation, int64) {
	o := cdckeeper.Observation{SlotRetainedBytes: -1, MaxRetainedBytes: maxRetained, HeadroomPercent: -1, ConnectionHint: connectionHint}
	var lag int64 = -1
	if !s.Exists {
		return o, lag
	}
	if s.Current >= s.RestartLSN {
		o.SlotRetainedBytes = int64(s.Current - s.RestartLSN)
	}
	if s.Current >= s.ConfirmedFlush {
		lag = int64(s.Current - s.ConfirmedFlush)
	}
	if s.WALStatus == "lost" {
		o.SlotRetainedBytes = maxRetained // the slot is invalidated: the cap is exceeded for every purpose
	}
	return o, lag
}

// Lost says whether the slot is gone or invalidated: the mirror's position is lost (state broken, code position_lost, nothing resumes by itself, C9).
func (s SlotState) Lost() bool { return !s.Exists || s.WALStatus == "lost" }

// LSNText formats an LSN.
func LSNText(v uint64) string { return pgoutput.LSN(v).String() }
