// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// Review rev25mir H4: a failure that every restart repeats must end in the state of the design with its code, not in a loop of restarts.
func TestClassifyDeterministicFailures(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		state cdcmirror.State
		code  string
		ok    bool
	}{
		{"position lost of a runner", fmt.Errorf("run: %w", &cdcframe.Error{Code: "position_lost", Message: "the binlog file is gone"}), cdcmirror.Broken, "position_lost", true},
		{"txn incomplete", &cdcframe.Error{Code: "txn_incomplete", Message: "x"}, cdcmirror.Broken, "txn_incomplete", true},
		{"unrepresentable", &cdcframe.Error{Code: "unrepresentable_value", Message: "U+0000"}, cdcmirror.Paused, "unrepresentable_value", true},
		{"row too large", &cdcframe.Error{Code: "row_too_large", Message: "t.c"}, cdcmirror.Paused, "row_too_large", true},
		{"engine failure is retried", &cdcframe.Error{Code: "engine_failed", Message: "x"}, "", "", false},
		{"a DDL the history cannot replay", &cdcframe.Error{Code: "engine_failed", Message: "io.debezium.text.ParsingException: Trying to change column qty in shop.t table, which does not exist"}, cdcmirror.Paused, "schema_history_failed", true},
		{"unique violation", fmt.Errorf("applier: a group of 3 transactions failed: %w", &pgconn.PgError{Code: "23505", Message: "duplicate key"}), cdcmirror.Paused, CodeTargetData, true},
		{"bad value", &pgconn.PgError{Code: "22P02", Message: "invalid input syntax"}, cdcmirror.Paused, CodeTargetData, true},
		{"foreign key", &pgconn.PgError{Code: "23503"}, cdcmirror.Paused, CodeTargetData, true},
		{"missing column", &pgconn.PgError{Code: "42703"}, cdcmirror.Paused, CodeTargetStructure, true},
		{"fence guard is not a bad value", &pgconn.PgError{Code: "23502", ColumnName: "order", TableName: "progress"}, "", "", false},
		{"serialization is retried", &pgconn.PgError{Code: "40001"}, "", "", false},
		{"no key", fmt.Errorf("%w: public.t", applier.ErrNoKey), cdcmirror.Paused, CodePlanError, true},
		{"slot gone", errors.New(`ERROR: can no longer get changes from replication slot "kingres_cdc_1"`), cdcmirror.Broken, CodePositionLost, true},
		{"plain error is retried", errors.New("connection reset"), "", "", false},
	}
	for _, c := range cases {
		v, ok := Classify(c.err)
		if ok != c.ok || v.State != c.state || v.Code != c.code {
			t.Errorf("%s: %+v %v", c.name, v, ok)
		}
	}
}

type stopStore struct {
	Store
	to     []cdcmirror.State
	detail []string
}

func (s *stopStore) SystemTransition(_ context.Context, _ int64, to cdcmirror.State, code, detail string) (cdcstore.Mirror, error) {
	s.to = append(s.to, to)
	s.detail = append(s.detail, detail)
	return cdcstore.Mirror{}, nil
}

func TestSettleStopsTheMirrorWithTheCodeAndRetriesTheRest(t *testing.T) {
	st := &state{}
	fs := &stopStore{}
	r := &Runner{Store: fs, MirrorID: 7}
	if err := r.settle(context.Background(), st, &cdcframe.Error{Code: "position_lost", Message: "gone"}); err != nil {
		t.Fatal(err)
	}
	if len(fs.to) != 1 || fs.to[0] != cdcmirror.Broken || !strings.HasPrefix(fs.detail[0], "position_lost ") {
		t.Fatalf("%v %v", fs.to, fs.detail)
	}
	fs.to = nil
	if err := r.settle(context.Background(), st, &pgconn.PgError{Code: "23505"}); err != nil || len(fs.to) != 1 || fs.to[0] != cdcmirror.Paused {
		t.Fatalf("%v %v", err, fs.to)
	}
	// a mirror in a cutover cannot be paused by the system: it is stopped as broken
	fs.to = nil
	st.m.State = "cutover"
	if err := r.settle(context.Background(), st, &pgconn.PgError{Code: "23505"}); err != nil || fs.to[0] != cdcmirror.Broken {
		t.Fatalf("%v %v", err, fs.to)
	}
	fs.to = nil
	boom := errors.New("connection reset")
	if err := r.settle(context.Background(), st, boom); err != boom || len(fs.to) != 0 {
		t.Fatalf("a transient failure is returned for a restart: %v %v", err, fs.to)
	}
}

func TestAForeignKeyViolationInACutoverDropsTheKeysAndRestarts(t *testing.T) {
	st := &state{}
	st.m.State = "cutover"
	fs := &stopStore{}
	called := 0
	r := &Runner{Store: fs, MirrorID: 7, OnCutoverViolation: func(context.Context, int64) error { called++; return nil }}
	if err := r.settle(context.Background(), st, &pgconn.PgError{Code: "23503"}); !errors.Is(err, ErrRestart) || called != 1 || len(fs.to) != 0 {
		t.Fatalf("%v %d %v", err, called, fs.to)
	}
	st.m.State = "streaming"
	if err := r.settle(context.Background(), st, &pgconn.PgError{Code: "23503"}); err != nil || called != 1 || len(fs.to) != 1 {
		t.Fatalf("outside a cutover it is a data error: %v %d %v", err, called, fs.to)
	}
}
