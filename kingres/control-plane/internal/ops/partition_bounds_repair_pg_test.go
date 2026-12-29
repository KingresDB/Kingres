// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"fmt"
	"log/slog"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The bound of a partition that the catalog holds as the user wrote it is written from the leaves after the extensions are updated.
func TestIntegrationPartitionBoundsAreRepaired(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	for _, q := range []string{
		"create extension kingres_shard schema pg_catalog",
		fmt.Sprintf("select kingres.init_cluster('127.0.0.1', %d)", in.Port),
		"create table public.ev (id int, d date, primary key (id, d)) partition by range (d)",
		"select kingres.create_distributed_table('public.ev', 'id', bucket_count => 2)",
		"select kingres.create_partition('public.ev', 'ev_a', 'FROM (''2027-03-01'') TO (''2027-04-01'')')",
		"update kingres.dist_partition set bound = 'FROM (''01.03.2027'') TO (''01.04.2027'')'",
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	o := &Ops{Service: dbService{in: in, t: t}, ServerHost: "a", Log: slog.New(slog.NewTextHandler(t.Output(), nil))}
	o.RepairPartitionBounds(ctx, []string{"postgres"})
	var got string
	if err := c.QueryRow(ctx, "select bound from kingres.dist_partition").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "FROM ('2027-03-01') TO ('2027-04-01')"; got != want {
		t.Errorf("the bound in the catalog: %q, want %q", got, want)
	}
}

// The server that runs the upgrade does not hold the primary of the map group: the repair goes to the host and port that the catalog names.
func TestIntegrationPartitionBoundsAreRepairedOnAnotherServer(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	a, b := pgtest.Start(t, nil), pgtest.Start(t, nil)
	ctx := context.Background()
	c, other := a.Connect(t, "postgres"), b.Connect(t, "postgres")
	for _, q := range []string{
		"create extension kingres_shard schema pg_catalog",
		fmt.Sprintf("select kingres.init_cluster('127.0.0.1', %d)", a.Port),
		"create table public.ev (id int, d date, primary key (id, d)) partition by range (d)",
		"select kingres.create_distributed_table('public.ev', 'id', bucket_count => 2)",
		"select kingres.create_partition('public.ev', 'ev_a', 'FROM (''2027-03-01'') TO (''2027-04-01'')')",
		"update kingres.dist_partition set bound = 'FROM (''01.03.2027'') TO (''01.04.2027'')'",
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, q := range []string{
		"create extension kingres_shard schema pg_catalog",
		fmt.Sprintf("insert into kingres.node (node_id, group_id, host, port, role) values (1, 0, '127.0.0.1', %d, 'primary')", a.Port),
	} {
		if _, err := other.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	svc := groupsService{dbService: dbService{in: b, t: t}, byPort: map[int]*pgtest.Instance{a.Port: a}}
	o := &Ops{Service: svc, ServerHost: "b", Log: slog.New(slog.NewTextHandler(t.Output(), nil))}
	o.RepairPartitionBounds(ctx, []string{"postgres"})
	var got string
	if err := c.QueryRow(ctx, "select bound from kingres.dist_partition").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "FROM ('2027-03-01') TO ('2027-04-01')"; got != want {
		t.Errorf("the bound in the catalog: %q, want %q", got, want)
	}
}
