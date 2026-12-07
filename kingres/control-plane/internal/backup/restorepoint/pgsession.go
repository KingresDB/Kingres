// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restorepoint

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// PgSession is the Session over a connection to the map group primary, as the service role, in a database that holds the sharding extension. The connection must be a safe
// one (the extension's schema was checked with extguard before it was handed over, K29); every name below is qualified, so the search path of the session plays no part.
type PgSession struct{ C *pgx.Conn }

var _ Session = PgSession{}

// MapVersion implements Session.
func (s PgSession) MapVersion(ctx context.Context) (int64, error) {
	var v int64
	err := s.C.QueryRow(ctx, `SELECT version FROM kingres.map_version`).Scan(&v)
	return v, err
}

// Moves implements Session.
func (s PgSession) Moves(ctx context.Context) ([]Move, error) {
	rows, err := s.C.Query(ctx, `SELECT move_id, phase FROM kingres.bucket_move_status WHERE phase NOT IN ('done', 'failed', 'cancelled') ORDER BY move_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Move{}
	for rows.Next() {
		var m Move
		if err := rows.Scan(&m.ID, &m.Phase); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Create implements Session: the call runs in a transaction whose statement timeout is the budget and whose lock timeout is short, so that a timeout falls out of the
// call and the barrier, which falls with its session, is never left raised.
func (s PgSession) Create(ctx context.Context, name string, budget time.Duration) ([]Node, error) {
	ms := budget.Milliseconds()
	if ms < 1000 {
		ms = 1000
	}
	tx, err := s.C.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL statement_timeout = %d`, ms)); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT node_id, group_id, restore_lsn::text FROM kingres.create_restore_point($1)`, name)
	if err != nil {
		return nil, err
	}
	var out []Node
	for rows.Next() {
		var n Node
		if err := rows.Scan(&n.NodeID, &n.GroupID, &n.RestoreLSN); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

// Facts implements Session: one statement on the node, through the extension's own way of running a statement on a node.
func (s PgSession) Facts(ctx context.Context, nodeID int) (Facts, error) {
	const q = `SELECT (SELECT timeline_id FROM pg_catalog.pg_control_checkpoint())::pg_catalog.text || ',' || (SELECT count(*) FROM pg_catalog.pg_prepared_xacts)::pg_catalog.text`
	var out string
	if err := s.C.QueryRow(ctx, `SELECT kingres.internal_exec_scalar($1, $2, 10000)`, nodeID, q).Scan(&out); err != nil {
		return Facts{}, err
	}
	a, b, ok := strings.Cut(out, ",")
	tli, err1 := strconv.Atoi(a)
	prep, err2 := strconv.Atoi(b)
	if !ok || err1 != nil || err2 != nil {
		return Facts{}, fmt.Errorf("node %d answered %q to the question of its timeline and its prepared transactions", nodeID, out)
	}
	return Facts{Timeline: tli, Prepared: prep}, nil
}

// SwitchWAL implements Session.
func (s PgSession) SwitchWAL(ctx context.Context, nodeID int) error {
	var out string
	return s.C.QueryRow(ctx, `SELECT kingres.internal_exec_scalar($1, 'SELECT pg_catalog.pg_switch_wal()::pg_catalog.text', 30000)`, nodeID).Scan(&out)
}
