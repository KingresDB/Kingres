// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcguard_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Trials X11 (remainders), X17 and X18 (the router side) of phase 25: what the cluster operations do to the guard of a distributed table (a split, an online
// change of the bucket count, a server that is added and a rebalance onto it) and whether the statements the cutover needs (identity, setval, foreign keys,
// NOT VALID and VALIDATE) make a new table and so lose the owner, the grants or the trigger (K10). The trial reports what it saw; it fails only when a loss is
// not found by the audit, because the design relies on the audit to find it.

func opsRoles(t *testing.T, s *pgx.Conn, spec cdcguard.Spec) {
	t.Helper()
	setup, err := cdcguard.SetupSteps(spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range setup {
		if st.Kind == "role" || st.Kind == "membership" {
			run(t, s, st.SQL)
		}
	}
	// the add of a server copies the roles (finding X11): a role that exists is not made again
	for _, r := range []string{"bob", "boss"} {
		_, _ = s.Exec(context.Background(), `CREATE ROLE `+r+` LOGIN PASSWORD '`+trialPass+`'`)
	}
	run(t, s, `GRANT CONNECT ON DATABASE gd TO bob, boss`)
}

func opsSchemaFunction(t *testing.T, s *pgx.Conn, spec cdcguard.Spec) {
	t.Helper()
	setup, _ := cdcguard.SetupSteps(spec)
	for _, st := range setup {
		if st.Kind == "schema" || st.Kind == "function" || st.Kind == "function_privileges" {
			run(t, s, st.SQL)
		}
	}
}

// opsGuardTable makes the guard of a table as the steps say; the steps of scope each_node run on the servers given.
func opsGuardTable(t *testing.T, svc []*pgx.Conn, nodes []*pgx.Conn, spec cdcguard.Spec, tb cdcguard.Table, kind cdcguard.TableKind) []string {
	t.Helper()
	own, _ := cdcguard.OwnerSQL(spec, tb)
	var bad []string
	if _, err := svc[0].Exec(context.Background(), own); err != nil {
		bad = append(bad, "owner: "+err.Error())
	}
	steps, _ := cdcguard.TableSteps(spec, tb, kind)
	for _, st := range steps {
		use := svc
		if st.Scope == cdcguard.ScopeEachNode {
			use = nodes
		}
		if err := runStep(t, use, st); err != nil {
			bad = append(bad, fmt.Sprintf("%s %s: %v", st.Kind, st.Name, err))
		}
	}
	return bad
}

// opsAudit returns the findings about a table on every server.
func opsAudit(t *testing.T, svc []*pgx.Conn, tbs []cdcguard.Table) []string {
	t.Helper()
	var out []string
	for i, s := range svc {
		o, err := cdcguard.Observe(context.Background(), s, fmt.Sprint("node", i), 7, tbs)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range cdcguard.Audit(cdcguard.Expected{MirrorID: 7, ServiceRole: "kingresd"}, o) {
			// boss was granted ALL on purpose, to see whether the trigger stops it: the audit finding about that grant is the expected one
			if f.Table != "" && !strings.Contains(f.String(), "other_role_can_write boss") {
				out = append(out, f.String())
			}
		}
	}
	return out
}

// opsBound counts the rows of one hundred keys (they hit every bucket) that the role boss, which was granted ALL, could write through the router: the guard
// trigger on the node that stores the row must stop every one.
func opsBound(t *testing.T, c *clustertest.Cluster, tb string) int {
	t.Helper()
	b := c.Nodes[0].ServicePG("gd")
	defer b.Close(context.Background())
	run(t, b, `SET ROLE boss`)
	accepted := 0
	for id := 500000; id < 500100; id++ {
		if _, err := b.Exec(context.Background(), fmt.Sprintf(`INSERT INTO public.%s VALUES (%d, 'boss')`, tb, id)); err == nil {
			accepted++
		}
	}
	return accepted
}

func TestGuardThroughClusterOperations(t *testing.T) {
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
	body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "gd", "sharding": map[string]any{"enabled": true, "bucketCount": 6}})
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
	run(t, svc[0], `CREATE TABLE public.orders (id int PRIMARY KEY, v text)`)
	tbl := func(n string) string { return "/databases/gd/schemas/public/tables/" + n }
	leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "PUT", tbl("orders")+"/distribution", map[string]any{"method": "hash", "distributionColumn": "id", "mode": "blocking"})), 4*time.Minute)
	for _, s := range svc {
		opsRoles(t, s, spec)
	}
	for _, s := range svc {
		opsSchemaFunction(t, s, spec)
	}
	orders := cdcguard.Table{Schema: "public", Name: "orders"}
	tbs := []cdcguard.Table{orders}
	if bad := opsGuardTable(t, svc, svc, spec, orders, cdcguard.KindDistributed); len(bad) > 0 {
		t.Fatalf("the guard of orders: %v", bad)
	}
	run(t, svc[0], `GRANT ALL ON public.orders TO boss`)
	a := c.Nodes[1].ServicePG("gd")
	run(t, a, `SET ROLE kingres_mirror_apply_7`, `INSERT INTO public.orders SELECT g, 'x' FROM generate_series(1, 600) g`)
	if f := opsAudit(t, svc, tbs); len(f) > 0 {
		t.Fatalf("a fresh guard has findings: %v", f)
	}
	if n := opsBound(t, c, "orders"); n != 0 {
		t.Fatalf("a fresh guard let %d writes of boss through", n)
	}

	// after an operation: the audit must find a loss, a repair must make the guard whole again, and a write that is not the applier's is refused
	after := func(t *testing.T, what string, nodes []*pgx.Conn, all []*pgx.Conn) {
		t.Helper()
		found := opsAudit(t, all, tbs)
		leaked := opsBound(t, c, "orders")
		t.Logf("X11 after %s: audit findings %d %v; writes of boss through the router that were not stopped: %d", what, len(found), found, leaked)
		if leaked > 0 && len(found) == 0 {
			t.Errorf("X11: after %s the guard let %d writes through and the audit found nothing", what, leaked)
		}
		if len(found) > 0 || leaked > 0 {
			if bad := opsGuardTable(t, all, nodes, spec, orders, cdcguard.KindDistributed); len(bad) > 0 {
				t.Logf("X11 repair after %s: %v", what, bad)
			}
			run(t, all[0], `GRANT ALL ON public.orders TO boss`)
			if f := opsAudit(t, all, tbs); len(f) > 0 {
				t.Errorf("X11: after %s and a repair the audit still finds %v", what, f)
			}
			if n := opsBound(t, c, "orders"); n != 0 {
				t.Errorf("X11: after %s and a repair %d writes of boss were not stopped", what, n)
			}
		}
		for i, s := range all {
			if n := count(t, s, `SELECT count(*) FROM public.orders WHERE id <= 600`); n != 600 {
				t.Errorf("after %s server %d sees %d rows, want 600", what, i, n)
			}
		}
	}

	t.Run("a split of a bucket", func(t *testing.T) {
		leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", "/databases/gd/colocation-groups/1/buckets/2/split", map[string]any{"parts": 2})), 5*time.Minute)
		after(t, "a split", svc, svc)
	})
	t.Run("an online change of the bucket count", func(t *testing.T) {
		st, b := leader.Do("PATCH", tbl("orders")+"/distribution", map[string]any{"bucketCount": 24, "mode": "online"}, nil)
		if st != 202 {
			t.Logf("X11: the online change of the bucket count answered %d %v", st, b)
			return
		}
		leader.WaitTaskDone(clustertest.TaskID(b), 6*time.Minute)
		after(t, "an online change of the bucket count", svc, svc)
	})
	t.Run("a blocking change of the bucket count", func(t *testing.T) {
		st, b := leader.Do("PATCH", tbl("orders")+"/distribution", map[string]any{"bucketCount": 12, "mode": "blocking"}, nil)
		if st != 202 {
			t.Logf("X11: the blocking change answered %d %v", st, b)
			return
		}
		leader.WaitTaskDone(clustertest.TaskID(b), 6*time.Minute)
		after(t, "a blocking change of the bucket count", svc, svc)
	})

	t.Run("a server is added and a rebalance moves buckets onto it", func(t *testing.T) {
		st, b := leader.AddServer(c.Nodes[3], tokens[3], "")
		if st != http.StatusAccepted {
			t.Fatalf("add server: %d %v", st, b)
		}
		leader.WaitTaskDone(clustertest.TaskID(b), 8*time.Minute)
		if !c.Nodes[3].Login(clustertest.AdminUser, clustertest.AdminPass) {
			t.Fatal("no sign in on the new server")
		}
		n4 := c.Nodes[3].ServicePG("gd")
		all := append(append([]*pgx.Conn{}, svc...), n4)
		// what the new server has of the guard as the add leaves it
		var roles int
		_ = n4.QueryRow(context.Background(), `SELECT count(*) FROM pg_roles WHERE rolname LIKE 'kingres_mirror%'`).Scan(&roles)
		var hasFn int
		_ = n4.QueryRow(context.Background(), `SELECT count(*) FROM pg_proc WHERE proname = 'guard' AND pronamespace = to_regnamespace('kingres_mirror')`).Scan(&hasFn)
		var trig int
		_ = n4.QueryRow(context.Background(), `SELECT count(*) FROM pg_trigger WHERE tgrelid = to_regclass('public.orders') AND tgname LIKE 'kingres_mirror_guard%'`).Scan(&trig)
		t.Logf("X11 FINDING: on the added server right after the add: mirror roles %d, guard function %d, guard triggers on orders %d", roles, hasFn, trig)
		// the order the design needs: the roles, the schema and the function and the trigger on the new server first, then the rebalance
		opsRoles(t, n4, spec)
		opsSchemaFunction(t, n4, spec)
		steps, _ := cdcguard.TableSteps(spec, orders, cdcguard.KindDistributed)
		for _, s := range steps {
			if s.Scope == cdcguard.ScopeEachNode {
				if err := runStep(t, []*pgx.Conn{n4}, s); err != nil {
					t.Errorf("X11: the trigger on the added server: %v", err)
				}
			}
		}
		rb := leader.Expect(202, "POST", "/rebalance", nil)
		leader.WaitTaskDone(clustertest.TaskID(rb), 10*time.Minute)
		var onNew int
		_ = n4.QueryRow(context.Background(), `SELECT count(*) FROM pg_class WHERE relname LIKE 'orders\_%' AND relkind = 'r'`).Scan(&onNew)
		t.Logf("X11: tables of orders on the added server after the rebalance: %d", onNew)
		after(t, "a rebalance onto an added server", all, all)
		// a bucket that lands on the new server brings the data and the guard at the node that stores it
		if n := count(t, n4, `SELECT count(*) FROM public.orders WHERE id <= 600`); n != 600 {
			t.Errorf("the added server sees %d rows, want 600", n)
		}
	})

	t.Run("X17 and X18: identity, setval, foreign keys, NOT VALID and VALIDATE on the guarded tables", func(t *testing.T) {
		oidOf := func(rel string) string {
			var s strings.Builder
			for i, n := range svc {
				var oid uint32
				var owner string
				var trg int
				if err := n.QueryRow(context.Background(), `SELECT c.oid, pg_get_userbyid(c.relowner), (SELECT count(*) FROM pg_trigger WHERE tgrelid = c.oid AND tgname LIKE 'kingres_mirror_guard%') FROM pg_class c WHERE c.oid = $1::regclass`, rel).Scan(&oid, &owner, &trg); err != nil {
					fmt.Fprintf(&s, "node%d:%v;", i, err)
					continue
				}
				fmt.Fprintf(&s, "node%d:oid=%d,owner=%s,triggers=%d;", i, oid, owner, trg)
			}
			return s.String()
		}
		ddl := func(q string) error { _, err := svc[0].Exec(context.Background(), q); return err }
		for _, q := range []string{
			`CREATE TABLE public.parent (id int PRIMARY KEY, v text)`,
			`CREATE TABLE public.child (id int PRIMARY KEY, pid int, v text)`,
			`CREATE TABLE public.idt (id int PRIMARY KEY, v text)`,
		} {
			run(t, svc[0], q)
		}
		for _, tb := range []string{"parent", "child", "idt"} {
			leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "PUT", tbl(tb)+"/distribution", map[string]any{"method": "hash", "distributionColumn": "id", "mode": "blocking"})), 4*time.Minute)
			opsGuardTable(t, svc, svc, spec, cdcguard.Table{Schema: "public", Name: tb}, cdcguard.KindDistributed)
		}
		for _, tb := range []string{"parent", "child", "idt"} {
			before := oidOf("public." + tb)
			var errs []string
			for _, q := range []string{
				`ALTER TABLE public.` + tb + ` ALTER COLUMN id ADD GENERATED BY DEFAULT AS IDENTITY`,
				`ALTER TABLE public.` + tb + ` ADD CONSTRAINT ` + tb + `_chk CHECK (id > 0) NOT VALID`,
				`ALTER TABLE public.` + tb + ` VALIDATE CONSTRAINT ` + tb + `_chk`,
			} {
				if err := ddl(q); err != nil {
					errs = append(errs, q+" => "+err.Error())
				}
			}
			t.Logf("X17/X18 %s: before %s", tb, before)
			t.Logf("X17/X18 %s: after  %s", tb, oidOf("public."+tb))
			t.Logf("X17/X18 %s: refused: %v", tb, errs)
		}
		for _, q := range []string{
			`ALTER TABLE public.child ADD CONSTRAINT child_fk FOREIGN KEY (id) REFERENCES public.parent (id) NOT VALID`,
			`ALTER TABLE public.child VALIDATE CONSTRAINT child_fk`,
			`SELECT setval(pg_get_serial_sequence('public.idt', 'id'), 5000)`,
		} {
			before := oidOf("public.child")
			_, err := svc[0].Exec(context.Background(), q)
			t.Logf("X17/X18 %q => %v; child before %s; after %s", q, err, before, oidOf("public.child"))
		}
		if f := opsAudit(t, svc, []cdcguard.Table{{Schema: "public", Name: "parent"}, {Schema: "public", Name: "child"}, {Schema: "public", Name: "idt"}}); len(f) > 0 {
			t.Logf("X17/X18: audit findings after the statements: %v", f)
		}
	})
}
