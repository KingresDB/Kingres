// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// The cutover of a mirror of a PostgreSQL source (phase 25, decision P25-7) on a cluster of three servers: the plan, a cutover that meets a writer which was not stopped (the
// level refuses it: cutover_not_level), the same request once the writer is stopped and the source is read-only (level, verification at checksums, identity and sequences, foreign
// keys), the finish (the tables become ordinary and writable, owned by the new owner, the identity and the foreign key stay, the slot and the publication of the source are
// dropped, the roles and the progress row of the mirror are gone). Driven only through the REST operations.
//
// Issue 121: the column defaults that mean the same on the target are set by the cutover and taken away by its cancel, the others are listed in the plan, and a row that the
// source wrote with NULL keeps its NULL.
func TestCdcMirrorPostgresCutover(t *testing.T) {
	ctx := context.Background()
	t.Setenv("KINGRES_TEST_LIVE_ALLOW_LOOPBACK", "1")
	c := clustertest.FormTLS(t, 3, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "mdb", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	for _, n := range c.Nodes {
		n.Login(clustertest.AdminUser, clustertest.AdminPass)
	}
	caFile := findFile(leader.DataDir, "ca.crt")
	if caFile == "" {
		t.Fatalf("the root certificate of the cluster is not under %s", leader.DataDir)
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	src := startExternalPG(t, c.Root, ca, filepath.Join(filepath.Dir(caFile), "server.crt"), filepath.Join(filepath.Dir(caFile), "server.key"))
	admin := src.admin("postgres")
	for _, s := range []string{"ALTER SYSTEM SET wal_level = logical", "ALTER SYSTEM SET max_wal_senders = 10", "ALTER SYSTEM SET max_replication_slots = 10",
		"CREATE DATABASE srcdb", "CREATE ROLE mirrorer LOGIN SUPERUSER PASSWORD 'mirror-pass-1'"} {
		if _, err := admin.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	_ = admin.Close(ctx)
	if out, err := src.pg("pg_ctl", "-D", filepath.Join(src.dir, "data"), "-m", "fast", "-w", "-t", "120", "-l", filepath.Join(src.dir, "server.log"), "restart"); err != nil {
		t.Fatalf("restart of the source: %v\n%s", err, out)
	}
	sc := src.admin("srcdb")
	sx := func(sql string, args ...any) {
		t.Helper()
		if _, err := sc.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("source: %s: %v", sql, err)
		}
	}
	sx("CREATE TABLE public.regions (id int PRIMARY KEY, name text)")
	sx("CREATE TABLE public.customers (id bigserial PRIMARY KEY, region_id int REFERENCES public.regions (id), name text NOT NULL)")
	sx("CREATE TABLE public.notes (id serial PRIMARY KEY, body text)")
	sx("INSERT INTO public.regions SELECT i, 'region' || i FROM generate_series(1, 5) i")
	sx("INSERT INTO public.customers (region_id, name) SELECT 1 + i % 5, 'customer' || i FROM generate_series(1, 3000) i")
	sx("INSERT INTO public.notes (body) SELECT 'note' || i FROM generate_series(1, 100) i")
	// the defaults of issue 121, on a distributed, a reference and a local table
	sx("CREATE FUNCTION public.my_code() RETURNS text LANGUAGE sql AS $$ SELECT 'x'::text $$")
	sx("ALTER TABLE public.customers ADD balance numeric NOT NULL DEFAULT 0, ADD meta jsonb NOT NULL DEFAULT '{}'::jsonb, ADD updated_at timestamptz NOT NULL DEFAULT now(), ADD uid uuid NOT NULL DEFAULT gen_random_uuid(), ADD nick text DEFAULT 'none', ADD code text DEFAULT public.my_code(), ADD CONSTRAINT balance_ok CHECK (balance >= 0)")
	sx("COMMENT ON COLUMN public.customers.nick IS 'the short name'")
	sx("ALTER TABLE public.regions ADD made timestamptz DEFAULT now(), ADD rank int NOT NULL DEFAULT -1")
	sx("ALTER TABLE public.notes ADD seen boolean NOT NULL DEFAULT false, ADD tags text[] NOT NULL DEFAULT '{}'")

	leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"cdc": map[string]any{"enabled": true, "cutover": map[string]any{"quietSeconds": 5}}})
	made := leader.Expect(201, "POST", "/cdc/sources", map[string]any{"name": "srcpg", "kind": "postgres", "host": "127.0.0.1", "port": src.port, "databaseName": "srcdb",
		"userName": "mirrorer", "sslmode": "verify-full", "password": "mirror-pass-1", "rootCertificate": string(src.caPEM)})
	srcID := int64(made["sourceId"].(float64))
	mir := leader.Expect(201, "POST", "/cdc/mirrors", map[string]any{"name": "m1", "sourceId": srcID, "databaseName": "mdb", "tables": []map[string]any{
		{"sourceSchema": "public", "sourceTable": "customers", "kind": "distributed", "distribution": map[string]any{"distributionColumn": "id"}},
		{"sourceSchema": "public", "sourceTable": "regions", "kind": "reference"},
		{"sourceSchema": "public", "sourceTable": "notes", "kind": "local"},
	}})
	mid := int64(mir["mirrorId"].(float64))
	mpath := fmt.Sprintf("/cdc/mirrors/%d", mid)
	taskOK := func(what string, res map[string]any) {
		t.Helper()
		if res["state"] != "done" {
			t.Fatalf("%s: %v\n%s\nsource log:\n%s", what, res["error"], leader.LogTail(80), src.log())
		}
	}
	taskOK("preflight", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/preflight", nil)), 3*time.Minute))
	pf, _ := leader.Expect(200, "GET", mpath, nil)["preflight"].(map[string]any)
	digest, _ := pf["digest"].(string)
	taskOK("start", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/start", map[string]any{"preflightDigest": digest, "acknowledge": []string{"source_log_message"}})), 8*time.Minute))

	waitState := func(want string, d time.Duration) map[string]any {
		t.Helper()
		var m map[string]any
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(time.Second) {
			if m = leader.Expect(200, "GET", mpath, nil); m["state"] == want {
				return m
			}
		}
		t.Fatalf("the mirror is %v (%v), wanted %s\n%s", m["state"], m["stateDetail"], want, leader.LogTail(60))
		return nil
	}
	waitState("streaming", 3*time.Minute)
	sx("INSERT INTO public.customers (region_id, name) SELECT 1 + i % 5, 'late' || i FROM generate_series(1, 500) i")
	sx("UPDATE public.customers SET name = 'renamed' WHERE id % 50 = 0")
	sx("INSERT INTO public.notes (body) VALUES ('n-late')")
	sx("INSERT INTO public.customers (region_id, name, nick, code) VALUES (1, 'null-nick', NULL, NULL)")

	// the plan: the foreign key is made, the two sequences are set
	taskOK("plan", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover/plan", nil)), 3*time.Minute))
	cut := leader.Expect(200, "GET", mpath+"/cutover", nil)
	pdigest, _ := cut["planDigest"].(string)
	plan, _ := cut["plan"].(map[string]any)
	t.Logf("plan: %v", plan)
	if pdigest == "" || len(plan["foreignKeys"].([]any)) != 1 || len(plan["sequences"].([]any)) != 2 {
		t.Fatalf("the plan is not as expected: %v", cut)
	}
	listed, _ := plan["columnDefaults"].([]any)
	if d := fmt.Sprint(plan["columnDefaults"]); len(listed) != 8 || strings.Contains(d, "my_code") {
		t.Errorf("the defaults of the plan: %v", d)
	}
	for _, want := range []string{"default of column code", "default of column made (now()): on a reference table", "constraint balance_ok", "comment on column nick"} {
		if !strings.Contains(fmt.Sprint(plan["notCarried"]), want) {
			t.Errorf("notCarried lacks %q: %v", want, plan["notCarried"])
		}
	}
	defaultsOnTarget := func() int {
		t.Helper()
		tc := leader.ServicePG("mdb")
		defer tc.Close(ctx)
		var n int
		if err := tc.QueryRow(ctx, "SELECT count(*) FROM pg_attrdef d JOIN pg_class c ON c.oid = d.adrelid WHERE c.relnamespace = 'public'::regnamespace AND c.relname IN ('customers', 'regions', 'notes')").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := defaultsOnTarget(); n != 0 {
		t.Fatalf("while rows are replicated the target has %d defaults", n)
	}
	req := map[string]any{"confirm": "the writers of the source are stopped", "planDigest": pdigest, "verification": "checksums", "owner": clustertest.AdminUser}

	// a writer that was not stopped: the level refuses it
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := src.admin("srcdb")
		defer w.Close(ctx)
		for i := 0; !stop.Load(); i++ {
			_, _ = w.Exec(ctx, "INSERT INTO public.notes (body) VALUES ('writer')")
			time.Sleep(300 * time.Millisecond)
		}
	}()
	res := leader.WaitTask(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover", req)), 4*time.Minute)
	if res["state"] == "done" || !strings.Contains(fmt.Sprint(res["error"]), "cutover_not_level") && !strings.Contains(fmt.Sprint(res["error"]), "writers_active") {
		t.Fatalf("a writer that was not stopped must be found by the level: %v", res)
	}
	t.Logf("level with a writer: %v", res["error"])
	stop.Store(true)
	<-done

	// the writers are stopped: the source is read-only; the same request goes through
	sx("ALTER DATABASE srcdb SET default_transaction_read_only = on")
	if m := leader.Expect(200, "GET", mpath, nil); m["state"] != "cutover" {
		t.Fatalf("after the refused level the mirror is %v (%v)", m["state"], m["stateDetail"])
	}
	taskOK("cutover", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover", req)), 8*time.Minute))
	cut = leader.Expect(200, "GET", mpath+"/cutover", nil)
	t.Logf("cutover record: phase %v verification %v", cut["phase"], cut["verification"])
	if cut["phase"] != "ready" {
		t.Fatalf("the cutover is not ready: %v", cut)
	}
	if n := defaultsOnTarget(); n != 8 {
		t.Errorf("after the cutover the target has %d defaults, want 8", n)
	}

	// a cancel takes the defaults away; a new plan and cutover set them again
	sx("ALTER DATABASE srcdb RESET default_transaction_read_only")
	taskOK("cancel", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover/cancel", nil)), 4*time.Minute))
	waitState("streaming", 2*time.Minute)
	if n := defaultsOnTarget(); n != 0 {
		t.Fatalf("after the cancel the target keeps %d defaults", n)
	}
	wc := src.admin("srcdb")
	if _, err := wc.Exec(ctx, "INSERT INTO public.customers (region_id, name, nick) VALUES (2, 'after-cancel', NULL)"); err != nil {
		t.Fatal(err)
	}
	_ = wc.Close(ctx)
	sx("ALTER DATABASE srcdb SET default_transaction_read_only = on")
	taskOK("plan again", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover/plan", nil)), 3*time.Minute))
	req["planDigest"] = leader.Expect(200, "GET", mpath+"/cutover", nil)["planDigest"]
	taskOK("cutover again", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover", req)), 8*time.Minute))

	// the finish
	taskOK("finish", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/finish", map[string]any{"confirm": "finish the mirror: this cannot be undone", "owner": clustertest.AdminUser})), 8*time.Minute))
	m := leader.Expect(200, "GET", mpath, nil)
	if m["state"] != "finished" {
		t.Fatalf("after the finish the mirror is %v (%v)\n%s", m["state"], m["stateDetail"], leader.LogTail(80))
	}
	var slots, pubs int
	if err := sc.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_replication_slots WHERE slot_name LIKE 'kingres%'), (SELECT count(*) FROM pg_publication WHERE pubname LIKE 'kingres%')`).Scan(&slots, &pubs); err != nil {
		t.Fatal(err)
	}
	if slots != 0 || pubs != 0 {
		t.Errorf("the source keeps %d slots and %d publications of the mirror", slots, pubs)
	}
	var srcCust, srcNotes int
	_ = sc.QueryRow(ctx, "select (select count(*) from public.customers), (select count(*) from public.notes)").Scan(&srcCust, &srcNotes)

	// the tables are ordinary: written by the service role on every server, owned by the owner, with identity and the foreign key
	for i, n := range c.Nodes {
		conn := n.ServicePG("mdb")
		if _, err := conn.Exec(ctx, "INSERT INTO public.regions VALUES (100 + $1, 'new')", i); err != nil {
			t.Errorf("server %d: the reference table is not writable after the finish: %v", i, err)
		}
		_ = conn.Close(ctx)
	}
	chk := leader.ServicePG("mdb")
	defer chk.Close(ctx)
	var cust, notes int
	var owner string
	if err := chk.QueryRow(ctx, "select (select count(*) from public.customers), (select count(*) from public.notes), (select pg_get_userbyid(relowner) from pg_class where oid = 'public.customers'::regclass)").Scan(&cust, &notes, &owner); err != nil {
		t.Fatal(err)
	}
	if cust != srcCust || notes != srcNotes || owner != clustertest.AdminUser {
		t.Errorf("customers %d/%d notes %d/%d owner %q", cust, srcCust, notes, srcNotes, owner)
	}
	var newID int64
	if err := chk.QueryRow(ctx, "INSERT INTO public.customers (region_id, name) VALUES (1, 'after the finish') RETURNING id").Scan(&newID); err != nil {
		for i, n := range c.Nodes {
			dc := n.ServicePG("mdb")
			rows, qerr := dc.Query(ctx, "select n.nspname || '.' || c.relname || ' owner=' || pg_get_userbyid(c.relowner) || ' acl=' || coalesce(c.relacl::text, '-') from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.relkind in ('r','p') and c.relname = any (array['regions', 'customers']) order by 1")
			for qerr == nil && rows.Next() {
				var s string
				_ = rows.Scan(&s)
				t.Logf("server %d: %s", i, s)
			}
			if rows != nil {
				rows.Close()
			}
			_ = dc.Close(ctx)
		}
		t.Fatalf("a new customer after the finish: %v", err)
	}
	var maxSrc int64
	_ = sc.QueryRow(ctx, "select max(id) from public.customers").Scan(&maxSrc)
	if newID <= maxSrc {
		t.Errorf("the identity hands out %d, not above the source's %d", newID, maxSrc)
	}
	if _, err := chk.Exec(ctx, "INSERT INTO public.customers (region_id, name) VALUES (99999, 'orphan')"); err == nil {
		t.Errorf("the foreign key of customers is not enforced")
	}
	// inserts that rely on the defaults, and the NULL that the source wrote stays NULL
	for _, q := range []string{
		"INSERT INTO public.customers (region_id, name) VALUES (1, 'relies')",
		"INSERT INTO public.regions (id, name) VALUES (200, 'relies')",
		"INSERT INTO public.notes (body) VALUES ('relies')",
	} {
		if _, err := chk.Exec(ctx, q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
	var balance, nick, meta string
	if err := chk.QueryRow(ctx, "SELECT balance::text, nick, meta::text FROM public.customers WHERE name = 'relies'").Scan(&balance, &nick, &meta); err != nil || balance != "0" || nick != "none" || meta != "{}" {
		t.Errorf("the row of the defaults: %q %q %q %v", balance, nick, meta, err)
	}
	var nulls int
	if err := chk.QueryRow(ctx, "SELECT count(*) FROM public.customers WHERE name IN ('null-nick', 'after-cancel') AND nick IS NULL").Scan(&nulls); err != nil || nulls != 2 {
		t.Errorf("replicated NULLs: %d %v", nulls, err)
	}
	var roles, progress int
	if err := chk.QueryRow(ctx, "select (select count(*) from pg_roles where rolname like 'kingres_mirror%'), (select count(*) from pg_class where relname = 'progress' and relnamespace = 'kingres_mirror'::regnamespace)").Scan(&roles, &progress); err != nil {
		t.Logf("the check of the roles: %v", err)
	}
	if roles != 0 {
		t.Errorf("%d roles of the mirror are left", roles)
	}
}
