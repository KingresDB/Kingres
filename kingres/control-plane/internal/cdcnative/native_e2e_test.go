// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative_test

import (
	"context"
	"fmt"
	"math/rand"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce/pgnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

const e2eDDL = `
CREATE TABLE public.ia (id bigint PRIMARY KEY, tenant int NOT NULL, v text);
CREATE TABLE public.ib (a int NOT NULL, b int NOT NULL, note text, PRIMARY KEY (a, b));
CREATE TABLE public.ic (id int PRIMARY KEY, small text, big text);
`

// TestIncrementalSnapshotWhileTheSourceWrites is trial X8 and the data path of the native mirror (design sections 5 and 7): a PostgreSQL source with a slot and a
// publication, three tables copied by the incremental snapshot (chunks between logical-message watermarks, a composite key, a table whose big column is TOASTed so
// that updates carry it as "unchanged") while a writer changes the source all the time, and the stream of the slot through the native adapter, the Merger and the
// applier with the mirror's progress row in every transaction. At the end the target equals the source row by row, and the progress row has moved.
func TestIncrementalSnapshotWhileTheSourceWrites(t *testing.T) {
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
	exec(sc, e2eDDL)
	exec(tc, e2eDDL)
	exec(sc, `INSERT INTO public.ia SELECT i, i % 7, 'row' || i FROM generate_series(1, 2500) i`)
	exec(sc, `INSERT INTO public.ib SELECT i % 50, i, 'n' || i FROM generate_series(1, 700) i`)
	exec(sc, `INSERT INTO public.ic SELECT i, 's' || i, (SELECT string_agg(md5(random()::text || g), '') FROM generate_series(1, 400) g) FROM generate_series(1, 40) i`)

	const mirror = int64(7)
	tables := [][2]string{{"public", "ia"}, {"public", "ib"}, {"public", "ic"}}
	pubs, err := cdcnative.CreatePublicationsSQL(mirror, tables, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pubs {
		exec(sc, p)
	}
	main, err := intransfer.ConnectReplication(ctx, src.DSN("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	slotCmd, _ := cdcnative.CreateSlotCommand(mirror)
	rs, err := main.Exec(ctx, slotCmd).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	c0, err := pgoutput.ParseLSN(string(rs[0].Rows[0][1]))
	if err != nil {
		t.Fatal(err)
	}
	_ = main.Close(ctx)

	for _, s := range cdcnative.ProgressDDL {
		exec(tc, s)
	}
	store := cdcnative.MirrorStore{MirrorID: mirror}
	isql, iargs := store.InsertSQL(cce.PostgresPosition(uint64(c0)), 1)
	exec(tc, isql, iargs...)
	var role string
	if err := tc.QueryRow(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}

	rc := src.Connect(t, "postgres") // the reader's session
	if err := cdcnative.PrepareSession(ctx, rc); err != nil {
		t.Fatal(err)
	}
	_, facts, err := intransfer.ReadSourceFacts(ctx, rc, intransfer.Selection{Tables: []string{"public.ia", "public.ib", "public.ic"}})
	if err != nil {
		t.Fatal(err)
	}
	ec := src.Connect(t, "postgres") // the writer of the marks

	recvConn, err := intransfer.ConnectReplication(ctx, src.DSN("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	rcv := intransfer.NewReceiver(recvConn)
	start, _ := cdcnative.StartCommand(mirror, uint64(c0))
	if err := rcv.Start(ctx, start); err != nil {
		t.Fatal(err)
	}
	cs := pgnative.New(rcv, cce.Hello{SourceID: "e2e"}, facts.TypeNamer())
	cs.HeartbeatEvery = 300 * time.Millisecond
	cs.SignalPrefix = cdcnative.Prefix
	var chunks, rowsIn, doneTables atomic.Int64
	var lvl cdcnative.LevelTracker
	merger := &cdcnative.Merger{OnLevel: lvl.Seen, In: cs, Mirror: mirror, Marks: cdcnative.PGEmitter{C: ec}, Chunks: &cdcnative.PGChunks{C: rc, Facts: facts}, ChunkRows: 150,
		OnChunk: func(table string, rows int, lk []string, last bool) {
			t.Logf("chunk %s rows=%d lastKey=%v last=%v", table, rows, lk, last)
			chunks.Add(1)
			rowsIn.Add(int64(rows))
			if last {
				doneTables.Add(1)
			}
		}}
	if err := merger.Start(ctx, []string{"public.ia", "public.ib", "public.ic"}); err != nil {
		t.Fatal(err)
	}
	ap := &applier.Applier{Planner: &applier.Planner{Tables: map[int]*applier.Table{}}, Store: store, Role: role, Term: 1}
	lp := &applier.Loop{A: ap, Conn: tc, Src: merger, MaxWait: 30 * time.Millisecond,
		OnStructure: func(st *cce.Structure) (*applier.Table, error) {
			tb, ch, err := intransfer.TargetTable(ctx, tc, st, st.Table.Schema, st.Table.Name)
			if err != nil {
				return nil, err
			}
			if ch.Path != applier.PathNet {
				return nil, fmt.Errorf("%s: path %v", st.Table, ch.Path)
			}
			tb.Lenient = true // the tables are being snapshotted
			return tb, nil
		}}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- lp.Run(runCtx) }()

	// the writer: changes of every kind, all the time, until the snapshot is complete
	wc := src.Connect(t, "postgres")
	stopW := make(chan struct{})
	wdone := make(chan struct{})
	var writes atomic.Int64
	go func() {
		defer close(wdone)
		r := rand.New(rand.NewSource(1))
		next := 10000
		for i := 0; ; i++ {
			select {
			case <-stopW:
				return
			default:
			}
			var sql string
			switch r.Intn(9) {
			case 0:
				sql = fmt.Sprintf("UPDATE public.ia SET v = 'w%d', tenant = tenant + 1 WHERE id = %d", i, 1+r.Intn(2500))
			case 1:
				sql = fmt.Sprintf("DELETE FROM public.ia WHERE id = %d", 1+r.Intn(2500))
			case 2:
				next++
				sql = fmt.Sprintf("INSERT INTO public.ia VALUES (%d, 1, 'new%d')", next, i)
			case 3:
				sql = fmt.Sprintf("UPDATE public.ib SET note = 'u%d' WHERE a = %d AND b = %d", i, r.Intn(50), 1+r.Intn(700))
			case 4:
				sql = fmt.Sprintf("UPDATE public.ib SET b = b + 100000 WHERE a = %d AND b = %d", r.Intn(50), 1+r.Intn(700))
			case 5:
				sql = fmt.Sprintf("UPDATE public.ic SET small = 'x%d' WHERE id = %d", i, 1+r.Intn(40)) // the big column is unchanged: it is not sent
			case 6:
				sql = fmt.Sprintf("DELETE FROM public.ic WHERE id = %d", 1+r.Intn(40))
			case 7:
				sql = fmt.Sprintf("INSERT INTO public.ic VALUES (%d, 'again', repeat('z', 9000)) ON CONFLICT DO NOTHING", 1+r.Intn(60))
			default:
				sql = fmt.Sprintf("UPDATE public.ia SET id = id + 50000 WHERE id = %d", 1+r.Intn(2500)) // a key change
			}
			if _, err := wc.Exec(ctx, sql); err == nil {
				writes.Add(1)
			}
			time.Sleep(time.Millisecond)
		}
	}()

	deadline := time.Now().Add(150 * time.Second)
	for doneTables.Load() < 3 && time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("the loop ended: %v", err)
		case <-time.After(200 * time.Millisecond):
		}
	}
	close(stopW)
	<-wdone
	t.Logf("snapshot: %d tables complete, %d chunks, %d rows carried by chunks, %d writes of the source during it", doneTables.Load(), chunks.Load(), rowsIn.Load(), writes.Load())
	if doneTables.Load() < 3 {
		t.Fatal("the snapshot did not complete")
	}

	state := func(c *pgx.Conn) string {
		var out string
		for _, q := range []string{
			"SELECT count(*) || ':' || coalesce(md5(string_agg(t::text, ',' ORDER BY id)), '') FROM public.ia t",
			"SELECT count(*) || ':' || coalesce(md5(string_agg(t::text, ',' ORDER BY a, b)), '') FROM public.ib t",
			"SELECT count(*) || ':' || coalesce(md5(string_agg(t::text, ',' ORDER BY id)), '') FROM public.ic t",
		} {
			var s string
			if err := c.QueryRow(ctx, q).Scan(&s); err != nil {
				t.Fatal(err)
			}
			out += s + " "
		}
		return out
	}
	qs := src.Connect(t, "postgres")
	qc := tgt.Connect(t, "postgres") // not the applier's session
	want := state(sc)
	var got string
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		select {
		case err := <-done:
			t.Fatalf("the loop ended: %v", err)
		default:
		}
		if got = state(qc); got == want {
			break
		}
	}
	if got != want {
		var lo, hi, n int64
		_ = qc.QueryRow(ctx, `SELECT coalesce(min(id),0), coalesce(max(id),0), count(*) FROM public.ia`).Scan(&lo, &hi, &n)
		t.Logf("target ia: min %d max %d count %d", lo, hi, n)
		t.Fatalf("the target differs from the source:\n source %s\n target %s", want, got)
	}
	var seq int64
	var ord []byte
	if err := tc.QueryRow(ctx, `SELECT commit_seq, "order" FROM kingres_mirror.progress WHERE mirror_id = $1`, mirror).Scan(&seq, &ord); err != nil {
		t.Fatal(err)
	}
	if seq == 0 || string(ord) <= string(cce.LSNOrder(uint64(c0))) {
		t.Errorf("the progress row did not move: seq %d order %x (start %x)", seq, ord, cce.LSNOrder(uint64(c0)))
	}
	t.Logf("equal after the snapshot; progress row seq %d", seq)
	// the cutover's level: a marker after the writers stopped; reached when the committed position passes it
	if _, err := cdcnative.SendLevel(ctx, cdcnative.PGEmitter{C: ec}, mirror, "n1"); err != nil {
		t.Fatal(err)
	}
	reached := false
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end) && !reached; time.Sleep(200 * time.Millisecond) {
		var pos string
		if err := qc.QueryRow(ctx, `SELECT position::text FROM kingres_mirror.progress WHERE mirror_id = $1`, mirror).Scan(&pos); err != nil {
			t.Fatal(err)
		}
		p, err := cdcnative.DecodePosition(pos)
		if err != nil {
			t.Fatal(err)
		}
		reached = lvl.Reached("n1", p)
	}
	if !reached {
		t.Error("the level marker was not reached by the committed position")
	}
	// the observer reads the slot (design section 11)
	slot, err := cdcnative.ReadSlot(ctx, qs, mirror)
	if err != nil || !slot.Exists || slot.Lost() || !slot.Active || slot.Current < slot.ConfirmedFlush {
		t.Fatalf("slot: %+v %v", slot, err)
	}
	ob, lag := cdcnative.Observe(slot, 20<<30, false)
	t.Logf("slot %+v, retained %d bytes, lag %d bytes", slot, ob.SlotRetainedBytes, lag)
	if ob.SlotRetainedBytes < 0 || lag < 0 {
		t.Errorf("observation: %+v lag %d", ob, lag)
	}
	if gone, err := cdcnative.ReadSlot(ctx, qs, 99); err != nil || gone.Exists || !gone.Lost() {
		t.Errorf("a slot that does not exist: %+v %v", gone, err)
	}
	var can bool
	if err := qs.QueryRow(ctx, cdcnative.CanEmitMessageQuery).Scan(&can); err != nil || !can {
		t.Errorf("the privilege query: %v %v", can, err)
	}
	rep := cdcnative.PGPreflight(facts, cdcnative.PreflightRequest{CanEmitMessage: can})
	if b, _ := rep.Blockers(); b != 0 {
		t.Errorf("the preflight of the test source: %+v", rep.Items)
	}
	cancel()
	<-done
}
