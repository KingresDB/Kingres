// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// The net-effect plan of the applier writes an update as a delete of the key and an insert of the row (the router refuses UPDATE ... FROM unnest). This trial
// shows, on a cluster of three servers, what that changes on the target and that the applier's choice of path handles each case (coordinator's conditions on the
// net-effect plan): a foreign key with an action, user triggers, a column the stream does not carry, a swap of unique values, an exclusion constraint, a
// partitioned table with a default partition, the columnar and ledger tables. Every case runs the plan of internal/applier with both paths where the paths differ.

func nsTable(name string, path applier.Path, cols ...string) *applier.Table {
	st := &cce.Structure{ID: 1, Table: cce.TableName{Schema: "public", Name: name}}
	var types []string
	for i, c := range cols {
		f := strings.Fields(c) // "name type [key]"
		col := cce.Column{Name: f[0], Ordinal: i + 1}
		if len(f) > 2 && f[2] == "key" {
			col.KeyOrdinal = 1
		}
		st.Columns = append(st.Columns, col)
		types = append(types, f[1])
	}
	return &applier.Table{Structure: st, Schema: "public", Name: name, Types: types, Path: path}
}

func nsRow(vals ...string) cce.Row {
	var r cce.Row
	for _, v := range vals {
		switch v {
		case "?":
			r = append(r, cce.U)
		case "NULL":
			r = append(r, cce.N)
		default:
			r = append(r, cce.T(v))
		}
	}
	return r
}

func nsTxn(evs ...cce.Event) *cce.Txn {
	for i := range evs {
		evs[i].Ord, evs[i].StructureID = i, 1
	}
	return &cce.Txn{Events: evs, Final: true}
}

// nsApply plans the transactions and runs the statements in one transaction, the way the applier does (a pipeline in one cluster transaction).
func nsApply(ctx context.Context, t *testing.T, conn *pgx.Conn, tb *applier.Table, txns ...*cce.Txn) error {
	t.Helper()
	p := &applier.Planner{Tables: map[int]*applier.Table{1: tb}}
	stmts, err := p.Plan(txns)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "BEGIN"); err != nil {
		return err
	}
	for _, s := range stmts {
		tag, err := conn.Exec(ctx, s.SQL, s.Args...)
		if err != nil {
			_, _ = conn.Exec(ctx, "ROLLBACK")
			return err
		}
		if s.Rows >= 0 && tag.RowsAffected() != s.Rows {
			_, _ = conn.Exec(ctx, "ROLLBACK")
			return &pgconn.PgError{Code: "P0002", Message: "row_missing: " + s.SQL}
		}
	}
	_, err = conn.Exec(ctx, "COMMIT")
	return err
}

func TestApplierNetEffectSafety(t *testing.T) {
	c := clustertest.FormTLS(t, 3, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "nsdb", "sharding": map[string]any{"enabled": true, "bucketCount": 12}, "ledger": map[string]any{"mode": "optIn"}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	_ = leader
	for _, n := range c.Nodes {
		n.Login(clustertest.AdminUser, clustertest.AdminPass)
	}
	ctx := context.Background()
	conn := c.Nodes[0].ServicePG("nsdb")
	x := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	count := func(sql string) int {
		t.Helper()
		var n int
		if err := conn.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	upd := func(id, a string) *cce.Txn {
		return nsTxn(cce.Event{Op: cce.OpUpdate, After: nsRow(id, a)})
	}

	// 1. a foreign key with an action: a net-effect update of the parent deletes the children; the rowwise path (the choice for a referenced table) keeps them
	x("create table public.par (id bigint primary key, a text)")
	x("create table public.chi (id bigint primary key, par_id bigint references public.par (id) on delete cascade)")
	x("insert into public.par values (1, 'x'), (2, 'y')")
	x("insert into public.chi values (10, 1), (20, 2)")
	if got := applier.ChoosePath(applier.TargetFacts{ReferencedByForeignKey: true}); got.Path != applier.PathRowwise {
		t.Fatalf("a referenced table must be rowwise: %+v", got)
	}
	if err := nsApply(ctx, t, conn, nsTable("par", applier.PathRowwise, "id bigint key", "a text"), upd("1", "x2")); err != nil {
		t.Fatalf("1. rowwise update of the parent: %v", err)
	}
	t.Logf("1. rowwise update of a referenced parent: children left %d (wanted 2), parent a=%s", count("select count(*) from public.chi"), func() string {
		var s string
		_ = conn.QueryRow(ctx, "select a from public.par where id = 1").Scan(&s)
		return s
	}())
	if count("select count(*) from public.chi") != 2 {
		t.Errorf("1. the rowwise path lost children")
	}
	_ = nsApply(ctx, t, conn, nsTable("par", applier.PathNet, "id bigint key", "a text"), upd("2", "y2"))
	left := count("select count(*) from public.chi")
	t.Logf("1. HAZARD shown: the net-effect path on a referenced parent leaves %d children (2 before): the cascade deleted one. The preflight must never choose it for such a table", left)
	if left == 2 {
		t.Errorf("1. expected the net path to show the cascade; the premise of the rule is not demonstrated")
	}
	// no foreign key exists during the stream of a transfer: they are made at the cutover (design section 11); the rule above is for a mirror, where keys may exist

	// 2. triggers
	x("create table public.trg (id bigint primary key, a text)")
	x("create table public.trg_log (op text)")
	x("create function public.trg_f() returns trigger language plpgsql as $$ begin insert into public.trg_log values (TG_OP); return coalesce(NEW, OLD); end $$")
	x("create trigger trg_all after insert or update or delete on public.trg for each row execute function public.trg_f()")
	x("insert into public.trg values (1, 'a')")
	x("truncate public.trg_log")
	_ = nsApply(ctx, t, conn, nsTable("trg", applier.PathRowwise, "id bigint key", "a text"), upd("1", "b"))
	rw := count("select count(*) from public.trg_log where op = 'UPDATE'")
	x("truncate public.trg_log")
	_ = nsApply(ctx, t, conn, nsTable("trg", applier.PathNet, "id bigint key", "a text"), upd("1", "c"))
	t.Logf("2. a table with a user trigger: rowwise fires UPDATE %d time(s); net fires DELETE %d and INSERT %d and UPDATE %d", rw,
		count("select count(*) from public.trg_log where op = 'DELETE'"), count("select count(*) from public.trg_log where op = 'INSERT'"), count("select count(*) from public.trg_log where op = 'UPDATE'"))
	if rw != 1 || count("select count(*) from public.trg_log where op = 'UPDATE'") != 0 {
		t.Errorf("2. the paths do not differ as the rule says")
	}
	if got := applier.ChoosePath(applier.TargetFacts{HasUserTriggers: true}); got.Path != applier.PathRowwise {
		t.Errorf("2. a table with user triggers must be rowwise")
	}

	// 2b. the mirror guard of phase 25: a BEFORE ROW trigger that only tests who writes; it must not stop the net path for the applier's role and must refuse another role
	x("create table public.gd (id bigint primary key, a text)")
	x("create function public.gd_f() returns trigger language plpgsql as $$ begin if current_user::text <> TG_ARGV[0] then raise exception 'guard' using errcode = '42501'; end if; return coalesce(NEW, OLD); end $$")
	x("create trigger kingres_mirror_guard before insert or update or delete on public.gd for each row execute function public.gd_f('kingresd')")
	x("insert into public.gd values (1, 'a')")
	if !applier.IsGuardTrigger("kingres_mirror_guard") {
		t.Errorf("2b. the guard is not recognised by name")
	}
	if err := nsApply(ctx, t, conn, nsTable("gd", applier.PathNet, "id bigint key", "a text"), upd("1", "b")); err != nil {
		t.Errorf("2b. the net path under the guard, as the applier's role: %v", err)
	} else {
		t.Logf("2b. the mirror guard (a BEFORE ROW trigger testing current_user) lets the net path through for the applier's role")
	}
	x("create role gd_other")
	x("grant all on public.gd to gd_other")
	_, gerr := conn.Exec(ctx, "set role gd_other")
	if gerr == nil {
		_, gerr = conn.Exec(ctx, "update public.gd set a = 'z' where id = 1")
		_, _ = conn.Exec(ctx, "reset role")
	}
	t.Logf("2b. the same guard against another role: %v", gerr)
	if gerr == nil {
		t.Errorf("2b. the guard must refuse another role")
	}

	// 4. columns the stream does not carry: generated, identity, default, and a column added on the target
	x("create table public.cols (id bigint primary key, a text, g text generated always as (upper(a)) stored, i bigint generated always as identity, d text default 'dflt', extra text)")
	x("insert into public.cols (id, a, extra) values (1, 'a', 'keepme')")
	var idv int64
	_ = conn.QueryRow(ctx, "select i from public.cols where id = 1").Scan(&idv)
	// the stream carries id, a, g (generated: never written), i (identity: written with OVERRIDING SYSTEM VALUE with the value the source has), d
	cs := func(path applier.Path) *applier.Table {
		tb := nsTable("cols", path, "id bigint key", "a text", "g text", "i bigint", "d text")
		tb.Structure.Columns[2].Generated = true
		tb.Structure.Columns[3].IdentityAlways = true
		return tb
	}
	if err := nsApply(ctx, t, conn, cs(applier.PathNet), nsTxn(cce.Event{Op: cce.OpUpdate, After: nsRow("1", "z", "Z", "7", "d2")})); err != nil {
		t.Fatalf("4. net: %v", err)
	}
	var g, d, extra string
	var iv int64
	_ = conn.QueryRow(ctx, "select g, i, d, coalesce(extra, 'NULL') from public.cols where id = 1").Scan(&g, &iv, &d, &extra)
	t.Logf("4. net update: generated recomputed g=%s, identity i=%d (carried), d=%s, extra column (not in the stream)=%s (was keepme): the net path resets it", g, iv, d, extra)
	if g != "Z" || iv != 7 || d != "d2" || extra != "NULL" {
		t.Errorf("4. unexpected row after the net path: %s %d %s %s", g, iv, d, extra)
	}
	x("update public.cols set extra = 'keepme' where id = 1")
	if err := nsApply(ctx, t, conn, cs(applier.PathRowwise), nsTxn(cce.Event{Op: cce.OpUpdate, After: nsRow("1", "y", "Y", "7", "d3")})); err != nil {
		t.Fatalf("4. rowwise: %v", err)
	}
	_ = conn.QueryRow(ctx, "select g, d, extra from public.cols where id = 1").Scan(&g, &d, &extra)
	t.Logf("4. rowwise update: g=%s d=%s extra=%s (kept)", g, d, extra)
	if extra != "keepme" || g != "Y" {
		t.Errorf("4. the rowwise path must keep the extra column and recompute the generated one")
	}
	if got := applier.ChoosePath(applier.TargetFacts{ExtraColumns: true}); got.Path != applier.PathRowwise {
		t.Errorf("4. a table with a column the stream does not carry must be rowwise")
	}

	// 5. a swap of unique values inside one group, an exclusion constraint, a deferrable unique
	x("create table public.uq (id bigint primary key, u text unique)")
	x("create table public.ex (id bigint primary key, u int, exclude using btree (u with =))")
	x("create table public.dq (id bigint primary key, u text, constraint dq_u unique (u) deferrable initially deferred)")
	x("insert into public.uq values (1, 'a'), (2, 'b')")
	x("insert into public.ex values (1, 10), (2, 20)")
	x("insert into public.dq values (1, 'a'), (2, 'b')")
	swap := nsTxn(cce.Event{Op: cce.OpUpdate, After: nsRow("1", "b")}, cce.Event{Op: cce.OpUpdate, After: nsRow("2", "a")})
	if err := nsApply(ctx, t, conn, nsTable("uq", applier.PathNet, "id bigint key", "u text"), swap); err != nil {
		t.Errorf("5. net path, swap of unique values: %v", err)
	} else {
		t.Logf("5. net path: a swap of unique values in one group is applied (all deletes run before the inserts)")
	}
	x("delete from public.uq")
	x("insert into public.uq values (1, 'a'), (2, 'b')")
	err := nsApply(ctx, t, conn, nsTable("uq", applier.PathRowwise, "id bigint key", "u text"), swap)
	var pe *pgconn.PgError
	if err == nil {
		t.Logf("5. rowwise path: the swap went through")
	} else if ok := asPg(err, &pe); ok {
		t.Logf("5. rowwise path: a swap of unique values in one group stops the stream loudly (SQLSTATE %s); one-row updates cannot do what the source did in one statement", pe.Code)
	}
	exSwap := nsTxn(cce.Event{Op: cce.OpUpdate, After: nsRow("1", "20")}, cce.Event{Op: cce.OpUpdate, After: nsRow("2", "10")})
	if err := nsApply(ctx, t, conn, nsTable("ex", applier.PathNet, "id bigint key", "u int"), exSwap); err != nil {
		t.Errorf("5. net path, exclusion constraint: %v", err)
	} else {
		t.Logf("5. net path: a swap under an exclusion constraint is applied")
	}
	if err := nsApply(ctx, t, conn, nsTable("dq", applier.PathRowwise, "id bigint key", "u text"), swap); err != nil {
		t.Logf("5. rowwise path on a deferrable unique constraint: %v", err)
	} else {
		t.Logf("5. rowwise path on a deferrable (initially deferred) unique constraint: the swap is applied")
	}

	// 3. partitioned table with a default partition, columnar and ledger tables
	x("create table public.pt (id bigint, ts int, v text, primary key (id, ts)) partition by range (ts)")
	x("create table public.pt1 partition of public.pt for values from (0) to (100)")
	x("create table public.ptd partition of public.pt default")
	x("insert into public.pt values (1, 5, 'a'), (2, 500, 'b')")
	ptTable := nsTable("pt", applier.PathNet, "id bigint key", "ts int", "v text")
	if err := nsApply(ctx, t, conn, ptTable, nsTxn(cce.Event{Op: cce.OpUpdate, After: nsRow("1", "5", "A")}, cce.Event{Op: cce.OpUpdate, After: nsRow("2", "500", "B")})); err != nil {
		t.Logf("3. partitioned table through the parent (key id only; the primary key is (id, ts)): %v", err)
	} else {
		t.Logf("3. partitioned table (range partition and default partition) through the parent: net path applied, rows %d", count("select count(*) from public.pt"))
	}
	x("create table public.colm (id bigint, v text) using columnar")
	x("insert into public.colm values (1, 'a')")
	_, uerr := conn.Exec(ctx, "update public.colm set v = 'b' where id = 1")
	_, derr := conn.Exec(ctx, "delete from public.colm where id = 1")
	t.Logf("3. columnar table: UPDATE -> %v; DELETE -> %v", uerr, derr)
	if uerr == nil || derr == nil {
		t.Errorf("3. a columnar table is expected to refuse UPDATE and DELETE")
	}
	if got := applier.ChoosePath(applier.TargetFacts{AppendOnly: true}); !got.Refused {
		t.Errorf("3. an append-only table must be refused for updates")
	}

	// 3b. a distributed table with a composite key: the router must accept the delete by a disjunction of key parts, and the plan by net effect keeps the rows exact
	x("create table public.dk (a bigint, b int, v text, primary key (a, b))")
	task := func(method, path string, body any) {
		t.Helper()
		out := leader.Expect(202, method, path, body)
		if res := leader.WaitTaskDone(clustertest.TaskID(out), 4*time.Minute); res["state"] != "done" {
			t.Fatalf("%s %s: %v", method, path, res["error"])
		}
	}
	task("PUT", "/databases/nsdb/schemas/public/tables/dk/distribution", map[string]any{"method": "hash", "distributionColumn": "a"})
	x("insert into public.dk select g, g % 3, 'v' from generate_series(1, 30) g")
	dk := nsTable("dk", applier.PathNet, "a bigint key", "b int", "v text")
	dk.Structure.Columns[1].KeyOrdinal = 2
	var dev []cce.Event
	for g := 1; g <= 30; g += 3 {
		dev = append(dev, cce.Event{Op: cce.OpUpdate, After: nsRow(strconv.Itoa(g), strconv.Itoa(g%3), "changed")})
	}
	dev = append(dev, cce.Event{Op: cce.OpDelete, Before: nsRow("2", "2", "v")})
	if err := nsApply(ctx, t, conn, dk, nsTxn(dev...)); err != nil {
		t.Errorf("3b. distributed table, composite key: %v", err)
	} else {
		t.Logf("3b. distributed table with a composite key: net path applied: rows %d (29 wanted), changed %d (10 wanted)", count("select count(*) from public.dk"), count("select count(*) from public.dk where v = 'changed'"))
		if count("select count(*) from public.dk") != 29 || count("select count(*) from public.dk where v = 'changed'") != 10 {
			t.Errorf("3b. the rows differ from the model")
		}
	}
	// 3b2. a distributed table with a single-column key: the delete of a run of keys by ANY of a typed array of the text values
	x("create table public.dsk (id bigint primary key, v text)")
	task("PUT", "/databases/nsdb/schemas/public/tables/dsk/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
	x("insert into public.dsk select g, 'v' from generate_series(1, 40) g")
	var sev []cce.Event
	for g := 1; g <= 10; g++ {
		sev = append(sev, cce.Event{Op: cce.OpUpdate, After: nsRow(strconv.Itoa(g), "changed")})
	}
	for g := 11; g <= 15; g++ {
		sev = append(sev, cce.Event{Op: cce.OpDelete, Before: nsRow(strconv.Itoa(g), "v")})
	}
	if err := nsApply(ctx, t, conn, nsTable("dsk", applier.PathNet, "id bigint key", "v text"), nsTxn(sev...)); err != nil {
		t.Errorf("3b2. distributed table, single key: %v", err)
	} else {
		t.Logf("3b2. distributed table, single-column key: net path applied: rows %d (35 wanted), changed %d (10 wanted)", count("select count(*) from public.dsk"), count("select count(*) from public.dsk where v = 'changed'"))
	}
	// 3c. a ledger table: both forms work on the table; the applier's choice is rowwise (the ledger would record a delete and an insert)
	x("create table public.led (id bigint primary key, v text)")
	leader.Expect(200, "PUT", "/databases/nsdb/schemas/public/tables/led/ledger", map[string]any{"mode": "updatable"})
	x("insert into public.led values (1, 'a')")
	ln0 := count("select count(*) from kingres.ledger_entry")
	_, lerr := conn.Exec(ctx, "update public.led set v = 'b' where id = 1")
	ln1 := count("select count(*) from kingres.ledger_entry")
	nerr := nsApply(ctx, t, conn, nsTable("led", applier.PathNet, "id bigint key", "v text"), upd("1", "c"))
	ln2 := count("select count(*) from kingres.ledger_entry")
	t.Logf("3c. ledger table (updatable): UPDATE -> %v, ledger entries %d -> %d; the net path -> %v, entries %d -> %d", lerr, ln0, ln1, nerr, ln1, ln2)

	// 6. system columns: a delete and an insert change them (the rule says where KingresDB reads them)
	x("create table public.sys (id bigint primary key, a text)")
	x("insert into public.sys values (1, 'a')")
	var ctid1, ctid2 string
	_ = conn.QueryRow(ctx, "select ctid::text from public.sys where id = 1").Scan(&ctid1)
	_ = nsApply(ctx, t, conn, nsTable("sys", applier.PathNet, "id bigint key", "a text"), upd("1", "b"))
	_ = conn.QueryRow(ctx, "select ctid::text from public.sys where id = 1").Scan(&ctid2)
	t.Logf("6. ctid before %s after the net update %s (an UPDATE also moves the row version in PostgreSQL)", ctid1, ctid2)
}

func asPg(err error, pe **pgconn.PgError) bool {
	for e := err; e != nil; {
		if p, ok := e.(*pgconn.PgError); ok {
			*pe = p
			return true
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		e = u.Unwrap()
	}
	return false
}
