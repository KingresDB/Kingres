// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

func TestNoticeBoxKeepsTheFirstHundredAndCountsTheRest(t *testing.T) {
	var b noticeBox
	for i := 0; i < 130; i++ {
		b.add(&pgconn.Notice{Severity: "NOTICE", Message: "n", Code: "00000"})
	}
	got, dropped := b.result()
	if len(got) != maxNotices || dropped != 30 {
		t.Fatalf("kept %d dropped %d, want %d and 30", len(got), dropped, maxNotices)
	}
}

func TestNoticeBoxCutsLongTextsAndKeepsTheFields(t *testing.T) {
	var b noticeBox
	b.add(&pgconn.Notice{Severity: "WARNING", Message: strings.Repeat("x", 9000), Code: "01000", Detail: "d", Hint: "h"})
	got, _ := b.result()
	if len(got) != 1 {
		t.Fatalf("got %d notices", len(got))
	}
	n := got[0]
	if n.Severity != "WARNING" || n.Code != "01000" || n.Detail != "d" || n.Hint != "h" || len(n.Message) != maxNoticeText {
		t.Fatalf("notice = %+v (message %d bytes)", n, len(n.Message))
	}
}

// TestNoticesAreAnEmptyArrayNeverNull is the wire rule of the contract: a required array is [] and not null.
func TestNoticesAreAnEmptyArrayNeverNull(t *testing.T) {
	var b noticeBox
	got, dropped := b.result()
	raw, err := json.Marshal(api.QueryResult{Columns: []api.QueryColumn{}, Rows: [][]any{}, Notices: got, NoticesDropped: dropped})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"notices":[]`) || !strings.Contains(string(raw), `"noticesDropped":0`) {
		t.Fatalf("body = %s", raw)
	}
}

// noticeConn is roleConn whose connections report their notices, as the proxy of the service does.
type noticeConn struct {
	roleConn
	router *cluster.NoticeRouter
}

func (r noticeConn) Connect(ctx context.Context, db, role string) (*pgx.Conn, error) {
	return r.roleConn.connect(ctx, db, role, r.router.Handler())
}

func (r noticeConn) WatchNotices(conn *pgx.Conn, fn func(*pgconn.Notice)) func() {
	return r.router.Watch(conn, fn)
}

func TestExecuteQueryReturnsTheNoticesOfTheStatement(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	admin := in.Connect(t, "postgres")
	if _, err := admin.Exec(ctx, `CREATE ROLE nt_alice LOGIN PASSWORD 'pw-nt_alice'`); err != nil {
		t.Fatal(err)
	}
	o := &Ops{Service: testService{in, t}, Roles: noticeConn{roleConn{in}, &cluster.NoticeRouter{}}}
	res, err := o.ExecuteQuery(ctx, "nt_alice", api.QueryRequest{Database: "postgres",
		SQL: `DO $$ BEGIN RAISE NOTICE 'first'; RAISE WARNING 'second' USING DETAIL = 'why', HINT = 'try'; END $$`})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Notices) != 2 || res.Notices[0].Severity != "NOTICE" || res.Notices[0].Message != "first" ||
		res.Notices[1].Severity != "WARNING" || res.Notices[1].Detail != "why" || res.Notices[1].Hint != "try" {
		t.Fatalf("notices = %+v", res.Notices)
	}
	res, err = o.ExecuteQuery(ctx, "nt_alice", api.QueryRequest{Database: "postgres", SQL: "SELECT 1"})
	if err != nil || res.Notices == nil || len(res.Notices) != 0 {
		t.Fatalf("a statement without notices: %+v, %v", res.Notices, err)
	}
}
