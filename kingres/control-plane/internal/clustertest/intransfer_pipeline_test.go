// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce/pgnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// TestIncomingPipeline is the data path of the incoming direction on real servers: a PostgreSQL source with wal_level logical, a publication and the main slot, a copy of
// each table from its own temporary slot's snapshot through the router as the requesting role, then the stream of the main slot through the native adapter, the
// common change-event format and the applier, with the progress row in every cluster transaction. Changes on the source between the main slot and the copy, and after the
// copy, must end up in the target exactly once (no change lost, none applied twice): the states of both sides are compared row by row.
func TestIncomingPipeline(t *testing.T) {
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
	sx := func(sql string, args ...any) {
		t.Helper()
		if _, err := sc.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("source: %s: %v", sql, err)
		}
	}
	sx("CREATE TABLE public.ia (id bigint PRIMARY KEY, tenant int NOT NULL, v text, born timestamptz)")
	sx("CREATE TABLE public.ib (id bigint PRIMARY KEY, note text)")
	sx("INSERT INTO public.ia SELECT i, i % 7, 'row' || i, '2026-01-01 00:00:00+00'::timestamptz + (i || ' minutes')::interval FROM generate_series(1, 3000) i")
	sx("INSERT INTO public.ib SELECT i, 'note' || i FROM generate_series(1, 500) i")

	c := clustertest.FormTLS(t, 3, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "indb", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	leader.Expect(201, "POST", "/roles", map[string]any{"name": "inuser", "password": "IN-Passw0rd-user-1", "clusterRoles": []string{"kingres_ops"}})
	q := func(sql string) { leader.Expect(200, "POST", "/query", map[string]any{"database": "indb", "sql": sql}) }
	for _, d := range []struct{ name, ddl string }{
		{"ia", "create table public.ia (id bigint primary key, tenant int not null, v text, born timestamptz)"},
		{"ib", "create table public.ib (id bigint primary key, note text)"},
	} {
		q(d.ddl)
		out := leader.Expect(202, "PUT", "/databases/indb/schemas/public/tables/"+d.name+"/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
		if res := leader.WaitTaskDone(clustertest.TaskID(out), 4*time.Minute); res["state"] != "done" {
			t.Fatalf("distribute %s: %v", d.name, res["error"])
		}
	}
	q("create schema kingres_transfer")
	q("create table kingres_transfer.progress (transfer_id bigint primary key, commit_lsn pg_lsn not null, term bigint not null, commit_seq bigint not null default 0)")
	for i, n := range c.Nodes {
		conn := n.ServicePG("indb")
		_, _ = conn.Exec(ctx, "SET kingres_shard.enable_routing = off")
		stmts := []string{"GRANT USAGE ON SCHEMA public TO inuser", "GRANT SELECT, INSERT, UPDATE, DELETE ON public.ia, public.ib TO inuser"}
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

	// the source side: the publication and the main slot (C0)
	const id = int64(42)
	tabs := []livetransfer.Table{{Schema: "public", Name: "ia"}, {Schema: "public", Name: "ib"}}
	pub, err := livetransfer.CreateSourcePublication(id, tabs, false)
	if err != nil {
		t.Fatal(err)
	}
	sx(pub.SQL)
	main, err := intransfer.ConnectReplication(ctx, src.DSN("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	slotCmd, _ := livetransfer.CreateMainSlotCommand(id)
	rs, err := main.Exec(ctx, slotCmd).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	c0, err := pgoutput.ParseLSN(string(rs[0].Rows[0][1]))
	if err != nil {
		t.Fatal(err)
	}
	// changes after C0 and before the copies: some of them are in the copy's snapshot, the stream must skip them
	sx("UPDATE public.ia SET v = 'before-copy' WHERE id % 10 = 0")
	sx("DELETE FROM public.ia WHERE id % 97 = 0")
	sx("INSERT INTO public.ia VALUES (5001, 1, 'late', now())")

	// the copies
	q("select 1") // the cluster is up
	copyLSN := map[string]pgoutput.LSN{}
	for n, spec := range []intransfer.CopySpec{
		{SourceSchema: "public", SourceName: "ia", TargetSchema: "public", TargetName: "ia", Columns: []string{"id", "tenant", "v", "born"}},
		{SourceSchema: "public", SourceName: "ib", TargetSchema: "public", TargetName: "ib", Columns: []string{"id", "note"}},
	} {
		cn, err := intransfer.ConnectReplication(ctx, src.DSN("postgres"))
		if err != nil {
			t.Fatal(err)
		}
		res, err := intransfer.CopyTable(ctx, cn, own, coord, id, n+1, "inuser", spec)
		_ = cn.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("copied %s: %d rows at %s", spec.SourceName, res.Rows, res.CopyLSN)
		copyLSN[spec.SourceName] = res.CopyLSN
		// a change between the copies (the second table's copy sees it, the first one's stream must apply it)
		sx("UPDATE public.ia SET v = 'between-copies' WHERE id = 7")
	}

	// the progress row starts at C0; the stream starts there
	if _, err := coord.Exec(ctx, "insert into kingres_transfer.progress values ($1, $2::pg_lsn, 1, 0)", id, c0.String()); err != nil {
		t.Fatal(err)
	}
	recvConn, err := intransfer.ConnectReplication(ctx, src.DSN("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	rcv := intransfer.NewReceiver(recvConn)
	startCmd, _ := livetransfer.StartReplicationCommand(id, livetransfer.LSN(c0))
	if err := rcv.Start(ctx, startCmd); err != nil {
		t.Fatal(err)
	}
	cs := pgnative.New(rcv, cce.Hello{SourceID: "pipeline-test"}, nil)
	cs.HeartbeatEvery = 500 * time.Millisecond
	ap := &applier.Applier{Planner: &applier.Planner{Tables: map[int]*applier.Table{}}, Store: applier.PGTransferStore{TransferID: id}, Role: "inuser", OwnSession: true, Term: 1}
	paths := map[string]string{}
	lp := &applier.Loop{A: ap, Conn: own, Src: cs, MaxWait: 50 * time.Millisecond,
		OnStructure: func(st *cce.Structure) (*applier.Table, error) {
			tb, ch, err := intransfer.TargetTable(ctx, coord, st, st.Table.Schema, st.Table.Name)
			if err != nil {
				return nil, err
			}
			tb.SkipThrough = cce.LSNOrder(uint64(copyLSN[st.Table.Name]))
			paths[st.Table.Name] = ch.Path.String() + ":" + ch.Reason
			return tb, nil
		}}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- lp.Run(runCtx) }()

	// changes while the stream runs
	sx("INSERT INTO public.ia SELECT i, i % 7, 'live' || i, now() FROM generate_series(6000, 6999) i")
	sx("UPDATE public.ia SET v = 'live-update', tenant = 3 WHERE id BETWEEN 100 AND 400")
	sx("DELETE FROM public.ia WHERE id BETWEEN 1000 AND 1200")
	sx("UPDATE public.ib SET note = NULL WHERE id % 5 = 0")
	sx("DELETE FROM public.ib WHERE id > 450")
	sx("INSERT INTO public.ib VALUES (9000, 'x')")
	sx("UPDATE public.ia SET id = id + 100000 WHERE id BETWEEN 2000 AND 2010") // a key change

	state := func(get func(string) string) string {
		return get("select count(*)||':'||coalesce(sum(id),0)||':'||coalesce(md5(string_agg(id||'|'||tenant||'|'||coalesce(v,'~')||'|'||coalesce(born::text,'~'), ',' order by id)),'') from public.ia") + " / " +
			get("select count(*)||':'||coalesce(sum(id),0)||':'||coalesce(md5(string_agg(id||'|'||coalesce(note,'~'), ',' order by id)),'') from public.ib")
	}
	srcState := func() string {
		return state(func(sql string) string {
			var s string
			if err := sc.QueryRow(ctx, sql).Scan(&s); err != nil {
				t.Fatal(err)
			}
			return s
		})
	}
	want := srcState()
	var got string
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("the loop ended: %v", err)
		default:
		}
		// the loop shares the connection with this check: read through a second connection
		chk := c.Nodes[1].ServicePG("indb")
		got = func() string {
			defer chk.Close(ctx)
			return state(func(sql string) string {
				var s string
				if err := chk.QueryRow(ctx, sql).Scan(&s); err != nil {
					return "error: " + err.Error()
				}
				return s
			})
		}()
		if got == want {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	cancel()
	<-done
	if got != want {
		t.Fatalf("the target does not equal the source after the stream:\n source %s\n target %s", want, got)
	}
	t.Logf("paths: %v", paths)
	// the slot advanced: what the applier acknowledged is flushed on the source
	var flushed string
	if err := sc.QueryRow(ctx, "SELECT confirmed_flush_lsn::text FROM pg_replication_slots WHERE slot_name = $1", fmt.Sprintf("kingres_xfer_%s", strings.TrimPrefix(fmt.Sprint(id), ""))).Scan(&flushed); err != nil {
		t.Logf("slot lookup: %v", err)
	} else if fl, _ := pgoutput.ParseLSN(flushed); fl <= c0 {
		t.Fatalf("the slot did not advance: confirmed_flush_lsn %s, C0 %s", flushed, c0)
	}
}
