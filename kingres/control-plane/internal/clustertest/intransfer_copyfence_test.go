// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// TestIncomingCopyIsFencedByTheTermOfTheProgressRow: a copy that was made under another term than the progress row holds (a run that a newer run replaced) does not start, and
// one that is replaced while it copies is rolled back at its end: in both cases nothing of it is in the target table.
func TestIncomingCopyIsFencedByTheTermOfTheProgressRow(t *testing.T) {
	ctx := context.Background()
	src := pgtest.StartNoCleanup(t, nil)
	t.Cleanup(src.Stop)
	sc := src.Connect(t, "postgres")
	for _, s := range []string{"ALTER SYSTEM SET wal_level = logical", "ALTER SYSTEM SET max_wal_senders = 10", "ALTER SYSTEM SET max_replication_slots = 10"} {
		if _, err := sc.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	_ = sc.Close(ctx)
	if err := src.Manager.Stop(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	if err := src.Manager.Start(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	sc = src.Connect(t, "postgres")
	for _, s := range []string{"CREATE TABLE public.fa (id bigint PRIMARY KEY, v text)", "INSERT INTO public.fa SELECT i, 'row' || i FROM generate_series(1, 2000) i"} {
		if _, err := sc.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	c := clustertest.FormTLS(t, 3, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "indb", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	leader.Expect(201, "POST", "/roles", map[string]any{"name": "inuser", "password": "IN-Passw0rd-user-1", "clusterRoles": []string{"kingres_ops"}})
	q := func(sql string) { leader.Expect(200, "POST", "/query", map[string]any{"database": "indb", "sql": sql}) }
	q("create table public.fa (id bigint primary key, v text)")
	out := leader.Expect(202, "PUT", "/databases/indb/schemas/public/tables/fa/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
	if res := leader.WaitTaskDone(clustertest.TaskID(out), 4*time.Minute); res["state"] != "done" {
		t.Fatalf("distribute: %v", res["error"])
	}
	q("create schema kingres_transfer")
	q("create table kingres_transfer.progress (transfer_id bigint primary key, commit_lsn pg_lsn not null, term bigint not null, commit_seq bigint not null default 0)")
	q("insert into kingres_transfer.progress values (42, '0/0', 5, 0)")
	for i, n := range c.Nodes {
		conn := n.ServicePG("indb")
		_, _ = conn.Exec(ctx, "SET kingres_shard.enable_routing = off")
		stmts := []string{"GRANT USAGE ON SCHEMA public TO inuser", "GRANT SELECT, INSERT, UPDATE, DELETE ON public.fa TO inuser"}
		if i == 0 {
			stmts = append(stmts, "GRANT USAGE ON SCHEMA kingres_transfer TO inuser", "GRANT SELECT, UPDATE ON kingres_transfer.progress TO inuser")
		}
		for _, s := range stmts {
			if _, err := conn.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	coord := c.Nodes[0].ServicePG("indb")
	own := c.Nodes[0].MustPG("inuser", "IN-Passw0rd-user-1", "indb") // the rows are written in a session of the requesting role
	spec := intransfer.CopySpec{SourceSchema: "public", SourceName: "fa", TargetSchema: "public", TargetName: "fa", Columns: []string{"id", "v"}}
	count := func() int {
		var n int
		if err := coord.QueryRow(ctx, "select count(*) from public.fa").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	copyWith := func(term int64, n int) error {
		cn, err := intransfer.ConnectReplication(ctx, src.DSN("postgres"))
		if err != nil {
			t.Fatal(err)
		}
		defer cn.Close(ctx)
		s := spec
		s.FenceTerm = term
		_, err = intransfer.CopyTable(ctx, cn, own, coord, 42, n, "inuser", s)
		return err
	}
	// an older term: the copy does not start
	if err := copyWith(4, 1); !errors.Is(err, intransfer.ErrCopyFenced) {
		t.Fatalf("a copy under an older term must be fenced, got %v", err)
	}
	if n := count(); n != 0 {
		t.Fatalf("a fenced copy left %d rows", n)
	}
	// a newer run takes the transfer while the copy runs: its transaction holds the row, the copy waits for it at its end and finds another term
	other := c.Nodes[0].ServicePG("indb") // a second session on the server that holds the local progress table
	if _, err := other.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(ctx, "UPDATE kingres_transfer.progress SET term = 6 WHERE transfer_id = 42"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- copyWith(5, 2) }()
	until(t, time.Minute, "the copy to wait for the row at its end", func() bool {
		for _, node := range c.Nodes {
			var n int
			_ = node.ServicePG("indb").QueryRow(ctx, "select count(*) from pg_stat_activity where wait_event_type = 'Lock' and query like '%kingres_transfer.progress SET term = term WHERE%'").Scan(&n)
			if n > 0 {
				return true
			}
		}
		return false
	})
	if _, err := other.Exec(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, intransfer.ErrCopyFenced) {
			t.Fatalf("a copy that was replaced while it ran must be fenced, got %v", err)
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("the copy did not end")
	}
	if n := count(); n != 0 {
		t.Fatalf("a fenced copy left %d rows", n)
	}
	// under the term that the row holds the copy goes through
	if err := copyWith(6, 3); err != nil {
		t.Fatalf("the copy under the current term: %v", err)
	}
	if n := count(); n != 2000 {
		t.Fatalf("%d rows copied, wanted 2000", n)
	}
}
