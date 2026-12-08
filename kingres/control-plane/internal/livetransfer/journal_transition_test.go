// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type tagTx struct {
	pgx.Tx
	sql  *string
	rows int64
}

func (t tagTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	*t.sql = sql
	return pgconn.NewCommandTag("UPDATE " + string(rune('0'+t.rows))), nil
}

// A forward move never replaces an abandon, an end or a break; the moves to abandoning and to an end always go through (review N4).
func TestAForwardMoveIsConditionalAndAnAbandonIsNot(t *testing.T) {
	var sql string
	mk := func(rows int64) RecordsJournal {
		return RecordsJournal{TransferID: 5, Records: Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
			return f(tagTx{sql: &sql, rows: rows})
		}}}
	}
	for _, st := range []string{StatePreparing, StateCopying} {
		if err := mk(1).Transition(context.Background(), st, ""); err != nil || !strings.Contains(sql, "state NOT IN ('abandoning', 'abandoned', 'failed', 'finished', 'expired', 'broken')") {
			t.Errorf("%s: %v %s", st, err, sql)
		}
		if err := mk(0).Transition(context.Background(), st, ""); !errors.Is(err, ErrTransitionRefused) {
			t.Errorf("%s with no row moved: %v", st, err)
		}
	}
	for _, st := range []string{StateAbandoning, StateAbandoned, StateFinished, StateFailed} {
		if err := mk(0).Transition(context.Background(), st, ""); err != nil || strings.Contains(sql, "NOT IN") {
			t.Errorf("%s: %v %s", st, err, sql)
		}
	}
}
