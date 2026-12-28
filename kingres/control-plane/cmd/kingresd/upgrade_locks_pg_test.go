// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The count of the preflight (ownerRepairLocksSQL) and the count of the update script of kingres_shard say the same of the same database. The statements need no extension:
// the table of distributed tables that both read is made here.
func TestTheLockCountOfThePreflightIsTheOneOfTheUpdateScript(t *testing.T) {
	script, err := os.ReadFile("../../../../contrib/kingres_shard/kingres_shard--0.14--0.15.sql")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)DO \$kgown\$.*?\$kgown\$;`).FindString(strings.ReplaceAll(string(script), "\r\n", "\n"))
	if block == "" {
		t.Fatal("the block is not in the update script")
	}
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	admin := in.Connect(t, "postgres")
	if _, err := admin.Exec(ctx, "CREATE ROLE own_u"); err != nil {
		t.Fatal(err)
	}
	var lockTable int
	if err := admin.QueryRow(ctx, `SELECT current_setting('max_locks_per_transaction')::int * (current_setting('max_connections')::int + current_setting('max_prepared_transactions')::int)`).Scan(&lockTable); err != nil {
		t.Fatal(err)
	}
	// each partition takes five locks (itself and four indexes): the first number of partitions does not fit in half of the lock table, the second does
	for db, parts := range map[string]int{"many": lockTable/10 + 3, "few": 3} {
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
			t.Fatal(err)
		}
		c := in.Connect(t, db)
		exec := func(sql string) {
			t.Helper()
			if _, err := c.Exec(ctx, sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		exec("CREATE SCHEMA kingres")
		exec("CREATE TABLE kingres.dist_table (relid regclass, method text)")
		exec("CREATE TABLE public.p (id int, a int, b int, c int) PARTITION BY HASH (id)")
		for i := range parts {
			exec(fmt.Sprintf("CREATE TABLE public.p_%d PARTITION OF public.p (PRIMARY KEY (id), UNIQUE (id, a), UNIQUE (id, b), UNIQUE (id, c)) FOR VALUES WITH (MODULUS %d, REMAINDER %d)", i, parts, i))
		}
		exec("ALTER TABLE ONLY public.p OWNER TO own_u")
		exec("INSERT INTO kingres.dist_table VALUES ('public.p', 'hash')")

		var said string
		if err := c.QueryRow(ctx, ownerRepairLocksSQL).Scan(&said); err != nil {
			t.Fatal(err)
		}
		_, err := c.Exec(ctx, block)
		if db == "few" {
			if said != "" || err != nil {
				t.Fatalf("%s: the preflight says %q, the script %v", db, said, err)
			}
		} else {
			if err == nil {
				t.Fatalf("%s: the script changed the owners; the preflight says %q", db, said)
			}
			m := regexp.MustCompile(`needs (\d+) locks .* it must be at least (\d+)`).FindStringSubmatch(err.Error())
			if m == nil || m[1] != fmt.Sprint(5*parts) || m[2] != said {
				t.Fatalf("%s: the preflight says %q, the script %v", db, said, err)
			}
		}
		var others int
		if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_inherits i JOIN pg_class ch ON ch.oid = i.inhrelid JOIN pg_class p ON p.oid = i.inhparent WHERE p.relkind = 'p' AND ch.relkind = 'r' AND ch.relowner <> p.relowner`).Scan(&others); err != nil {
			t.Fatal(err)
		}
		if want := map[string]int{"many": parts, "few": 0}[db]; others != want {
			t.Errorf("%s: %d partitions are not the owner's, want %d", db, others, want)
		}
	}
}
