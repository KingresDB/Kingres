// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// TestGeneratedColumnsOfAMirror runs the session of a native mirror (the production Open: facts, chunks, stream) over a table with a stored generated column and, on
// PostgreSQL 18 and later, a virtual one. With the publications of this release the stored value arrives, in the copy and in the stream; the virtual one is named as not
// carried. With publications that an older release made, the stored column is named as not carried too and the mirror goes on.
func TestGeneratedColumnsOfAMirror(t *testing.T) {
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
	var num int
	if err := sc.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&num); err != nil {
		t.Fatal(err)
	}
	major := num / 10000
	virtual := ""
	if major >= 18 {
		virtual = ", w int GENERATED ALWAYS AS (length(v) * 10) VIRTUAL NOT NULL"
	}
	for _, s := range cdcnative.ProgressDDL {
		exec(tc, s)
	}
	for i, tc2 := range []struct {
		name      string
		published bool
	}{{"new", major >= cdcnative.GeneratedPublishedMajor}, {"older", false}} {
		t.Run(tc2.name, func(t *testing.T) {
			mirror := int64(21 + i)
			table := "g_" + tc2.name
			q := "public." + table
			exec(sc, "CREATE TABLE "+q+" (id int PRIMARY KEY, v text, g int GENERATED ALWAYS AS (length(v)) STORED NOT NULL"+virtual+")")
			exec(sc, "INSERT INTO "+q+" (id, v) SELECT i, repeat('a', i) FROM generate_series(1, 20) i")
			pubs, err := cdcnative.CreatePublicationsSQL(mirror, [][2]string{{"public", table}}, nil, tc2.published)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range pubs {
				exec(sc, p)
			}
			// the target table, as the preparation of a mirror makes it
			published, err := intransfer.PublicationCarriesGenerated(ctx, sc, major, cdcnative.SlotName(mirror))
			if err != nil || published != tc2.published {
				t.Fatalf("published: %v %v", published, err)
			}
			sh, err := cdcnative.ReadShape(ctx, sc, "public", table)
			if err != nil {
				t.Fatal(err)
			}
			var lost []string
			if !tc2.published {
				lost = append(lost, "g")
			}
			if major >= 18 {
				lost = append(lost, "w")
			}
			if got := sh.MarkGenerated(published); !slices.Equal(got, lost) {
				t.Fatalf("not carried: %v, want %v", got, lost)
			}
			ddl, err := cdcnative.CreateTableSQL("public", table, sh, false)
			if err != nil {
				t.Fatal(err)
			}
			exec(tc, ddl)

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
			store := cdcnative.MirrorStore{MirrorID: mirror}
			isql, iargs := store.InsertSQL(cce.PostgresPosition(uint64(c0)), 1)
			exec(tc, isql, iargs...)
			var role string
			if err := tc.QueryRow(ctx, "SELECT current_user").Scan(&role); err != nil {
				t.Fatal(err)
			}
			runCtx, cancel := context.WithCancel(ctx)
			sess, err := cdcnative.Open(runCtx, cdcnative.Dialer{
				Query: func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, src.DSN("postgres")) },
				Replication: func(ctx context.Context) (*pgconn.PgConn, error) {
					return intransfer.ConnectReplication(ctx, src.DSN("postgres"))
				},
			}, cdcnative.SessionOptions{MirrorID: mirror, Tables: []string{q}, Copy: []string{q}, Start: cce.PostgresPosition(uint64(c0)), ChunkRows: 100, HeartbeatEvery: 200 * time.Millisecond})
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			var names []string
			for _, c := range lost {
				names = append(names, q+"."+c)
			}
			if !slices.Equal(sess.NotCarried, names) {
				t.Errorf("the session says %v, want %v", sess.NotCarried, names)
			}
			conn := tgt.Connect(t, "postgres")
			ap := &applier.Applier{Planner: &applier.Planner{Tables: map[int]*applier.Table{}}, Store: store, Role: role, Term: 1}
			lp := &applier.Loop{A: ap, Conn: conn, Src: sess.Merger, MaxWait: 30 * time.Millisecond,
				OnStructure: func(st *cce.Structure) (*applier.Table, error) {
					tb, _, err := intransfer.TargetTable(ctx, conn, st, st.Table.Schema, st.Table.Name)
					if err != nil {
						return nil, err
					}
					tb.Lenient = true
					return tb, nil
				}}
			done := make(chan error, 1)
			go func() { done <- lp.Run(runCtx) }()
			defer func() { cancel(); <-done; sess.Close() }()
			g := "g"
			if !tc2.published {
				g = "NULL::int"
			}
			cols := "id, v, " + g
			if major >= 18 {
				cols += ", NULL::int"
			}
			read := func(c *pgx.Conn, cols string) string {
				var s string
				if err := c.QueryRow(ctx, "SELECT coalesce(string_agg(ROW("+cols+")::text, ';' ORDER BY id), '') FROM "+q).Scan(&s); err != nil {
					t.Fatal(err)
				}
				return s
			}
			targetCols := "id, v, g"
			if major >= 18 {
				targetCols += ", w"
			}
			qc := tgt.Connect(t, "postgres")
			wait := func(what string) {
				t.Helper()
				var got, want string
				for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
					select {
					case err := <-done:
						done <- err
						t.Fatalf("%s: the loop ended: %v", what, err)
					default:
					}
					if got, want = read(qc, targetCols), read(sc, cols); got == want {
						return
					}
				}
				t.Fatalf("%s: the target differs\n source %s\n target %s", what, want, got)
			}
			wait("the copy")
			exec(sc, "INSERT INTO "+q+" (id, v) VALUES (100, 'stream')")
			exec(sc, "UPDATE "+q+" SET v = 'a longer value' WHERE id = 3")
			wait("the stream")
		})
	}
}
