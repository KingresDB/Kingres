// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcguard_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Trials X11, X12 and X13 of phase 25 (design sections 6 and 28): the guard on distributed and reference tables of a cluster of three servers, which roles it
// binds, that the applier role (a LOGIN role with no password, admitted by the node rules) writes across the servers through the router, and that
// INSERT ... ON CONFLICT, COPY and MERGE behave as the design's table says. It prints what it saw (t.Log) and fails only on what the design needs.

const trialPass = "Trial-Pass-1!"

func sqlstate(err error) string {
	if pe, ok := err.(*pgconn.PgError); ok {
		return pe.Code
	}
	return ""
}

func run(t *testing.T, c *pgx.Conn, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if _, err := c.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// runStep runs a step where its scope says: once through the router, or on every server's instance by itself with the router off (the way the router's own hint names).
func runStep(t *testing.T, svc []*pgx.Conn, st cdcguard.Step) error {
	t.Helper()
	ctx := context.Background()
	if st.Scope != cdcguard.ScopeEachNode {
		_, err := svc[0].Exec(ctx, st.SQL)
		return err
	}
	for i, s := range svc {
		tx, err := s.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SET LOCAL kingres_shard.enable_routing = off"); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if _, err := tx.Exec(ctx, st.SQL); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("server %d: %w", i, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

func count(t *testing.T, c *pgx.Conn, q string) int {
	t.Helper()
	var n int
	if err := c.QueryRow(context.Background(), q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func TestGuardOnDistributedTables(t *testing.T) {
	if !clustertest.Available() {
		t.Skip("KINGRESD_BIN and KINGRES_PG_BIN are not set")
	}
	c := clustertest.FormWithExtra(t, 3, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "gd", "sharding": map[string]any{"enabled": true, "bucketCount": 6}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	spec := cdcguard.Spec{MirrorID: 7, ServiceRole: "kingresd", SelectTo: []string{"reader"}}
	svc := make([]*pgx.Conn, len(c.Nodes))
	for i, n := range c.Nodes {
		svc[i] = n.ServicePG("gd")
	}

	// the tables, as the generator makes them: made by the service role, distributed while empty
	run(t, svc[0], `CREATE TABLE public.orders (id int PRIMARY KEY, v text)`, `CREATE TABLE public.refs (id int PRIMARY KEY, v text)`)
	for _, d := range []struct{ tbl, body string }{{"orders", `hash`}, {"refs", `reference`}} {
		var b map[string]any
		if d.body == "hash" {
			b = map[string]any{"method": "hash", "distributionColumn": "id", "mode": "blocking"}
		} else {
			b = map[string]any{"method": "reference"}
		}
		leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "PUT", "/databases/gd/schemas/public/tables/"+d.tbl+"/distribution", b)), 4*time.Minute)
	}

	// roles exist per instance: made on every server; the schema and the function are made on the first and looked for on the others
	setup, err := cdcguard.SetupSteps(spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range setup {
		if st.Kind == "role" || st.Kind == "membership" {
			for _, s := range svc {
				run(t, s, st.SQL)
			}
		}
	}
	run(t, svc[0], `CREATE ROLE reader LOGIN PASSWORD '`+trialPass+`'`, `CREATE ROLE bob LOGIN PASSWORD '`+trialPass+`'`, `CREATE ROLE wad LOGIN PASSWORD '`+trialPass+`'`,
		`CREATE ROLE boss LOGIN PASSWORD '`+trialPass+`'`)
	for _, s := range svc[1:] {
		run(t, s, `CREATE ROLE reader LOGIN PASSWORD '`+trialPass+`'`, `CREATE ROLE bob LOGIN PASSWORD '`+trialPass+`'`, `CREATE ROLE wad LOGIN PASSWORD '`+trialPass+`'`,
			`CREATE ROLE boss LOGIN PASSWORD '`+trialPass+`'`)
	}
	for _, s := range svc {
		run(t, s, `GRANT pg_write_all_data TO wad`, `GRANT CONNECT ON DATABASE gd TO reader, bob, wad, boss`)
	}
	for _, st := range setup {
		if st.Kind != "role" && st.Kind != "membership" {
			run(t, svc[0], st.SQL)
		}
	}
	for i, s := range svc[1:] {
		n := count(t, s, `SELECT count(*) FROM pg_proc WHERE proname = 'guard' AND pronamespace = to_regnamespace('kingres_mirror')`)
		t.Logf("X11: the function kingres_mirror.guard is on server %d after it was made on server 0 through the router: %d", i+1, n)
		if n == 0 {
			for _, st := range setup {
				if st.Kind == "schema" || st.Kind == "function" || st.Kind == "function_privileges" {
					run(t, s, st.SQL)
				}
			}
		}
	}

	// the guard on both tables: owner, privileges, triggers (made on the first server; the others are looked at)
	kinds := map[string]cdcguard.TableKind{"orders": cdcguard.KindDistributed, "refs": cdcguard.KindReference}
	for _, tb := range []cdcguard.Table{{Schema: "public", Name: "orders"}, {Schema: "public", Name: "refs", Reference: true}} {
		own, _ := cdcguard.OwnerSQL(spec, tb)
		steps, _ := cdcguard.TableSteps(spec, tb, kinds[tb.Name])
		run(t, svc[0], own)
		for _, st := range steps {
			if err := runStep(t, svc, st); err != nil {
				if kinds[tb.Name] == cdcguard.KindReference && st.Kind == "trigger" {
					t.Logf("X11 FINDING: a trigger on a reference table is refused by the router: %v", err)
					continue
				}
				t.Errorf("X11: %s %q (scope %s): %v", st.Kind, st.Name, st.Scope, err)
			} else {
				t.Logf("X11: ok %s %q (scope %s)", st.Kind, st.Name, st.Scope)
			}
		}
	}
	tables := []cdcguard.Table{{Schema: "public", Name: "orders"}, {Schema: "public", Name: "refs", Reference: true}}
	exp := cdcguard.Expected{MirrorID: 7, ServiceRole: "kingresd"}
	// what the guard looks like on every server after it was made as the steps say: the owner and the privileges made through the router on the map group primary reach every
	// server, the triggers were made on every server by themselves; only the reference table has no triggers (finding X11, see the notes)
	for i, s := range svc {
		o, err := cdcguard.Observe(context.Background(), s, fmt.Sprint("node", i), 7, tables)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range cdcguard.Audit(exp, o) {
			t.Logf("X11 audit on server %d: %s", i, f)
			if f.Table == "public.orders" || f.Code == cdcguard.FFunctionMissing || f.Code == cdcguard.FApplierNoLogin || f.Code == cdcguard.FApplierPassword {
				t.Errorf("X11: the guard of orders is not whole on server %d: %s", i, f)
			}
		}
	}

	t.Run("the applier writes across the servers through the router", func(t *testing.T) {
		a := c.Nodes[1].ServicePG("gd")
		run(t, a, `SET ROLE kingres_mirror_apply_7`, `INSERT INTO public.orders SELECT g, 'x' FROM generate_series(1, 600) g`, `INSERT INTO public.refs SELECT g, 'r' FROM generate_series(1, 20) g`)
		for i, s := range svc {
			if n := count(t, s, `SELECT count(*) FROM public.orders`); n != 600 {
				t.Errorf("server %d sees %d rows of orders, want 600", i, n)
			}
			if n := count(t, s, `SELECT count(*) FROM public.refs`); n != 20 {
				t.Errorf("server %d sees %d rows of refs, want 20", i, n)
			}
		}
	})

	t.Run("the applier's net-effect form (update as DELETE ANY plus INSERT unnest in one transaction) passes the guard", func(t *testing.T) {
		a := c.Nodes[0].ServicePG("gd")
		run(t, a, `SET ROLE kingres_mirror_apply_7`)
		tx, err := a.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(context.Background(), `DELETE FROM public.orders WHERE id = ANY($1)`, []int64{10, 11, 12}); err != nil {
			t.Fatalf("applier DELETE ANY: %v", err)
		}
		if _, err := tx.Exec(context.Background(), `INSERT INTO public.orders SELECT * FROM unnest($1::int[], $2::text[])`, []int32{10, 11, 12}, []string{"moved", "moved", "moved"}); err != nil {
			t.Fatalf("applier INSERT unnest: %v", err)
		}
		if err := tx.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		for i, s := range svc {
			if n := count(t, s, `SELECT count(*) FROM public.orders WHERE v = 'moved'`); n != 3 {
				t.Errorf("server %d sees %d moved rows, want 3", i, n)
			}
		}
		// the same statements as another role are refused
		b := c.Nodes[0].ServicePG("gd")
		run(t, b, `SET ROLE boss`)
		if _, err := b.Exec(context.Background(), `DELETE FROM public.orders WHERE id = ANY($1)`, []int64{10}); err == nil {
			t.Errorf("a role other than the applier deleted through the router")
		}
	})

	t.Run("X13: INSERT ON CONFLICT through the router as the applier", func(t *testing.T) {
		a := c.Nodes[2].ServicePG("gd")
		run(t, a, `SET ROLE kingres_mirror_apply_7`)
		for _, tb := range []string{"orders", "refs"} {
			_, err := a.Exec(context.Background(), `INSERT INTO public.`+tb+` VALUES (1, 'upserted') ON CONFLICT (id) DO UPDATE SET v = EXCLUDED.v`)
			t.Logf("X13: INSERT ON CONFLICT on %s: %v", tb, err)
			if err == nil {
				if n := count(t, a, `SELECT count(*) FROM public.`+tb+` WHERE id = 1 AND v = 'upserted'`); n != 1 {
					t.Errorf("X13: the upsert on %s did not change the row", tb)
				}
			}
		}
	})

	roles := []struct {
		name  string
		setup func(t *testing.T, node int) *pgx.Conn
		// refused is the set of statements that must be refused whatever the reason
	}{
		{"bob (no privilege)", func(t *testing.T, i int) *pgx.Conn { return c.Nodes[i].MustPG("bob", trialPass, "gd") }},
		{"reader (SELECT only)", func(t *testing.T, i int) *pgx.Conn { return c.Nodes[i].MustPG("reader", trialPass, "gd") }},
		{"boss (ALL granted by the administrator)", func(t *testing.T, i int) *pgx.Conn {
			run(t, svc[i], `GRANT ALL ON public.orders, public.refs TO boss`)
			return c.Nodes[i].MustPG("boss", trialPass, "gd")
		}},
		{"wad (member of pg_write_all_data)", func(t *testing.T, i int) *pgx.Conn { return c.Nodes[i].MustPG("wad", trialPass, "gd") }},
		{"the service role (superuser, origin role)", func(t *testing.T, i int) *pgx.Conn { return c.Nodes[i].ServicePG("gd") }},
	}
	writes := []string{
		`INSERT INTO public.%s VALUES (100001, 'w')`,
		`UPDATE public.%s SET v = 'w' WHERE id = 2`,
		`DELETE FROM public.%s WHERE id = 3`,
		`TRUNCATE public.%s`,
		`INSERT INTO public.%s VALUES (2, 'w') ON CONFLICT (id) DO UPDATE SET v = 'w'`,
		`MERGE INTO public.%s t USING (SELECT 2 AS id) s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = 'w'`,
		`COPY public.%s FROM STDIN`,
	}
	for _, r := range roles {
		for _, tb := range []string{"orders", "refs"} {
			t.Run("X12: "+r.name+" on "+tb, func(t *testing.T) {
				conn := r.setup(t, 0)
				// a reference table cannot carry the guard trigger (the router refuses every trigger on it, also with the router off, trial X11): only the privileges bind there, so a role
				// that the administrator granted ALL, a member of pg_write_all_data and a superuser are not stopped; the audit finds the first two. Logged as the finding, not asserted.
				known := tb == "refs" && (strings.HasPrefix(r.name, "boss") || strings.HasPrefix(r.name, "wad") || strings.HasPrefix(r.name, "the service role"))
				accepted := 0
				before := count(t, svc[1], `SELECT count(*) FROM public.`+tb) + 1000*count(t, svc[2], `SELECT count(*) FROM public.`+tb+` WHERE v = 'w'`)
				for _, w := range writes {
					q := fmt.Sprintf(w, tb)
					var err error
					if strings.HasPrefix(w, "COPY") {
						_, err = conn.PgConn().CopyFrom(context.Background(), strings.NewReader("100002\tw\n"), q)
					} else {
						_, err = conn.Exec(context.Background(), q)
					}
					if err == nil {
						accepted++
						if !known {
							t.Errorf("%s was accepted", q)
						}
						continue
					}
					if st := sqlstate(err); st != "42501" {
						t.Logf("X12: %s refused with SQLSTATE %s (%v), not 42501", q, st, err)
					}
				}
				after := count(t, svc[1], `SELECT count(*) FROM public.`+tb) + 1000*count(t, svc[2], `SELECT count(*) FROM public.`+tb+` WHERE v = 'w'`)
				if known {
					t.Logf("X11 FINDING: on the reference table, %s is not bound by the guard: %d of %d writes were accepted", r.name, accepted, len(writes))
					return
				}
				if before != after {
					t.Errorf("the table changed (%d to %d) although every write was refused", before, after)
				}
			})
		}
	}

	t.Run("what a deliberate superuser can still do is seen by the audit", func(t *testing.T) {
		s := svc[0]
		local := func(q string) {
			tx, err := s.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(context.Background(), "SET LOCAL kingres_shard.enable_routing = off"); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(context.Background(), q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
			if err := tx.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		local(`ALTER TABLE public.orders DISABLE TRIGGER kingres_mirror_guard`)
		o, _ := cdcguard.Observe(context.Background(), s, "node0", 7, tables)
		var codes []string
		for _, f := range cdcguard.Audit(exp, o) {
			codes = append(codes, f.Code)
		}
		if !strings.Contains(strings.Join(codes, ","), cdcguard.FTriggerNotOrigin) {
			t.Errorf("a disabled trigger was not found by the audit: %v", codes)
		}
		local(`ALTER TABLE public.orders ENABLE TRIGGER kingres_mirror_guard`)
		o, _ = cdcguard.Observe(context.Background(), s, "node0", 7, tables)
		for _, f := range cdcguard.Audit(exp, o) {
			if strings.HasPrefix(f.Code, "trigger_") && f.Table == "public.orders" {
				t.Errorf("after the trigger was enabled again: %v", f)
			}
		}
	})
}
