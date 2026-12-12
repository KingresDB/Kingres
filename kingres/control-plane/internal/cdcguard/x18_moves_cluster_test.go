// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcguard_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// The trials that were left of X11 and X18 (phase 25): a single bucket move and a move of a distributed schema keep the guard of the tables they carry, and the foreign keys
// of the cutover between a distributed table, a reference table and a local table are made or refused without losing the owner, the grants or the trigger of a guarded table.
// Like the other trials it reports what it saw and fails only when a loss is not found by the audit.
func TestGuardThroughMovesAndForeignKeys(t *testing.T) {
	if !clustertest.Available() {
		t.Skip("KINGRESD_BIN and KINGRES_PG_BIN are not set")
	}
	c := clustertest.New(t, 4)
	for _, nd := range c.Nodes {
		nd.Start()
	}
	tokens := make([]string, len(c.Nodes))
	for i, nd := range c.Nodes {
		tokens[i] = nd.SetupToken()
	}
	leader := c.Leader()
	leader.InitCluster("multi")
	body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "gd", "sharding": map[string]any{"enabled": true, "bucketCount": 6, "mode": "both"}})
	leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	for i := 1; i < 3; i++ {
		nd := c.Nodes[i]
		if i == 1 {
			if st, b := nd.JoinFrom(leader, ""); st != http.StatusAccepted {
				t.Fatalf("join-cluster: %d %v", st, b)
			}
			nd.WaitSetup(8 * time.Minute)
		} else {
			st, b := leader.AddServer(nd, tokens[i], "")
			if st != http.StatusAccepted {
				t.Fatalf("add server: %d %v", st, b)
			}
			leader.WaitTaskDone(clustertest.TaskID(b), 8*time.Minute)
		}
		if !nd.Login(clustertest.AdminUser, clustertest.AdminPass) {
			t.Fatalf("the administrator cannot sign in on node %d", i)
		}
	}
	spec := cdcguard.Spec{MirrorID: 7, ServiceRole: "kingresd"}
	svc := make([]*pgx.Conn, 3)
	for i := range svc {
		svc[i] = c.Nodes[i].ServicePG("gd")
	}
	tbl := func(n string) string { return "/databases/gd/schemas/public/tables/" + n }
	run(t, svc[0], `CREATE TABLE public.orders (id int PRIMARY KEY, v text)`, `CREATE TABLE public.refs (id int PRIMARY KEY, v text)`,
		`CREATE TABLE public.loc (id int PRIMARY KEY, v text)`, `CREATE TABLE public.loc2 (id int PRIMARY KEY, lid int, v text)`)
	leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "PUT", tbl("orders")+"/distribution", map[string]any{"method": "hash", "distributionColumn": "id", "mode": "blocking"})), 4*time.Minute)
	st, b := leader.Do("PUT", tbl("refs")+"/distribution", map[string]any{"method": "reference"}, nil)
	if st != 202 {
		t.Fatalf("a reference table: %d %v", st, b)
	}
	leader.WaitTaskDone(clustertest.TaskID(b), 4*time.Minute)
	for _, s := range svc {
		opsRoles(t, s, spec)
	}
	for _, s := range svc {
		opsSchemaFunction(t, s, spec)
	}
	orders := cdcguard.Table{Schema: "public", Name: "orders"}
	refs := cdcguard.Table{Schema: "public", Name: "refs", Reference: true}
	loc := cdcguard.Table{Schema: "public", Name: "loc"}
	loc2 := cdcguard.Table{Schema: "public", Name: "loc2"}
	all := []cdcguard.Table{orders, refs, loc, loc2}
	kinds := map[string]cdcguard.TableKind{"orders": cdcguard.KindDistributed, "refs": cdcguard.KindReference, "loc": cdcguard.KindLocal, "loc2": cdcguard.KindLocal}
	for _, tb := range all {
		if bad := opsGuardTable(t, svc, svc, spec, tb, kinds[tb.Name]); len(bad) > 0 {
			t.Fatalf("the guard of %s: %v", tb.Name, bad)
		}
	}
	a := c.Nodes[1].ServicePG("gd")
	run(t, a, `SET ROLE kingres_mirror_apply_7`, `INSERT INTO public.orders SELECT g, 'x' FROM generate_series(1, 600) g`, `INSERT INTO public.refs SELECT g, 'r' FROM generate_series(1, 20) g`)
	audit := func(what string, tbs []cdcguard.Table) {
		t.Helper()
		if f := opsAudit(t, svc, tbs); len(f) > 0 {
			t.Errorf("after %s the audit finds %v", what, f)
		}
		leaked := opsBound(t, c, "orders")
		t.Logf("after %s: writes of boss through the router on orders that were not stopped: %d", what, leaked)
		if leaked > 0 {
			t.Errorf("after %s %d writes of boss were not stopped", what, leaked)
		}
	}
	run(t, svc[0], `GRANT ALL ON public.orders TO boss`)
	audit("the set-up", []cdcguard.Table{orders})

	t.Run("a single bucket move", func(t *testing.T) {
		// kingres.move_bucket(colocation, bucket, target group) is what the rebalance calls for each move (rebalance/pg.go); the trial calls it for one bucket on the map group
		m := c.Nodes[0].ServicePG("gd")
		defer m.Close(context.Background())
		var from, to int
		if err := m.QueryRow(context.Background(), `SELECT group_id FROM kingres.bucket_map WHERE colocation_id = (SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.orders'::regclass) AND bucket = 1`).Scan(&from); err != nil {
			t.Fatalf("the bucket map is not readable: %v", err)
		}
		if err := m.QueryRow(context.Background(), `SELECT group_id FROM kingres.node WHERE role = 'primary' AND should_have_shards AND group_id <> $1 ORDER BY group_id LIMIT 1`, from).Scan(&to); err != nil {
			t.Fatalf("no other group: %v", err)
		}
		var id int64
		if err := m.QueryRow(context.Background(), `SELECT kingres.move_bucket((SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.orders'::regclass), 1, $1)`, to).Scan(&id); err != nil {
			t.Fatalf("move_bucket: %v", err)
		}
		time.Sleep(15 * time.Second)
		t.Logf("X11 single bucket move: bucket 1 from group %d to group %d, move id %d", from, to, id)
		audit("a single bucket move", []cdcguard.Table{orders})
		for i, s := range svc {
			if n := count(t, s, `SELECT count(*) FROM public.orders WHERE id <= 600`); n != 600 {
				t.Errorf("after the move server %d sees %d rows, want 600", i, n)
			}
		}
	})

	t.Run("a move of a distributed schema", func(t *testing.T) {
		run(t, svc[0], `CREATE SCHEMA ds`, `CREATE TABLE ds.items (id int PRIMARY KEY, v text)`)
		m := c.Nodes[0].ServicePG("gd")
		defer m.Close(context.Background())
		var g1, g2 int
		if err := m.QueryRow(context.Background(), `SELECT min(group_id), max(group_id) FROM kingres.node WHERE role = 'primary' AND should_have_shards`).Scan(&g1, &g2); err != nil || g1 == g2 {
			t.Fatalf("two groups are needed: %d %d %v", g1, g2, err)
		}
		st, b := leader.Do("PUT", "/databases/gd/schemas/ds/distribution", map[string]any{"shardGroupId": g1}, nil)
		if st != 202 {
			t.Fatalf("the distribution of a schema answered %d %v", st, b)
		}
		leader.WaitTaskDone(clustertest.TaskID(b), 5*time.Minute)
		items := cdcguard.Table{Schema: "ds", Name: "items"}
		noGuard := os.Getenv("KINGRES_X18_NOGUARD") != "" // the control run: the same move of a schema without the guard
		if noGuard {
			run(t, a, `RESET ROLE`)
			run(t, svc[0], `INSERT INTO ds.items SELECT g, 'i' FROM generate_series(1, 50) g`)
		} else if bad := opsGuardTable(t, svc, svc, spec, items, cdcguard.KindDistributed); len(bad) > 0 {
			t.Logf("X11 moveSchema: the guard of a table of a distributed schema: %v", bad)
		}
		if !noGuard {
			run(t, a, `SET ROLE kingres_mirror_apply_7`, `INSERT INTO ds.items SELECT g, 'i' FROM generate_series(1, 50) g`)
		}
		target := g2
		st, b = leader.Do("POST", "/databases/gd/schemas/ds/moves", map[string]any{"targetShardGroupId": target}, nil)
		if st != 202 {
			t.Fatalf("X11 moveSchema: answered %d %v", st, b)
		}
		leader.WaitTaskDone(clustertest.TaskID(b), 6*time.Minute)
		// the rows came over (the copy applies as the owner of the subscription, not as the owner of the guarded table) and the guard is still what stops a write
		for i, s := range svc {
			if n := count(t, s, `SELECT count(*) FROM ds.items`); n != 50 {
				t.Errorf("after the move of ds server %d sees %d rows of ds.items, want 50", i, n)
			}
		}
		if !noGuard {
			run(t, a, `UPDATE ds.items SET v = 'after' WHERE id = 1`) // the applier still writes
			if _, err := c.Nodes[0].ServicePG("gd").Exec(context.Background(), `UPDATE ds.items SET v = 'boss' WHERE id = 2`); err == nil {
				t.Errorf("X11: the service role wrote to a guarded table of the moved schema")
			}
		}
		after := opsAudit(t, svc, []cdcguard.Table{items})
		t.Logf("X11 moveSchema: audit findings after the move of ds to group %d: %v", target, after)
		if len(after) > 0 {
			t.Errorf("X11: after the move of a distributed schema the audit finds %v (the keeper audit repairs it; the finding is what the design asked to know)", after)
		}
	})

	t.Run("X18 foreign keys to a reference table and to a local table", func(t *testing.T) {
		before := func() string {
			// a local table exists on one server only (the router does not carry the DDL of a local table): it is audited where it is
			return fmt.Sprint(append(opsAudit(t, svc, []cdcguard.Table{orders, refs}), opsAudit(t, svc[:1], []cdcguard.Table{loc, loc2})...))
		}
		for _, q := range []string{
			// a distributed table that points at a reference table: the usual shape
			`ALTER TABLE public.orders ADD COLUMN rid int`,
			`ALTER TABLE public.orders ADD CONSTRAINT orders_ref_fk FOREIGN KEY (rid) REFERENCES public.refs (id) NOT VALID`,
			`ALTER TABLE public.orders VALIDATE CONSTRAINT orders_ref_fk`,
			// a distributed table that points at a local table: expected to be refused by the router
			`ALTER TABLE public.orders ADD CONSTRAINT orders_loc_fk FOREIGN KEY (id) REFERENCES public.loc (id) NOT VALID`,
			// a local table that points at a local table: ordinary PostgreSQL
			`ALTER TABLE public.loc2 ADD CONSTRAINT loc2_fk FOREIGN KEY (lid) REFERENCES public.loc (id) NOT VALID`,
			`ALTER TABLE public.loc2 VALIDATE CONSTRAINT loc2_fk`,
			// a local table that points at a reference table
			`ALTER TABLE public.loc2 ADD CONSTRAINT loc2_ref_fk FOREIGN KEY (id) REFERENCES public.refs (id) NOT VALID`,
		} {
			_, err := svc[0].Exec(context.Background(), q)
			t.Logf("X18 %q => %v (sqlstate %s)", q, err, sqlstate(err))
		}
		if f := before(); f != "[]" {
			t.Errorf("X18: after the foreign keys the audit finds %s", f)
		}
		// the applier still writes to the guarded tables after the constraints are there (rows that satisfy them)
		_, err := a.Exec(context.Background(), `UPDATE public.orders SET v = 'y' WHERE id = 1`)
		t.Logf("X18: the applier writes to orders after the foreign keys: %v", err)
	})
}
