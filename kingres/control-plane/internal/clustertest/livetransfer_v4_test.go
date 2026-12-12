// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// Gating trial V4 of phase 24 (design section 21): "SET ROLE of the service session is honoured by the router's node connections". The applier of an incoming
// transfer is the service role's session after SET ROLE <requesting role>; the row router opens its connections to the other groups as the current user and
// proves that user with the forward token. The trial asks, on three servers (three shard groups):
//
//	a. the node sessions of a routed write are opened as the requesting role (pg_stat_activity of every other node, while the transaction is open);
//	b. the privileges of that role are enforced on the other nodes (a role that holds the privilege on the coordinator only is refused by the other groups);
//	c. CONNECT on the database is needed on every node (the note of V4: the one exception to "nobody but the service role connects");
//	d. the real statements of the applier (InsertBatch, UpdateBatch, DeleteBatch of a hash table and an insert of a reference table) are accepted by the router
//	   after SET ROLE, in the extended protocol with typed text arrays;
//	e. what bounds the session: RESET ROLE inside the session returns to the service role (said plainly, R11), and whether the role has an interactive path.
func TestLiveTransferV4SetRoleThroughRouter(t *testing.T) {
	c := clustertest.FormTLS(t, 3, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "v4db", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	for _, n := range c.Nodes {
		n.Login(clustertest.AdminUser, clustertest.AdminPass)
	}
	ctx := context.Background()
	const userPass, otherPass = "V4-Passw0rd-user-1", "V4-Passw0rd-other-1"
	leader.Expect(201, "POST", "/roles", map[string]any{"name": "v4user", "password": userPass, "clusterRoles": []string{"kingres_ops"}})
	leader.Expect(201, "POST", "/roles", map[string]any{"name": "v4other", "password": otherPass, "clusterRoles": []string{"kingres_ops"}})
	task := func(method, path string, body any) {
		t.Helper()
		out := leader.Expect(202, method, path, body)
		if res := leader.WaitTaskDone(clustertest.TaskID(out), 4*time.Minute); res["state"] != "done" {
			t.Fatalf("%s %s: %v", method, path, res["error"])
		}
	}
	q := func(sql string) { leader.Expect(200, "POST", "/query", map[string]any{"database": "v4db", "sql": sql}) }
	q("create table public.v4orders (id bigint primary key, tenant int not null, v text, note text)")
	q("create table public.v4ref (id int primary key, v text)")
	task("PUT", "/databases/v4db/schemas/public/tables/v4orders/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
	task("PUT", "/databases/v4db/schemas/public/tables/v4ref/distribution", map[string]any{"method": "reference"})

	// the service connection of every node; routing stays on, so each of them is a coordinator
	var svc, adm []*pgx.Conn
	for _, n := range c.Nodes {
		svc = append(svc, n.ServicePG("v4db"))
		adm = append(adm, n.ServicePG("postgres"))
	}
	local := func(db string, i int, sql string, args ...any) {
		t.Helper()
		// one group alone: routing off in the session of a service connection to the node's own instance
		conn := c.Nodes[i].ServicePG(db)
		if _, err := conn.Exec(ctx, "SET kingres_shard.enable_routing = off"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("node %d: %s: %v", i, sql, err)
		}
	}
	for i := range c.Nodes {
		local("v4db", i, "GRANT USAGE ON SCHEMA public TO v4user, v4other")
	}
	// the requesting role holds every privilege on every node; v4other holds them on the coordinator (node 0) only
	for i := range c.Nodes {
		local("v4db", i, "GRANT SELECT, INSERT, UPDATE, DELETE ON public.v4orders, public.v4ref TO v4user")
	}
	local("v4db", 0, "GRANT SELECT, INSERT, UPDATE, DELETE ON public.v4orders, public.v4ref TO v4other")

	rows := func(i int) int {
		conn := c.Nodes[i].ServicePG("v4db")
		if _, err := conn.Exec(ctx, "SET kingres_shard.enable_routing = off"); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM public.v4orders").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ids := func(from, to int) (a, b, cc []string) {
		for g := from; g <= to; g++ {
			a = append(a, strconv.Itoa(g))
			b = append(b, strconv.Itoa(g%5))
			cc = append(cc, "val"+strconv.Itoa(g))
		}
		return
	}

	ins, err := livetransfer.InsertBatch("public", "v4orders", []livetransfer.Col{{Name: "id", Type: "bigint"}, {Name: "tenant", Type: "int"}, {Name: "v", Type: "text"}})
	if err != nil {
		t.Fatal(err)
	}
	upd, err := livetransfer.UpdateBatch("public", "v4orders", []livetransfer.Col{{Name: "v", Type: "text"}}, []livetransfer.Col{{Name: "id", Type: "bigint"}})
	if err != nil {
		t.Fatal(err)
	}
	del, err := livetransfer.DeleteBatch("public", "v4orders", []livetransfer.Col{{Name: "id", Type: "bigint"}})
	if err != nil {
		t.Fatal(err)
	}
	refIns, err := livetransfer.InsertBatch("public", "v4ref", []livetransfer.Col{{Name: "id", Type: "int"}, {Name: "v", Type: "text"}})
	if err != nil {
		t.Fatal(err)
	}

	// -- a. the node sessions are opened as the requesting role, d. the statements of the applier are accepted
	coord := svc[1]
	if _, err := coord.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err := coord.Exec(ctx, "SET LOCAL ROLE v4user"); err != nil {
		t.Fatal(err)
	}
	a, b, cc := ids(1, 300)
	if tag, err := coord.Exec(ctx, ins, a, b, cc); err != nil || tag.RowsAffected() != 300 {
		t.Fatalf("a. InsertBatch after SET ROLE: %v %v", tag, err)
	}
	var cur, sess string
	if err := coord.QueryRow(ctx, "SELECT current_user, session_user").Scan(&cur, &sess); err != nil {
		t.Fatal(err)
	}
	t.Logf("a. coordinator session: current_user=%s session_user=%s", cur, sess)
	asRole := 0
	for i, n := range c.Nodes {
		if i == 1 {
			continue
		}
		var users string
		if err := adm[i].QueryRow(ctx, `SELECT coalesce(string_agg(DISTINCT usename || ':' || state, ','), '') FROM pg_stat_activity WHERE datname = 'v4db' AND pid <> pg_backend_pid() AND usename NOT IN ('kingresd')`).Scan(&users); err != nil {
			t.Fatal(err)
		}
		t.Logf("a. node %d (%s) sessions of v4db other than the service role: %s", i, n.Host, users)
		if strings.Contains(users, "v4user:idle in transaction") {
			asRole++
		}
	}
	if asRole != 2 {
		t.Errorf("a. the other two nodes must hold an open transaction of v4user, found on %d", asRole)
	}
	if _, err := coord.Exec(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	total := 0
	for i := range c.Nodes {
		n := rows(i)
		t.Logf("a. group %d holds %d rows", i, n)
		if n == 0 {
			t.Errorf("a. group %d holds no row: the router did not spread the batch", i)
		}
		total += n
	}
	if total != 300 {
		t.Errorf("a. %d rows in all groups, wanted 300", total)
	}
	// who wrote: the rows are owned by nobody; the proof is the session of the node, above. The usename of the sessions was v4user.

	// -- d. which statement forms of the applier does the router accept after SET ROLE? Each form runs in a transaction of its own; the result is logged. The insert forms
	// must work (the trial's claim); an update or delete form that the router refuses is a finding for the applier's statements (section 11), not for V4.
	probe := func(name, sql string, want int64, args ...any) bool {
		t.Helper()
		if _, err := coord.Exec(ctx, "BEGIN"); err != nil {
			t.Fatal(err)
		}
		_, _ = coord.Exec(ctx, "SET LOCAL ROLE v4user")
		tag, err := coord.Exec(ctx, sql, args...)
		if err != nil {
			_, _ = coord.Exec(ctx, "ROLLBACK")
			t.Logf("d. %-34s REFUSED: %v", name, err)
			return false
		}
		if _, err := coord.Exec(ctx, "COMMIT"); err != nil {
			t.Logf("d. %-34s commit: %v", name, err)
			return false
		}
		ok := want < 0 || tag.RowsAffected() == want
		t.Logf("d. %-34s accepted, rows affected %d (wanted %d) ok=%v", name, tag.RowsAffected(), want, ok)
		return ok
	}
	ua, _, uc := ids(1, 100)
	da, _, _ := ids(101, 150)
	probe("InsertBatch reference table", refIns, 3, []string{"1", "2", "3"}, []string{"a", "b", "c"})
	probe("UpdateBatch (UPDATE FROM unnest)", upd, 100, uc, ua)
	probe("DeleteBatch (DELETE USING unnest)", del, 50, da)
	probe("UPDATE ... WHERE id = ANY(array)", "UPDATE public.v4orders SET v = 'any' WHERE id = ANY($1::bigint[])", 100, ua)
	probe("DELETE ... WHERE id = ANY(array)", "DELETE FROM public.v4orders WHERE id = ANY($1::bigint[])", 50, da)
	probe("UPDATE one row, constant key", "UPDATE public.v4orders SET v = $1 WHERE id = $2::bigint", 1, "one", "7")
	probe("UPSERT (ON CONFLICT DO UPDATE)", ins+" ON CONFLICT (id) DO UPDATE SET v = EXCLUDED.v", -1, ua, ua, uc)
	// one-row update statements in a pipeline (one round trip), the form of the applier if the batch update is refused
	{
		if _, err := coord.Exec(ctx, "BEGIN"); err != nil {
			t.Fatal(err)
		}
		_, _ = coord.Exec(ctx, "SET LOCAL ROLE v4user")
		batch := &pgx.Batch{}
		for _, id := range ua {
			batch.Queue("UPDATE public.v4orders SET v = $1 WHERE id = $2::bigint", "pipe"+id, id)
		}
		res := coord.SendBatch(ctx, batch)
		var n int64
		var berr error
		for range ua {
			tag, e := res.Exec()
			if e != nil {
				berr = e
				break
			}
			n += tag.RowsAffected()
		}
		_ = res.Close()
		_, _ = coord.Exec(ctx, "COMMIT")
		t.Logf("d. pipeline of %d one-row updates: rows affected %d, error %v", len(ua), n, berr)
	}
	var nAll, nPipe, nRef int
	if err := coord.QueryRow(ctx, "SELECT count(*), count(*) FILTER (WHERE v LIKE 'pipe%') FROM public.v4orders").Scan(&nAll, &nPipe); err != nil {
		t.Fatal(err)
	}
	if err := coord.QueryRow(ctx, "SELECT count(*) FROM public.v4ref").Scan(&nRef); err != nil {
		t.Fatal(err)
	}
	t.Logf("d. after the probes: orders=%d pipelined-updates-seen=%d ref=%d", nAll, nPipe, nRef)
	for i := range c.Nodes {
		conn := c.Nodes[i].ServicePG("v4db")
		_, _ = conn.Exec(ctx, "SET kingres_shard.enable_routing = off")
		var n int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM public.v4ref").Scan(&n); err != nil || n != 3 {
			t.Errorf("d. the reference table on group %d holds %d rows (%v), wanted 3", i, n, err)
		}
	}

	// -- b. a role that holds the privilege on the coordinator only is refused by the other groups
	if _, err := coord.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	// the coordinator of this session is node 1; v4other holds the privileges on node 0 only, so use the session of node 0 as the coordinator
	_, _ = coord.Exec(ctx, "ROLLBACK")
	c0 := svc[0]
	if _, err := c0.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err := c0.Exec(ctx, "SET LOCAL ROLE v4other"); err != nil {
		t.Fatal(err)
	}
	oa, ob, oc := ids(1001, 1100)
	_, err = c0.Exec(ctx, ins, oa, ob, oc)
	_, _ = c0.Exec(ctx, "ROLLBACK")
	var pe *pgconn.PgError
	switch {
	case err == nil:
		t.Errorf("b. the insert of a role that holds the privilege on the coordinator only was accepted: the other groups did not check the role")
	case errors.As(err, &pe):
		t.Logf("b. refused by the other groups: SQLSTATE %s: %s", pe.Code, pe.Message)
		if pe.Code != "42501" {
			t.Logf("b. note: the SQLSTATE is not 42501")
		}
	default:
		t.Logf("b. refused: %v", err)
	}

	// -- c. CONNECT on the database is needed on every node
	for i := range c.Nodes {
		if _, err := adm[i].Exec(ctx, "REVOKE CONNECT ON DATABASE v4db FROM PUBLIC"); err != nil {
			t.Fatal(err)
		}
		if _, err := adm[i].Exec(ctx, "GRANT CONNECT ON DATABASE v4db TO v4user"); err != nil {
			t.Fatal(err)
		}
		// a cluster role (kingres_ops and the like) may hold CONNECT too and v4other is a member of it: show and withdraw what the catalog lists
		var acl string
		if err := adm[i].QueryRow(ctx, "SELECT coalesce(datacl::text, '') FROM pg_database WHERE datname = 'v4db'").Scan(&acl); err != nil {
			t.Fatal(err)
		}
		t.Logf("c. node %d datacl of v4db: %s", i, acl)
		rows, err := adm[i].Query(ctx, "SELECT r.rolname FROM pg_roles r WHERE r.rolname <> 'v4user' AND r.rolname <> 'kingresd' AND NOT r.rolsuper AND has_database_privilege(r.rolname, 'v4db', 'CONNECT')")
		if err != nil {
			t.Fatal(err)
		}
		var holders []string
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			holders = append(holders, s)
		}
		rows.Close()
		t.Logf("c. node %d roles that can CONNECT (other than v4user): %v", i, holders)
		for _, h := range holders {
			if h != "v4other" && !strings.HasPrefix(h, "pg_") {
				_, _ = adm[i].Exec(ctx, "REVOKE CONNECT ON DATABASE v4db FROM "+pgx.Identifier{h}.Sanitize())
			}
		}
		_, _ = adm[i].Exec(ctx, "REVOKE CONNECT ON DATABASE v4db FROM v4other")
		var can bool
		_ = adm[i].QueryRow(ctx, "SELECT has_database_privilege('v4other', 'v4db', 'CONNECT')").Scan(&can)
		t.Logf("c. node %d v4other can connect: %v", i, can)
	}
	// v4user can still write (CONNECT granted); v4other, which has the privileges on node 0, has no CONNECT anywhere
	local("v4db", 1, "GRANT SELECT, INSERT ON public.v4orders TO v4other")
	local("v4db", 2, "GRANT SELECT, INSERT ON public.v4orders TO v4other")
	// a new backend: a node session that exists already (made before CONNECT was withdrawn) is reused by the router and CONNECT is checked only when a session is opened
	c0 = c.Nodes[0].ServicePG("v4db")
	if _, err := c0.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	_, _ = c0.Exec(ctx, "SET LOCAL ROLE v4user")
	ea, eb, ec := ids(2001, 2010)
	if _, err := c0.Exec(ctx, ins, ea, eb, ec); err != nil {
		t.Errorf("c. v4user with CONNECT on every node: %v", err)
	}
	_, _ = c0.Exec(ctx, "ROLLBACK")
	if _, err := c0.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	_, _ = c0.Exec(ctx, "SET LOCAL ROLE v4other")
	_, err = c0.Exec(ctx, ins, ea, eb, ec)
	_, _ = c0.Exec(ctx, "ROLLBACK")
	if err == nil {
		t.Errorf("c. a role without CONNECT on the other nodes was accepted")
	} else {
		t.Logf("c. a role without CONNECT on the other nodes: %v", err)
	}

	// -- e. what bounds the session
	if _, err := coord.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	_, _ = coord.Exec(ctx, "SET LOCAL ROLE v4user")
	_, _ = coord.Exec(ctx, "RESET ROLE")
	var after string
	if err := coord.QueryRow(ctx, "SELECT current_user").Scan(&after); err != nil {
		t.Fatal(err)
	}
	_, _ = coord.Exec(ctx, "ROLLBACK")
	t.Logf("e. RESET ROLE inside the session returns to %s (the bound is the applier's own statements, R11 and R17, not PostgreSQL's privileges)", after)
	// the interactive path: can the role open a session of its own to the database from a client address?
	uc2, err := c.Nodes[0].PG(ctx, "v4user", userPass, "v4db")
	if err != nil {
		t.Logf("e. an interactive login of v4user to the database with CONNECT: refused (%v)", err)
	} else {
		t.Logf("e. an interactive login of v4user to the database with CONNECT: ACCEPTED (the same exposure as the private database of phase 14c; a reject rule for the private database is needed)")
		_ = uc2.Close(ctx)
	}
	// the rule that the incoming direction will write for its private database: a reject rule for every client address, after the rules of the nodes and of the service
	// role (which come first in the file). The router's sessions arrive with the certificate of a node and must still be accepted.
	curNet := leader.Expect(200, "GET", "/settings/network-access", nil)
	rules := []any{
		map[string]any{"type": "hostssl", "databases": []string{"v4db"}, "users": []string{"v4user"}, "address": "all", "method": "reject", "comment": "V4: private database"},
		map[string]any{"type": "hostnossl", "databases": []string{"v4db"}, "users": []string{"v4user"}, "address": "all", "method": "reject", "comment": "V4: private database"},
	}
	rules = append(rules, curNet["rules"].([]any)...)
	out := leader.Expect(202, "PUT", "/settings/network-access", map[string]any{"revision": curNet["revision"], "tlsRequired": curNet["tlsRequired"], "rules": rules})
	if res := leader.WaitTaskDone(clustertest.TaskID(out), 2*time.Minute); res["state"] != "done" {
		t.Fatalf("the reject rules: %v", res["error"])
	}
	time.Sleep(3 * time.Second)
	if uc3, err := c.Nodes[0].PG(ctx, "v4user", userPass, "v4db"); err == nil {
		_ = uc3.Close(ctx)
		t.Errorf("e. with the reject rules the interactive login of v4user is still accepted")
	} else {
		t.Logf("e. with the reject rules the interactive login of v4user is refused: %v", err)
	}
	c1 := c.Nodes[1].ServicePG("v4db") // a new backend: new node sessions as v4user
	if _, err := c1.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	_, _ = c1.Exec(ctx, "SET LOCAL ROLE v4user")
	fa, fb, fc := ids(3001, 3030)
	if tag, err := c1.Exec(ctx, ins, fa, fb, fc); err != nil || tag.RowsAffected() != 30 {
		t.Errorf("e. with the reject rules the routed insert of v4user (new node sessions): %v %v", tag, err)
	} else {
		t.Logf("e. with the reject rules the routed insert of v4user over new node sessions is accepted (%d rows)", tag.RowsAffected())
	}
	_, _ = c1.Exec(ctx, "ROLLBACK")
}
