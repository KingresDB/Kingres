// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup/local"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// A Querier that answers the three statements of the give-way reads from a script.
type reasonQ struct {
	inRecovery bool
	delay      int64
	replayErr  error
	catalog    bool
	moves      bool
	ops        bool
	err        map[string]error
	asked      []string
}

type row struct {
	vals []any
	err  error
}

func (r row) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i, v := range r.vals {
		switch d := dest[i].(type) {
		case *bool:
			*d = v.(bool)
		case *int64:
			*d = v.(int64)
		}
	}
	return nil
}

func (q *reasonQ) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	q.asked = append(q.asked, sql)
	switch {
	case contains(sql, "pg_last_wal_receive_lsn"):
		return row{vals: []any{q.inRecovery, q.delay}, err: q.replayErr}
	case contains(sql, "to_regclass"):
		return row{vals: []any{q.catalog}, err: q.err["catalog"]}
	case contains(sql, "kingres.bucket_move"):
		return row{vals: []any{q.moves}, err: q.err["moves"]}
	case contains(sql, "kingres.table_operation"):
		return row{vals: []any{q.ops}, err: q.err["ops"]}
	}
	return row{err: errors.New("unexpected " + sql)}
}
func (q *reasonQ) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("no")
}
func (q *reasonQ) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("no")
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// Rule 6 on the server: the replay of a standby, a bucket move and an online table operation each make the slice give way before its first chunk; a
// state that cannot be read does the same (fail closed); the catalog is read only where it exists, and the replay only when asked.
func TestServerReasons(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		q    reasonQ
		max  int
		want string
	}{
		{"nothing", reasonQ{catalog: true}, 200, ""},
		{"no catalog", reasonQ{catalog: false, moves: true, ops: true}, 200, ""},
		{"a bucket move", reasonQ{catalog: true, moves: true}, 200, local.StopBucketMove},
		{"a table operation", reasonQ{catalog: true, ops: true}, 200, local.StopTableOp},
		{"the move first", reasonQ{catalog: true, moves: true, ops: true}, 200, local.StopBucketMove},
		{"a standby behind", reasonQ{inRecovery: true, delay: 900, catalog: true}, 200, local.StopReplayBehind + ":900"},
		{"a standby in step", reasonQ{inRecovery: true, delay: 100, catalog: true}, 200, ""},
		{"a primary is never behind", reasonQ{inRecovery: false, delay: 900, catalog: true}, 200, ""},
		{"the replay is not read", reasonQ{inRecovery: true, delay: 900, catalog: true}, 0, ""},
		{"the replay cannot be read", reasonQ{replayErr: errors.New("x"), catalog: true}, 200, local.StopStateUnknown},
		{"the catalog cannot be read", reasonQ{err: map[string]error{"catalog": errors.New("x")}}, 200, local.StopStateUnknown},
		{"the moves cannot be read", reasonQ{catalog: true, err: map[string]error{"moves": errors.New("x")}}, 200, local.StopStateUnknown},
		{"the operations cannot be read", reasonQ{catalog: true, err: map[string]error{"ops": errors.New("x")}}, 200, local.StopStateUnknown},
	}
	for _, c := range cases {
		q := c.q
		if got := local.ServerReasons(ctx, &q, c.max); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	q := reasonQ{catalog: true}
	local.ServerReasons(ctx, &q, 0)
	for _, s := range q.asked {
		if contains(s, "pg_last_wal") {
			t.Error("the replay was read although the limit is 0")
		}
	}
}

// Through the server: a catalog of kingres_shard with an unfinished bucket move makes the slice give way before its first chunk (the cursor it was
// given comes back and nothing was read); once the move is finished the same slice warms.
func TestASliceGivesWayForAnUnfinishedMove(t *testing.T) {
	s, c, _ := newServer(t)
	ctx := context.Background()
	for _, q := range []string{`CREATE SCHEMA kingres`,
		`CREATE TABLE kingres.bucket_move (move_id bigint, phase text NOT NULL, finished_at timestamptz)`,
		`CREATE TABLE kingres.table_operation (op_id bigint, phase text NOT NULL, finished_at timestamptz)`,
		`INSERT INTO kingres.bucket_move VALUES (1, 'copying', NULL), (2, 'done', now()), (3, 'failed', now())`} {
		exec(t, c, q)
	}
	req := wire.WarmSliceRequest{Token: "t", InstanceID: 1, Port: 5432, DeadlineMillis: 5000, Databases: refsN(1),
		Cursor: &wire.WarmCursor{PolicyID: 7, PlanSignature: "x", Ordinal: 0, Block: 3},
		Limits: wire.WarmLimits{ChunkBlocks: 8, ChunkTargetMillis: 100000, StatementTimeoutMs: 5000, LockTimeoutMs: 500, MaxReplayDelayMillis: 200}}
	r := s.Slice(ctx, req)
	if r.Outcome != "gaveWay" || r.Stop != local.StopBucketMove || r.Chunks != 0 || r.Cursor.Block != 3 || r.Cursor.PolicyID != 7 {
		t.Fatalf("with a move: %+v", r)
	}
	exec(t, c, `UPDATE kingres.bucket_move SET phase = 'done', finished_at = now()`)
	exec(t, c, `INSERT INTO kingres.table_operation VALUES (1, 'shadow', NULL)`)
	if r = s.Slice(ctx, req); r.Stop != local.StopTableOp || r.Chunks != 0 {
		t.Fatalf("with an operation: %+v", r)
	}
	exec(t, c, `UPDATE kingres.table_operation SET phase = 'cancelled', finished_at = now()`)
	req.Cursor = nil
	if r = s.Slice(ctx, req); r.Stop != "" || r.Outcome != "done" || r.Chunks == 0 {
		t.Fatalf("with every move finished: %+v", r)
	}
}
