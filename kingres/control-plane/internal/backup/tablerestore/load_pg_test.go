// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package tablerestore

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// A superuser that restores a table gets no default, generated column, constraint or index that reaches code of a role which is not a superuser: nothing of it runs, the
// report lists each with the statement that adds it, and the statements work for the table's owner. What reaches code of a superuser is restored, and a restore by
// another role makes everything.
func TestASuperusersTableRestoreLeavesOutCodeOfOtherRoles(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	admin := in.Connect(t, "postgres")
	exec := func(c *pgx.Conn, sql ...string) {
		t.Helper()
		for _, q := range sql {
			if _, err := c.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	exec(admin, `CREATE ROLE code_u`, `CREATE DATABASE src`, `CREATE DATABASE dst`)
	src, dst := in.Connect(t, "src"), in.Connect(t, "dst")
	// the functions of code_u count their runs in a sequence, which no rollback takes back
	code := []string{`CREATE SEQUENCE public.ran`, `GRANT USAGE, SELECT ON SEQUENCE public.ran TO PUBLIC`, `CREATE SCHEMA s AUTHORIZATION code_u`,
		`CREATE FUNCTION public.admin_ok(x int) RETURNS boolean LANGUAGE plpgsql IMMUTABLE AS $$BEGIN RETURN x >= 0; END$$`,
		`SET ROLE code_u`}
	for _, f := range []string{"f_def(x int) RETURNS int", "f_gen(x int) RETURNS int", "f_chk(x int) RETURNS boolean", "f_idx(x int) RETURNS int", "f_pred(x int) RETURNS boolean",
		"f_dom(x int) RETURNS boolean"} {
		body := "x"
		if strings.HasSuffix(f, "boolean") {
			body = "x IS NOT NULL"
		}
		code = append(code, `CREATE FUNCTION s.`+f+` LANGUAGE plpgsql IMMUTABLE AS $$BEGIN PERFORM nextval('public.ran'); RETURN `+body+`; END$$`)
	}
	code = append(code, `CREATE DOMAIN s.num AS int CHECK (s.f_dom(VALUE))`, `RESET ROLE`)
	exec(src, code...)
	exec(dst, code...)
	exec(src, `CREATE TABLE s.t (id int, a int DEFAULT s.f_def(1), g int GENERATED ALWAYS AS (s.f_gen(1) + id) STORED, n s.num, ok int,
			CONSTRAINT good CHECK (public.admin_ok(ok)), CONSTRAINT bad CHECK (s.f_chk(id)), CONSTRAINT one UNIQUE (id))`,
		`CREATE INDEX by_code ON s.t (s.f_idx(id))`, `CREATE INDEX part ON s.t (ok) WHERE s.f_pred(ok)`, `CREATE INDEX plain ON s.t (ok)`,
		`ALTER TABLE s.t OWNER TO code_u`, `INSERT INTO s.t (id, a, n, ok) SELECT i, i, i, i FROM generate_series(1, 20) i`)
	ran := func() bool {
		t.Helper()
		var called bool
		if err := dst.QueryRow(ctx, `SELECT is_called FROM public.ran`).Scan(&called); err != nil {
			t.Fatal(err)
		}
		return called
	}
	text := func(sql string) string {
		t.Helper()
		var s string
		if err := dst.QueryRow(ctx, sql).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	const shape = `SELECT concat_ws('; ',
		(SELECT string_agg(format_type(atttypid, atttypmod) || ' ' || attgenerated::text, ',' ORDER BY attnum) FROM pg_attribute WHERE attrelid = $T AND attnum > 0 AND NOT attisdropped),
		(SELECT count(*) FROM pg_attrdef WHERE adrelid = $T),
		(SELECT string_agg(conname, ',' ORDER BY conname) FROM pg_constraint WHERE conrelid = $T AND contype <> 'n'),
		(SELECT string_agg(c.relname, ',' ORDER BY c.relname) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = $T))`
	of := func(table string) string { return strings.ReplaceAll(shape, "$T", "'"+table+"'::regclass") }

	rep, _, err := Table(ctx, src, dst, Object{"s", "t"}, Object{"s", "back"})
	if err != nil {
		t.Fatal(err)
	}
	if ran() {
		t.Fatal("a function of code_u ran")
	}
	if got, want := text(of("s.back")), "integer ,integer ,integer ,integer ,integer ; 0; back_good,back_one; back_one,back_plain"; got != want {
		t.Fatalf("the restored table: %q, want %q", got, want)
	}
	if got := text(`SELECT concat_ws(',', count(*), sum(g), sum(a), sum(n)) FROM s.back`); got != "20,230,210,210" {
		t.Fatalf("the rows: %s", got)
	}
	if len(rep.LeftOut) != 6 || rep.Constraints != 2 || rep.Indexes != 1 {
		t.Fatalf("%d constraints, %d indexes, left out: %q", rep.Constraints, rep.Indexes, rep.LeftOut)
	}
	all := strings.Join(rep.LeftOut, "\n")
	for _, want := range []string{"the domain s.num of column n", "the default of column a", "the generated expression of column g", "the constraint bad", "the index by_code",
		"the index part", "f_chk(integer)", `OWNER TO "code_u"`} {
		if !strings.Contains(all, want) {
			t.Errorf("the report lacks %q:\n%s", want, all)
		}
	}
	// the statements of the report, run by the owner of the table
	exec(dst, `ALTER TABLE s.back OWNER TO code_u`, `SET ROLE code_u`)
	for _, l := range rep.LeftOut {
		if _, stmt, ok := strings.Cut(l, "and run as that role: "); ok {
			exec(dst, stmt)
		}
	}
	exec(dst, `RESET ROLE`)
	if got, want := text(of("s.back")), "integer ,integer ,integer ,integer ,integer s; 2; back_bad,back_good,back_one; back_by_code,back_one,back_part,back_plain"; got != want {
		t.Fatalf("after the statements: %q, want %q", got, want)
	}

	// another role restores as before: everything is made
	exec(dst, `SET ROLE code_u`)
	rep, _, err = Table(ctx, src, dst, Object{"s", "t"}, Object{"s", "own"})
	exec(dst, `RESET ROLE`)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.LeftOut) != 0 || rep.Constraints != 3 || rep.Indexes != 3 {
		t.Fatalf("%d constraints, %d indexes, left out: %q", rep.Constraints, rep.Indexes, rep.LeftOut)
	}
	if got := text(of("s.own")); !strings.HasPrefix(got, "integer ,integer ,integer s,s.num ,integer ; 2; own_bad,own_good,own_one;") {
		t.Fatalf("the table of the other role: %q", got)
	}
}
