// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer_test

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The readings of a sequence (design 27.16, reviews F2, F3) against a real server: a fresh sequence, RESTART, setval with is_called false, a descending sequence, and
// a role that may not read the value (an error of that sequence, never "unused").
func TestReadSequenceOnARealServer(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	for _, q := range []string{
		`CREATE SCHEMA s9`,
		`CREATE SEQUENCE s9.fresh`,
		`CREATE SEQUENCE s9.restarted`, `ALTER SEQUENCE s9.restarted RESTART WITH 500`,
		`CREATE SEQUENCE s9.uncalled`, `SELECT setval('s9.uncalled', 7, false)`,
		`CREATE SEQUENCE s9.called`, `SELECT nextval('s9.called')`, `SELECT nextval('s9.called')`,
		`CREATE SEQUENCE s9.down INCREMENT BY -5 MINVALUE -1000 MAXVALUE -1 START WITH -1`, `SELECT nextval('s9.down')`, `SELECT nextval('s9.down')`,
		`CREATE ROLE seqblind LOGIN`, `GRANT USAGE ON SCHEMA s9 TO seqblind`,
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	read := func(names ...string) []livetransfer.SequenceState {
		sts, err := pgSequences(ctx, c, names)
		if err != nil {
			t.Fatal(err)
		}
		return sts
	}
	st := read("s9.fresh", "s9.restarted", "s9.uncalled", "s9.called", "s9.down", "s9.absent")
	for i, w := range []struct {
		called bool
		last   int64
		handed int64
		found  bool
	}{{false, 1, 0, true}, {false, 500, 499, true}, {false, 7, 6, true}, {true, 2, 2, true}, {true, -6, -6, true}, {false, 0, 0, false}} {
		g := st[i]
		if g.Err != nil || g.Found != w.found || g.Called != w.called || g.Last != w.last || (w.found && g.Handed() != w.handed) {
			t.Errorf("%s: %+v (want %+v)", g.Name, g, w)
		}
	}
	if st[4].Increment != -5 || st[4].Max != -1 || st[4].Min != -1000 {
		t.Errorf("a descending sequence: %+v", st[4])
	}
	// a descending sequence is ahead when it is lower: the wanted value is below what was handed out, by the margin
	if v, ok, err := livetransfer.WantedSequenceValue([]livetransfer.SequenceState{st[4]}); err != nil || !ok || v != -6-5*livetransfer.SequenceMargin {
		// the margin is held inside the limits of the sequence
		if err != nil || !ok || v != -1000 {
			t.Errorf("wanted value of a descending sequence: %d %v %v", v, ok, err)
		}
	}
	// a role without a privilege on the sequence: an error of that sequence, found, never unused
	if _, err := c.Exec(ctx, `SET SESSION AUTHORIZATION seqblind`); err != nil {
		t.Fatal(err)
	}
	blind := read("s9.called")
	if _, err := c.Exec(ctx, `RESET SESSION AUTHORIZATION`); err != nil {
		t.Fatal(err)
	}
	if !blind[0].Found || blind[0].Err == nil {
		t.Errorf("a sequence that cannot be read: %+v", blind[0])
	}
	if _, _, err := livetransfer.WantedSequenceValue(blind); err == nil {
		t.Error("an unreadable sequence gave a wanted value")
	}
}

// A push of tables that need a sequence, an enum type, a domain and an identity column in a schema that is not public: the support objects are made with their marker in
// one command before the tables, the sequences are found on the target and set ahead of the groups, never lowered, and an abandon that removes the tables removes what
// carries the marker and leaves what does not.
func TestSupportObjectsAndSequencesBetweenTwoRealServers(t *testing.T) {
	ctx := context.Background()
	certFile, keyFile, caFile := tlsAuthority(t, t.TempDir())
	src, tgt := pgtest.Start(t, nil), pgtest.Start(t, nil)
	withTLS(t, src, certFile, keyFile)
	for _, in := range []*pgtest.Instance{src, tgt} {
		if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE app"); err != nil {
			t.Fatal(err)
		}
	}
	srcApp, tgtApp := src.Connect(t, "app"), tgt.Connect(t, "app")
	for _, q := range []string{
		`CREATE SCHEMA app2`, `CREATE TYPE app2.mood AS ENUM ('ok', 'sad')`, `CREATE DOMAIN app2.code AS text CHECK (VALUE <> '')`, `CREATE SEQUENCE app2.ord_seq`,
		`CREATE TABLE app2.orders (id bigint PRIMARY KEY DEFAULT nextval('app2.ord_seq'), m app2.mood, c app2.code)`,
		`CREATE TABLE app2.ident (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, n text)`,
		`INSERT INTO app2.orders (m, c) SELECT 'ok', 'c' || g FROM generate_series(1, 50) g`,
		`INSERT INTO app2.ident (n) SELECT 'n' || g FROM generate_series(1, 20) g`,
	} {
		if _, err := srcApp.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var srcMajor, tgtMajor int
	_ = srcApp.QueryRow(ctx, "SELECT current_setting('server_version_num')::int / 10000").Scan(&srcMajor)
	_ = tgtApp.QueryRow(ctx, "SELECT current_setting('server_version_num')::int / 10000").Scan(&tgtMajor)
	mk := func(sql ...string) []livetransfer.Stmt {
		var out []livetransfer.Stmt
		for _, s := range sql {
			out = append(out, livetransfer.Stmt{SQL: s})
		}
		return out
	}
	sup := livetransfer.Support{Objects: []livetransfer.SupportObject{
		{Kind: livetransfer.KindSequence, Name: "app2.ord_seq", Owner: "", Stmts: mk("CREATE SCHEMA IF NOT EXISTS app2", "CREATE SEQUENCE app2.ord_seq")},
		{Kind: livetransfer.KindType, Name: "app2.mood", Stmts: mk("CREATE SCHEMA IF NOT EXISTS app2", "CREATE TYPE app2.mood AS ENUM ('ok', 'sad')")},
		{Kind: livetransfer.KindDomain, Name: "app2.code", Stmts: mk("CREATE SCHEMA IF NOT EXISTS app2", "CREATE DOMAIN app2.code AS text CHECK (VALUE <> '')")},
	}}
	tables := []livetransfer.Table{{Schema: "app2", Name: "orders", Kind: livetransfer.KindLocal, Group: 0}, {Schema: "app2", Name: "ident", Kind: livetransfer.KindLocal, Group: 0}}
	journal := &memJournal{}
	run := &livetransfer.OutRun{
		Identity: ident, Database: "app", Tables: tables, MapGroup: 0,
		Groups:   []livetransfer.GroupPlan{{Group: 0, Major: srcMajor, Endpoints: []livetransfer.Endpoint{{Host: "127.0.0.1", Port: src.Port}}}},
		Verifier: verifier(t, srcApp), Password: "xfer-pass", ValidUntil: time.Now().Add(24 * time.Hour), SyncWorkers: 2,
		RootCert: caFile, TargetMajor: tgtMajor, TargetSuper: true, MaxRetained: 1 << 30,
		Support: func() (livetransfer.Support, error) { return sup, nil },
		Structure: func(tb livetransfer.Table) ([]livetransfer.Stmt, error) {
			if tb.Name == "orders" {
				return mk("CREATE SCHEMA IF NOT EXISTS app2", "CREATE TABLE app2.orders (id bigint PRIMARY KEY DEFAULT nextval('app2.ord_seq'::regclass), m app2.mood, c app2.code)"), nil
			}
			return mk("CREATE SCHEMA IF NOT EXISTS app2", "CREATE TABLE app2.ident (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, n text)"), nil
		},
		Journal: journal, Source: pgSource{srcApp}, Target: pgTarget{tgtApp},
	}
	if err := run.Prepare(ctx); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	// the three support objects carry the marker of the transfer
	for _, so := range sup.Objects {
		found, comment, err := pgTarget{tgtApp}.Exists(ctx, so.Kind, so.Name)
		if err != nil {
			t.Fatal(err)
		}
		if so.Kind == livetransfer.KindTable {
			continue
		}
		var c *string
		q := "SELECT obj_description(to_regclass($1), 'pg_class')"
		if so.Kind != livetransfer.KindSequence {
			q = "SELECT obj_description(to_regtype($1), 'pg_type')"
		}
		if err := tgtApp.QueryRow(ctx, q, so.Name).Scan(&c); err != nil || c == nil || !ident.OwnsMarker(*c) {
			t.Errorf("%s %s: found %v %q %v", so.Kind, so.Name, found, comment, err)
		}
	}
	poll(t, "the copy", 60*time.Second, func() bool {
		st, err := run.Observe(ctx)
		return err == nil && !st.Copying
	})
	var n int
	if err := tgtApp.QueryRow(ctx, "SELECT count(*) FROM app2.orders").Scan(&n); err != nil || n != 50 {
		t.Fatalf("the orders on the target: %d %v", n, err)
	}
	// the sequences of the tables are found on the target: the one of the default and the one of the identity column
	names, err := pgTarget{tgtApp}.TableSequences(ctx, []string{"app2.orders", "app2.ident"})
	if err != nil || len(names) != 2 || names[0] != "app2.ident_id_seq" || names[1] != "app2.ord_seq" {
		t.Fatalf("%v %v", names, err)
	}
	res, err := run.SyncSequences(ctx)
	if err != nil || len(res.Results) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	for _, r := range res.Results {
		want := int64(50 + livetransfer.SequenceMargin)
		if r.Name == "app2.ident_id_seq" {
			want = 20 + livetransfer.SequenceMargin
		}
		if r.Outcome != livetransfer.SeqSet || r.Value != want {
			t.Errorf("%+v, want set to %d", r, want)
		}
	}
	var last int64
	if err := tgtApp.QueryRow(ctx, "SELECT last_value FROM app2.ord_seq").Scan(&last); err != nil || last != 50+livetransfer.SequenceMargin {
		t.Errorf("the sequence on the target: %d %v", last, err)
	}
	// a second setting moves nothing (a value is never lowered, and not raised without need); one that is ahead on the target stays
	if _, err := tgtApp.Exec(ctx, "SELECT setval('app2.ord_seq', 99999)"); err != nil {
		t.Fatal(err)
	}
	res, err = run.SyncSequences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.Results {
		if r.Outcome != livetransfer.SeqUnchanged {
			t.Errorf("second setting: %+v", r)
		}
	}
	if err := tgtApp.QueryRow(ctx, "SELECT last_value FROM app2.ord_seq").Scan(&last); err != nil || last != 99999 {
		t.Errorf("the sequence was lowered: %d %v", last, err)
	}
	// the abandon that removes the tables: the enum type lost its marker, so it is the one thing that stays
	if _, err := tgtApp.Exec(ctx, "COMMENT ON TYPE app2.mood IS NULL"); err != nil {
		t.Fatal(err)
	}
	rem, err := run.Teardown(ctx, livetransfer.TeardownOptions{RemoveTargetTables: true})
	if err != nil {
		t.Fatalf("abandon: %+v %v", rem, err)
	}
	for _, c := range []struct {
		q    string
		want int
	}{
		{"SELECT count(*) FROM pg_class WHERE relnamespace = 'app2'::regnamespace", 0}, // tables, the sequences and the indexes
		{"SELECT count(*) FROM pg_type WHERE typnamespace = 'app2'::regnamespace AND typname = 'code'", 0},
		{"SELECT count(*) FROM pg_type WHERE typnamespace = 'app2'::regnamespace AND typname = 'mood'", 1},
		{"SELECT count(*) FROM pg_subscription", 0},
	} {
		if err := tgtApp.QueryRow(ctx, c.q).Scan(&n); err != nil || n != c.want {
			t.Errorf("%s: %d (want %d) %v", c.q, n, c.want, err)
		}
	}
	left := map[string]string{}
	for _, o := range journal.objs {
		if o.Side == livetransfer.SideTarget {
			left[o.Kind+" "+o.Name] = o.State
		}
	}
	if left["type app2.mood"] != livetransfer.ObjLeft || left["domain app2.code"] != livetransfer.ObjDropped || left["sequence app2.ord_seq"] != livetransfer.ObjDropped ||
		left["table app2.orders"] != livetransfer.ObjDropped {
		t.Errorf("the journal: %v", left)
	}
	_ = rem
}
