// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

type fakeLiveSQL struct {
	g      int
	db     *fakeGroups
	closed bool
}

type fakeGroups struct {
	log     []string
	rows    map[int][][]string // the answer to a query, by group
	fail    map[int]error
	opened  int
	open    int
	down    map[int]bool
	byQuery map[string][][]string // a substring of the query to its answer, before the answer of the group
}

func (f *fakeLiveSQL) Exec(_ context.Context, sql string, args ...any) error {
	f.db.log = append(f.db.log, sql)
	return f.db.fail[f.g]
}
func (f *fakeLiveSQL) Rows(_ context.Context, sql string, args ...any) ([][]string, error) {
	f.db.log = append(f.db.log, sql)
	if err := f.db.fail[f.g]; err != nil {
		return nil, err
	}
	for k, v := range f.db.byQuery {
		if strings.Contains(sql, k) {
			return v, nil
		}
	}
	return f.db.rows[f.g], nil
}
func (f *fakeLiveSQL) Close(context.Context) { f.db.open-- }

func (g *fakeGroups) dial(_ context.Context, group int, _ string) (liveSQL, error) {
	if g.down[group] {
		return nil, errors.New("password=secret down")
	}
	g.opened++
	g.open++
	return &fakeLiveSQL{g: group, db: g}, nil
}

func newTestSource(g *fakeGroups) *clusterSource {
	return &clusterSource{id: 7, database: "app", publishing: []int{0, 1}, mapGroup: 1, dial: g.dial,
		oids: func(context.Context) ([]uint32, error) { return []uint32{16400}, nil }}
}

func TestSourceErrorsCarryOnlyTheSQLState(t *testing.T) {
	g := &fakeGroups{fail: map[int]error{0: &pgconn.PgError{Code: "42501", Message: "role kingres_xfer_7 password 'SCRAM-SHA-256$x'"}}, down: map[int]bool{1: true}}
	s := newTestSource(g)
	err := s.Exec(context.Background(), 0, livetransfer.Stmt{SQL: "CREATE ROLE x PASSWORD 'v'"})
	if err == nil || !strings.Contains(err.Error(), "42501") || strings.Contains(err.Error(), "SCRAM") || strings.Contains(err.Error(), "kingres_xfer") {
		t.Fatalf("error: %v", err)
	}
	err = s.Exec(context.Background(), 1, livetransfer.Stmt{SQL: "x"})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("a dial error leaked: %v", err)
	}
	if g.open != 0 {
		t.Fatalf("%d sessions left open", g.open)
	}
}

func TestSourceSlotStatesCountsTheMainAndTheRecordedTablesyncSlots(t *testing.T) {
	g := &fakeGroups{rows: map[int][][]string{
		0: {{"kingres_xfer_7_g0", "0/5000", "100"}, {"pg_16400_sync_16385_7000000000000000001", "", "900"}, {"pg_99999_sync_1_2", "", "99999"}},
		1: {},
	}}
	s := newTestSource(g)
	states, ret, err := s.SlotStates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 2 || !states[0].Present || states[0].Confirmed != 0x5000 || states[1].Present {
		t.Fatalf("states: %+v", states)
	}
	if ret[0] != 900 {
		t.Fatalf("retained %v: the recorded tablesync slot counts, the one of another subscription does not", ret)
	}
	if g.open != 0 {
		t.Fatal("a session was left open")
	}
}

func TestSourceRestorePointAndNoPartialAnswer(t *testing.T) {
	g := &fakeGroups{rows: map[int][][]string{0: {{"0/A0"}}, 1: {{"1/10"}}}}
	s := newTestSource(g)
	cuts, err := s.RestorePoint(context.Background(), "kingres_xfer_7_cut")
	if err != nil || cuts[0] != 0xA0 || cuts[1] != 0x100000010 {
		t.Fatalf("cuts %v err %v", cuts, err)
	}
	g.down = map[int]bool{1: true}
	if c, err := s.RestorePoint(context.Background(), "x"); err == nil || c != nil {
		t.Fatalf("a group that is down gave a partial cut: %v %v", c, err)
	}
}

func TestSourceCountUsesTheMapGroupAndQuotesTheName(t *testing.T) {
	g := &fakeGroups{rows: map[int][][]string{1: {{"42"}}}}
	s := newTestSource(g)
	n, err := s.Count(context.Background(), livetransfer.Table{Schema: "public", Name: `or"ders`})
	if err != nil || n != 42 {
		t.Fatalf("%d %v", n, err)
	}
	if !strings.Contains(g.log[0], `"or""ders"`) {
		t.Fatalf("the name is not quoted: %s", g.log[0])
	}
}

func TestSourceExistsRefusesAnUnknownKind(t *testing.T) {
	g := &fakeGroups{rows: map[int][][]string{0: {{"1"}}}}
	s := newTestSource(g)
	ok, err := s.Exists(context.Background(), 0, livetransfer.KindSlot, "kingres_xfer_7_g0")
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if _, err := s.Exists(context.Background(), 0, "table", "x"); err == nil {
		t.Fatal("an unknown kind was queried")
	}
}

// A slot whose WAL is lost is not healthy (review L1): the statement counts it as the most there can be, so the cap of the keeper stops the transfer; the number that the
// statement returns for it goes through as it is and is a stop.
func TestSourceALostSlotCountsAsOverTheCap(t *testing.T) {
	if !strings.Contains(slotStateSQL, "wal_status = 'lost' THEN 4611686018427387904") {
		t.Fatalf("the statement does not count a lost slot as the most: %s", slotStateSQL)
	}
	if strings.Index(slotStateSQL, "wal_status = 'lost'") > strings.Index(slotStateSQL, "restart_lsn IS NULL") {
		t.Fatal("a lost slot is read as an empty one before it is read as lost")
	}
	g := &fakeGroups{rows: map[int][][]string{0: {{"kingres_xfer_7_g0", "0/5000", "4611686018427387904"}}, 1: {}}}
	_, ret, err := newTestSource(g).SlotStates(context.Background())
	if err != nil || livetransfer.CheckRetention(ret[0], 20<<30) != livetransfer.CapStop {
		t.Fatalf("%v %v", ret, err)
	}
}

func TestExecSwitchesTheRouterOffBeforeTheStatement(t *testing.T) {
	g := &fakeGroups{}
	s := newTestSource(g)
	if err := s.Exec(context.Background(), 0, livetransfer.Stmt{SQL: "GRANT SELECT ON t TO r"}); err != nil {
		t.Fatal(err)
	}
	if len(g.log) != 2 || g.log[0] != liveRoutingOff || g.log[1] != "GRANT SELECT ON t TO r" {
		t.Fatalf("%q", g.log)
	}
}
