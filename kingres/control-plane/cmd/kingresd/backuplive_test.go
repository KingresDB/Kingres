// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
)

// The backup service of the daemon must carry the reader of the live names. Without it the plan of a restore cannot refuse a new name that is taken: only the last step of the
// run does, after the download. This test fails when the field is not wired.
func TestTheBackupServiceOfTheDaemonIsWiredToTheLiveNames(t *testing.T) {
	s := newBackupService(&cluster.Service{}, nil, t.TempDir(), t.TempDir(), nil)
	if s.Live == nil {
		t.Fatal("service.Live is not set: a restore plan cannot refuse a taken name")
	}
	if _, ok := s.Live.(liveNames); !ok {
		t.Fatalf("service.Live is %T, want liveNames", s.Live)
	}
}

// fakeLive records the connections and answers the existence queries from a table of names.
type fakeLive struct {
	opened []string
	taken  map[string]bool // database "db", relation "db/schema.table"
	openFn func(database string) error
}

type fakeRow struct{ ok bool }

func (r fakeRow) Scan(dest ...any) error { *(dest[0].(*bool)) = r.ok; return nil }

type fakeConn struct {
	l  *fakeLive
	db string
}

func (c fakeConn) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "pg_database") {
		return fakeRow{c.l.taken[args[0].(string)]}
	}
	return fakeRow{c.l.taken[c.db+"/"+strings.ReplaceAll(args[0].(string), `"`, "")]}
}
func (fakeConn) Close(context.Context) error { return nil }

func (l *fakeLive) open(_ context.Context, database string) (liveConn, error) {
	l.opened = append(l.opened, database)
	if l.openFn != nil {
		if err := l.openFn(database); err != nil {
			return nil, err
		}
	}
	return fakeConn{l: l, db: database}, nil
}

// With the reader wired, the plan of a restore into a taken name is refused with ErrNewNameExists before it reads the repository.
func TestThePlanRefusesATakenNameThroughTheLiveReader(t *testing.T) {
	f := &fakeLive{taken: map[string]bool{"shop_old": true, "shop/public.orders_old": true}}
	stop := errors.New("name is free: the plan went on to read the repository")
	s := &service.Service{Live: liveNames{open: f.open}, Sys: func(context.Context, func(c *pgx.Conn) error) error { return stop }}
	latest := restoreplan.Target{Type: restoreplan.TargetLatest}
	for _, c := range []struct {
		req  restoreplan.Request
		want bool
	}{
		{restoreplan.Request{Kind: restoreplan.KindDatabase, Target: latest, Database: "shop", NewName: "shop_old"}, true},
		{restoreplan.Request{Kind: restoreplan.KindDatabase, Target: latest, Database: "shop", NewName: "shop_new"}, false},
		{restoreplan.Request{Kind: restoreplan.KindTable, Target: latest, Database: "shop", Table: "public.orders", NewName: "public.orders_old"}, true},
		{restoreplan.Request{Kind: restoreplan.KindTable, Target: latest, Database: "shop", Table: "public.orders", NewName: "public.orders_new"}, false},
	} {
		_, err := s.PlanRestore(context.Background(), c.req)
		if got := errors.Is(err, service.ErrNewNameExists); got != c.want || (!c.want && !errors.Is(err, stop)) {
			t.Errorf("%+v: ErrNewNameExists=%v (error %v), want %v", c.req, got, err, c.want)
		}
	}
}

// A database that is not there holds no name; any other failure to connect is an error, not an answer.
func TestTableExistsOfADatabaseThatIsGone(t *testing.T) {
	f := &fakeLive{openFn: func(string) error { return &pgconn.PgError{Code: "3D000"} }}
	if ok, err := (liveNames{open: f.open}).TableExists(context.Background(), "gone", "public", "t"); ok || err != nil {
		t.Fatalf("a database that is gone: %v, %v", ok, err)
	}
	boom := errors.New("connection refused")
	f.openFn = func(string) error { return boom }
	if _, err := (liveNames{open: f.open}).TableExists(context.Background(), "shop", "public", "t"); !errors.Is(err, boom) {
		t.Fatalf("a connection that failed: %v", err)
	}
}
