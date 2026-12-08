// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package sysdb_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// shapeOf describes everything migrations can change in the control-plane schema: columns (type, null, default),
// constraints, indexes, triggers, functions, views and sequences. Two databases with the same description have the same
// schema, whichever migrations built it.
func shapeOf(t *testing.T, c *pgx.Conn) []string {
	t.Helper()
	queries := []string{
		`SELECT 'column ' || table_name || '.' || column_name || ' ' || data_type || ' ' || udt_name || ' null=' || is_nullable || ' default=' || coalesce(column_default, '-')
		   FROM information_schema.columns WHERE table_schema = 'kingres_cp' ORDER BY 1`,
		`SELECT 'constraint ' || conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid) FROM pg_constraint WHERE connamespace = 'kingres_cp'::regnamespace ORDER BY 1`,
		`SELECT 'index ' || indexdef FROM pg_indexes WHERE schemaname = 'kingres_cp' ORDER BY 1`,
		`SELECT 'trigger ' || pg_get_triggerdef(t.oid) FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid WHERE c.relnamespace = 'kingres_cp'::regnamespace AND NOT t.tgisinternal ORDER BY 1`,
		`SELECT 'function ' || pg_get_functiondef(p.oid) FROM pg_proc p WHERE p.pronamespace = 'kingres_cp'::regnamespace ORDER BY 1`,
		`SELECT 'view ' || c.relname || ' ' || pg_get_viewdef(c.oid) FROM pg_class c WHERE c.relnamespace = 'kingres_cp'::regnamespace AND c.relkind IN ('v', 'm') ORDER BY 1`,
		`SELECT 'relation ' || c.relname || ' ' || c.relkind::text FROM pg_class c WHERE c.relnamespace = 'kingres_cp'::regnamespace ORDER BY 1`,
	}
	var out []string
	for _, q := range queries {
		rows, err := c.Query(context.Background(), q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	return out
}

func diffShape(a, b []string) []string {
	in := func(l []string) map[string]bool {
		m := map[string]bool{}
		for _, s := range l {
			m[s] = true
		}
		return m
	}
	ma, mb := in(a), in(b)
	var d []string
	for _, s := range a {
		if !mb[s] {
			d = append(d, "only fresh: "+strings.SplitN(s, "\n", 2)[0])
		}
	}
	for _, s := range b {
		if !ma[s] {
			d = append(d, "only upgraded: "+strings.SplitN(s, "\n", 2)[0])
		}
	}
	return d
}

// A system database made by an older release, upgraded by this binary, has exactly the schema of a fresh one, and the data of
// the old release is kept. Two starting points: the migrations up to 0049 (the last of 0.3.1) and up to 0055 (before phase 8, so
// that migrations 0056 to 0058 run on a populated database).
func TestUpgradedSystemDatabaseHasTheSchemaOfAFreshOne(t *testing.T) {
	ms, err := sysdb.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	fresh := migratedDB(t)
	want := shapeOf(t, fresh)
	if len(want) < 100 {
		t.Fatalf("the description of the fresh schema has only %d lines", len(want))
	}
	for _, upTo := range []int{49, 55} {
		upTo := upTo
		t.Run(fmt.Sprintf("from00%d", upTo), func(t *testing.T) {
			var old []sysdb.Migration
			for _, m := range ms {
				if m.Version <= upTo {
					old = append(old, m)
				}
			}
			c := newDB(t)
			ctx := context.Background()
			if v, err := sysdb.Run(ctx, c, old); err != nil || v != upTo {
				t.Fatalf("the old release: %d %v", v, err)
			}
			// Data of the old release: a finished task survives the upgrade.
			if err := addTask(c, "x", "done", "database", "shop", `{}`); err != nil {
				t.Fatal(err)
			}
			last := ms[len(ms)-1].Version
			if v, err := sysdb.Migrate(ctx, c); err != nil || v != last {
				t.Fatalf("the upgrade: %d %v", v, err)
			}
			if n := scalar[int](t, c, "SELECT count(*) FROM kingres_cp.task WHERE subject_id = 'shop'"); n != 1 {
				t.Errorf("%d tasks after the upgrade, want 1", n)
			}
			if d := diffShape(want, shapeOf(t, c)); len(d) != 0 {
				t.Errorf("the upgraded schema differs from a fresh one:\n%s", strings.Join(d, "\n"))
			}
			if v, err := sysdb.Migrate(ctx, c); err != nil || v != last {
				t.Fatalf("a second run: %d %v", v, err)
			}
		})
	}
}
