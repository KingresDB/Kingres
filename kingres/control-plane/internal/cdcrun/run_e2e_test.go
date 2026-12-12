// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun_test

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcrun"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

const ddl = `CREATE TABLE public.ta (id bigint PRIMARY KEY, v text); CREATE TABLE public.tb (id int PRIMARY KEY, v text)`

// TestMirrorLifecycleOnNativeSource runs the supervisor and the runner of a PostgreSQL mirror against a live source and the records of a system database: the initial
// snapshot while the source writes, the switch of both tables to mirrored, the state going from snapshotting to streaming, a truncate of the source that blocks the table and
// pauses the whole mirror (P25-6, P25-11), and its one-shot approval that lets the truncate through and the mirror go on.
func TestMirrorLifecycleOnNativeSource(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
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
	tgt := pgtest.Start(t, nil)
	tc := tgt.Connect(t, "postgres")
	exec := func(c *pgx.Conn, sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(sc, ddl)
	exec(tc, ddl)
	exec(sc, `INSERT INTO public.ta SELECT i, 'row' || i FROM generate_series(1, 1500) i`)
	exec(sc, `INSERT INTO public.tb SELECT i, 'b' || i FROM generate_series(1, 100) i`)

	// the system database: the records
	exec(tc, "CREATE DATABASE kingres_system")
	sysc := tgt.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, sysc); err != nil {
		t.Fatal(err)
	}
	var sysMu sync.Mutex // one connection stands for the pool of kingresd
	rec := cdcstore.Records{Run: func(ctx context.Context, f func(pgx.Tx) error) error {
		sysMu.Lock()
		defer sysMu.Unlock()
		tx, err := sysc.Begin(ctx)
		if err != nil {
			return err
		}
		if err := f(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}}
	who := cdcstore.Actor{Name: "root", OID: 1}
	so, err := rec.CreateSource(ctx, cdcstore.SourceInput{Name: "s", Kind: "postgres", Host: "h", Port: 5432, Database: "postgres", User: "u", SSLMode: "verify-full", SecretID: "x"}, who)
	if err != nil {
		t.Fatal(err)
	}
	m, err := rec.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m", SourceID: so.ID, Database: "postgres"}, who)
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.AddTables(ctx, m.ID, []cdcstore.TableInput{
		{SourceSchema: "public", SourceTable: "ta", TargetSchema: "public", TargetTable: "ta", Kind: "local", StructureDigest: "d"},
		{SourceSchema: "public", SourceTable: "tb", TargetSchema: "public", TargetTable: "tb", Kind: "local", StructureDigest: "d"},
	}); err != nil {
		t.Fatal(err)
	}

	// what the task cdc.prepare does: publication, slot, the progress row, the applier role; then the state snapshotting
	tables := [][2]string{{"public", "ta"}, {"public", "tb"}}
	pub, _ := cdcnative.CreatePublicationSQL(m.ID, tables)
	exec(sc, pub)
	main, err := intransfer.ConnectReplication(ctx, src.DSN("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	cmd, _ := cdcnative.CreateSlotCommand(m.ID)
	rs, err := main.Exec(ctx, cmd).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	l0, err := pgoutput.ParseLSN(string(rs[0].Rows[0][1]))
	if err != nil {
		t.Fatal(err)
	}
	_ = main.Close(ctx)
	for _, s := range cdcnative.ProgressDDL {
		exec(tc, s)
	}
	isql, iargs := cdcnative.MirrorStore{MirrorID: m.ID}.InsertSQL(cce.PostgresPosition(uint64(l0)), 0)
	exec(tc, isql, iargs...)
	role := cdcguard.ApplyRole(m.ID)
	exec(tc, fmt.Sprintf(`CREATE ROLE %s NOLOGIN; GRANT %s TO CURRENT_USER; GRANT SELECT, INSERT, UPDATE, DELETE, TRUNCATE ON public.ta, public.tb TO %s`, role, role, role))
	if _, err := sysc.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET state = 'snapshotting'`); err != nil {
		t.Fatal(err)
	}
	if _, err := sysc.Exec(ctx, `UPDATE kingres_cp.cdc_mirror_table SET state = 'snapshotting', snapshot_method = 'incremental'`); err != nil {
		t.Fatal(err)
	}

	metrics := &cdcrun.Metrics{}
	sup := &cdcrun.Supervisor{Records: rec, Log: slog.Default(), Metrics: metrics, ObserveEvery: time.Second, MinRestart: 200 * time.Millisecond,
		Runner: func(ctx context.Context, m cdcstore.Mirror) (*cdcrun.Runner, error) {
			return &cdcrun.Runner{Store: rec, MirrorID: m.ID, Log: slog.Default(), ChunkRows: 200, HeartbeatEvery: 300 * time.Millisecond, MaxWait: 30 * time.Millisecond, Metrics: metrics,
				Dial: cdcnative.Dialer{
					Query: func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, src.DSN("postgres")) },
					Replication: func(ctx context.Context) (*pgconn.PgConn, error) {
						return intransfer.ConnectReplication(ctx, src.DSN("postgres"))
					}},
				Target: func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, tgt.DSN("postgres")) }}, nil
		},
		ObserveSlot: func(ctx context.Context, m cdcstore.Mirror) (cdcnative.SlotState, error) {
			c, err := pgx.Connect(ctx, src.DSN("postgres"))
			if err != nil {
				return cdcnative.SlotState{}, err
			}
			defer c.Close(ctx)
			return cdcnative.ReadSlot(ctx, c, m.ID)
		}}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer sup.StopAll()
	reconcile := func() {
		if err := sup.Reconcile(runCtx); err != nil {
			t.Fatal(err)
		}
	}
	reconcile()

	// the source keeps writing while the snapshot runs
	stopW := make(chan struct{})
	wdone := make(chan struct{})
	go func() {
		defer close(wdone)
		wc := src.Connect(t, "postgres")
		for i := 0; ; i++ {
			select {
			case <-stopW:
				return
			default:
			}
			_, _ = wc.Exec(ctx, fmt.Sprintf("UPDATE public.ta SET v = 'w%d' WHERE id = %d", i, 1+i%1500))
			_, _ = wc.Exec(ctx, fmt.Sprintf("INSERT INTO public.tb VALUES (%d, 'n') ON CONFLICT DO NOTHING", 1000+i))
			time.Sleep(2 * time.Millisecond)
		}
	}()
	waitFor := func(what string, d time.Duration, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
			reconcile()
			if ok() {
				return
			}
		}
		ts, _ := rec.ListTables(ctx, m.ID)
		mm, _ := rec.GetMirror(ctx, m.ID)
		t.Fatalf("timeout: %s (mirror %s %s, tables %+v)", what, mm.State, mm.StateDetail, ts)
	}
	tableStates := func() string {
		ts, _ := rec.ListTables(ctx, m.ID)
		s := ""
		for _, x := range ts {
			s += x.State + ","
		}
		return s
	}
	waitFor("both tables mirrored", 120*time.Second, func() bool { return tableStates() == "mirrored,mirrored," })
	close(stopW)
	<-wdone
	waitFor("the mirror is streaming", 30*time.Second, func() bool { mm, _ := rec.GetMirror(ctx, m.ID); return mm.State == "streaming" })

	same := func() bool {
		var a, b string
		q := `SELECT count(*) || ':' || coalesce(md5(string_agg(t::text, ',' ORDER BY id)), '') FROM public.%s t`
		for _, tb := range []string{"ta", "tb"} {
			var x, y string
			if sc.QueryRow(ctx, fmt.Sprintf(q, tb)).Scan(&x) != nil || tc.QueryRow(ctx, fmt.Sprintf(q, tb)).Scan(&y) != nil {
				return false
			}
			a, b = a+x, b+y
		}
		return a == b
	}
	waitFor("the target equals the source", 60*time.Second, same)
	var cur *string
	if err := tc.QueryRow(ctx, `SELECT snapshot_cursors::text FROM kingres_mirror.progress WHERE mirror_id = $1`, m.ID).Scan(&cur); err != nil || cur == nil {
		t.Errorf("the snapshot cursors were not written to the progress row: %v %v", cur, err)
	} else if c, _ := cdcnative.ParseCursors([]byte(*cur)); !c.IsDone("public.ta") || !c.IsDone("public.tb") {
		t.Errorf("the cursors of the progress row do not say that both tables are complete: %s", *cur)
	}
	waitFor("the observer reports", 15*time.Second, func() bool { _, ok := sup.Observed(m.ID); return ok })

	// a truncate of the source: the default is block, and the whole mirror pauses before it
	exec(sc, `TRUNCATE public.ta`)
	waitFor("the mirror is paused by the truncate", 30*time.Second, func() bool { mm, _ := rec.GetMirror(ctx, m.ID); return mm.State == "paused" })
	ts, _ := rec.ListTables(ctx, m.ID)
	if ts[0].State != "blocked" || ts[0].BlockedCode != "truncate_seen" || ts[0].SkippedEvents != 0 {
		t.Fatalf("ta: %+v", ts[0])
	}
	var n int
	if err := tc.QueryRow(ctx, `SELECT count(*) FROM public.ta`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("the target kept its rows while blocked: %d %v", n, err)
	}
	exec(sc, `INSERT INTO public.tb VALUES (900001, 'after')`) // the other table is not applied either while the mirror is paused (C4)
	time.Sleep(time.Second)
	if err := tc.QueryRow(ctx, `SELECT count(*) FROM public.tb WHERE id = 900001`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a paused mirror applied a transaction: %d %v", n, err)
	}
	// approve once and resume
	if err := rec.ApproveTruncate(ctx, m.ID, "public", "ta"); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Transition(ctx, m.ID, cdcmirror.ReqResume, ""); err != nil {
		t.Fatal(err)
	}
	waitFor("the truncate was applied and the mirror streams", 60*time.Second, func() bool {
		mm, _ := rec.GetMirror(ctx, m.ID)
		return mm.State == "streaming" && same()
	})
	ts, _ = rec.ListTables(ctx, m.ID)
	if ts[0].State != "mirrored" {
		t.Errorf("ta after the approved truncate: %+v", ts[0])
	}
	if err := tc.QueryRow(ctx, `SELECT count(*) FROM public.ta`).Scan(&n); err != nil || n != 0 {
		t.Errorf("the truncate was not applied: %d %v", n, err)
	}
}
