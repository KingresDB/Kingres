// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// groupsService is a server that runs the primaries of two shard groups (instances 1 and 101), and reaches them by their ports too.
type groupsService struct {
	dbService
	ids    []int
	byID   map[int]*pgtest.Instance
	byPort map[int]*pgtest.Instance
}

func (s groupsService) WritableIDs() []int { return s.ids }

func (s groupsService) InstanceConn(ctx context.Context, id int, db string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, s.byID[id].DSN(db))
}

func (s groupsService) RemoteConn(ctx context.Context, _ string, port int, db string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, s.byPort[port].DSN(db))
}

// Every shard group has its own system database: the job updates the one of every primary, not only the map group's, and says where one is behind.
func TestIntegrationSystemDatabaseOfEveryGroupIsUpdated(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	ctx := context.Background()
	// instance 7 is the primary of a group that has no system database
	a, b, none := pgtest.Start(t, nil), pgtest.Start(t, nil), pgtest.Start(t, nil)
	var conns []*pgx.Conn
	for _, in := range []*pgtest.Instance{a, b} {
		c := in.Connect(t, "postgres")
		var old, def string
		if err := c.QueryRow(ctx, `SELECT coalesce((SELECT version FROM pg_catalog.pg_available_extension_versions WHERE name = 'kingres_shard' AND version = '0.14'), ''),
			coalesce((SELECT default_version FROM pg_catalog.pg_available_extensions WHERE name = 'kingres_shard'), '')`).Scan(&old, &def); err != nil {
			t.Fatal(err)
		}
		if old == "" || def == old {
			t.Skip("the installation does not have kingres_shard 0.14 and a newer default version")
		}
		if _, err := c.Exec(ctx, `CREATE DATABASE `+sysdb.Database); err != nil {
			t.Fatal(err)
		}
		sc := in.Connect(t, sysdb.Database)
		if _, err := sc.Exec(ctx, `CREATE EXTENSION kingres_shard VERSION '0.14' SCHEMA pg_catalog`); err != nil {
			t.Fatal(err)
		}
		conns = append(conns, sc)
	}
	if _, err := conns[0].Exec(ctx, `INSERT INTO kingres.node (node_id, group_id, host, port, role) VALUES (1, 0, 'a', $1, 'primary'), (3, 1, 'a', $2, 'primary')`, a.Port, b.Port); err != nil {
		t.Fatal(err)
	}
	svc := groupsService{dbService: dbService{in: a, t: t}, ids: []int{1, 7, 101},
		byID: map[int]*pgtest.Instance{1: a, 7: none, 101: b}, byPort: map[int]*pgtest.Instance{a.Port: a, b.Port: b}}
	o := &Ops{Service: svc, ServerHost: "a", Log: slog.New(slog.DiscardHandler)}

	behind, unread, err := o.SystemExtensionsBehind(ctx)
	if err != nil || unread || len(behind[ExtShard]) != 2 || !strings.Contains(strings.Join(behind[ExtShard], ";"), "shard group 1") {
		t.Fatalf("before the pass: %v %v %v", behind, unread, err)
	}
	if f := systemBehindFindings(behind); len(f) != 1 || f[0].kind != AlertExtensionDiffers || !strings.Contains(f[0].message, sysdb.Database) {
		t.Fatalf("findings %+v", f)
	}
	res, err := o.UpdateSystemExtensions(ctx)
	if err != nil || len(res.Updated) != 2 {
		t.Fatalf("the pass: %+v %v", res, err)
	}
	if behind, unread, err = o.SystemExtensionsBehind(ctx); err != nil || unread || len(behind) != 0 {
		t.Fatalf("after the pass: %v %v %v", behind, unread, err)
	}
	if res, err = o.UpdateSystemExtensions(ctx); err != nil || len(res.Updated) != 0 {
		t.Fatalf("second pass: %+v %v", res, err)
	}
}
