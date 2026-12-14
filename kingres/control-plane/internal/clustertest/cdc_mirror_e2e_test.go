// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// The permanent mirror of a PostgreSQL source end to end (phase 25, decision P25-16): a cluster of three servers, a source that is another instance with wal_level logical, and
// one mirror with a distributed table, a reference table and a local table, driven only through the REST operations (source, preflight, start, stop). The data changes on the
// source while the incremental snapshot and the stream run; at the end the three tables of the target equal those of the source row by row, the guard refuses the service role
// on the target, a truncate on the source pauses the mirror (table_blocked), and the stop keeps the tables and removes the slot and the publication from the source.
func TestCdcMirrorPostgresEndToEnd(t *testing.T) {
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
	sx("CREATE TABLE public.orders (id bigint PRIMARY KEY, tenant int NOT NULL, v text, born timestamptz)")
	sx("CREATE TABLE public.refs (id int PRIMARY KEY, v text)")
	sx("CREATE TABLE public.notes (id int PRIMARY KEY, body text)")
	sx("INSERT INTO public.orders SELECT i, i % 7, 'row' || i, '2026-01-01 00:00:00+00'::timestamptz + (i || ' minutes')::interval FROM generate_series(1, 4000) i")
	sx("INSERT INTO public.refs SELECT i, 'ref' || i FROM generate_series(1, 30) i")
	sx("INSERT INTO public.notes SELECT i, 'note' || i FROM generate_series(1, 200) i")

	leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"cdc": map[string]any{"enabled": true}})
	made := leader.Expect(201, "POST", "/cdc/sources", map[string]any{"name": "srcpg", "kind": "postgres", "host": "127.0.0.1", "port": src.port, "databaseName": "srcdb",
		"userName": "mirrorer", "sslmode": "verify-full", "password": "mirror-pass-1", "rootCertificate": string(src.caPEM)})
	srcID := int64(made["sourceId"].(float64))
	if res := leader.Expect(200, "POST", fmt.Sprintf("/cdc/sources/%d/test", srcID), nil); res["code"] != "ok" {
		t.Fatalf("the test of the source: %v\n%s", res, src.log())
	}
	mir := leader.Expect(201, "POST", "/cdc/mirrors", map[string]any{"name": "m1", "sourceId": srcID, "databaseName": "mdb", "tables": []map[string]any{
		{"sourceSchema": "public", "sourceTable": "orders", "kind": "distributed", "distribution": map[string]any{"distributionColumn": "id"}},
		{"sourceSchema": "public", "sourceTable": "refs", "kind": "reference"},
		{"sourceSchema": "public", "sourceTable": "notes", "kind": "local"},
	}})
	mid := int64(mir["mirrorId"].(float64))
	mpath := fmt.Sprintf("/cdc/mirrors/%d", mid)
	failTask := func(what string, res map[string]any) {
		t.Helper()
		if res["state"] != "done" {
			t.Fatalf("%s: %v\n%s\nsource log:\n%s", what, res["error"], leader.LogTail(60), src.log())
		}
	}
	failTask("preflight", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/preflight", nil)), 3*time.Minute))
	got := leader.Expect(200, "GET", mpath, nil)
	pf, _ := got["preflight"].(map[string]any)
	if got["state"] != "ready" || pf == nil {
		t.Fatalf("after the preflight the mirror is %v (%v), report %v", got["state"], got["stateDetail"], got["preflight"])
	}
	t.Logf("preflight: %v", pf["items"])
	digest, _ := pf["digest"].(string)
	failTask("start", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/start", map[string]any{"preflightDigest": digest, "acknowledge": []string{"source_log_message"}})), 8*time.Minute))

	// changes while the snapshot and the stream run
	sx("UPDATE public.orders SET v = 'live-update' WHERE id % 10 = 0")
	sx("DELETE FROM public.orders WHERE id % 97 = 0")
	sx("INSERT INTO public.orders SELECT i, i % 7, 'live' || i, now() FROM generate_series(5001, 5800) i")
	sx("UPDATE public.refs SET v = 'changed' WHERE id < 5")
	sx("INSERT INTO public.notes VALUES (1000, 'late'), (1001, 'later')")
	sx("DELETE FROM public.notes WHERE id < 10")

	state := func(q func(sql string) string) string {
		return q("select count(*)||':'||coalesce(md5(string_agg(id||'|'||tenant||'|'||coalesce(v,'~')||'|'||coalesce(born::text,'~'), ',' order by id)),'') from public.orders") + " / " +
			q("select count(*)||':'||coalesce(md5(string_agg(id||'|'||coalesce(v,'~'), ',' order by id)),'') from public.refs") + " / " +
			q("select count(*)||':'||coalesce(md5(string_agg(id||'|'||coalesce(body,'~'), ',' order by id)),'') from public.notes")
	}
	srcState := func() string {
		return state(func(sql string) string {
			var s string
			if err := sc.QueryRow(ctx, sql).Scan(&s); err != nil {
				t.Fatal(err)
			}
			return s
		})
	}
	tgtState := func() string {
		chk := leader.ServicePG("mdb") // a local table lives on the leader only
		defer chk.Close(ctx)
		return state(func(sql string) string {
			var s string
			if err := chk.QueryRow(ctx, sql).Scan(&s); err != nil {
				return "error: " + err.Error()
			}
			return s
		})
	}
	waitEqual := func(what string, d time.Duration) {
		t.Helper()
		want := srcState()
		var have string
		deadline := time.Now().Add(d)
		for time.Now().Before(deadline) {
			if have = tgtState(); have == want {
				return
			}
			time.Sleep(2 * time.Second)
		}
		m := leader.Expect(200, "GET", mpath, nil)
		tabs := leader.Expect(200, "GET", mpath+"/tables", nil)
		ev := leader.Expect(200, "GET", mpath+"/events", nil)
		t.Fatalf("%s: the target does not equal the source\n source %s\n target %s\nmirror %v (%v)\ntables %v\nevents %v\n%s", what, want, have, m["state"], m["stateDetail"], tabs["items"], ev["items"], leader.LogTail(80))
	}
	waitEqual("after the snapshot and the first changes", 3*time.Minute)
	var m map[string]any
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		if m = leader.Expect(200, "GET", mpath, nil); m["state"] == "streaming" {
			break
		}
	}
	if m["state"] != "streaming" {
		t.Fatalf("the mirror is %v (%v), not streaming; tables %v\n%s", m["state"], m["stateDetail"], leader.Expect(200, "GET", mpath+"/tables", nil)["items"], leader.LogTail(60))
	}

	// the guard: the service role cannot write a mirrored table, whatever the group
	for i, n := range c.Nodes {
		conn := n.ServicePG("mdb")
		_, err := conn.Exec(ctx, "INSERT INTO public.notes VALUES (777777, 'x')")
		_ = conn.Close(ctx)
		if err == nil {
			t.Errorf("server %d: a write by the service role to a mirrored table was accepted", i)
		}
	}

	// a truncate on the source blocks the table and pauses the mirror (P25-6, P25-11); the target keeps its rows
	sx("TRUNCATE public.notes")
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if m = leader.Expect(200, "GET", mpath, nil); m["state"] == "paused" {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if m["state"] != "paused" {
		t.Fatalf("a truncate on the source: the mirror is %v (%v), wanted paused", m["state"], m["stateDetail"])
	}
	tabs := leader.Expect(200, "GET", mpath+"/tables", nil)
	t.Logf("tables after the truncate: %v", tabs["items"])
	var notes int
	chk := c.Nodes[0].ServicePG("mdb")
	if err := chk.QueryRow(ctx, "select count(*) from public.notes").Scan(&notes); err != nil || notes == 0 {
		t.Fatalf("the paused target lost its rows: %d %v", notes, err)
	}
	_ = chk.Close(ctx)
	// apply the truncate now: the mirror resumes and the source equals the target again
	leader.Expect(200, "POST", mpath+"/tables/public/notes/apply-truncate", nil)
	sx("INSERT INTO public.notes VALUES (2000, 'after')")
	waitEqual("after the truncate was applied", 3*time.Minute)

	// the stop keeps the tables and removes the slot and the publication of the source
	failTask("stop", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/stop", map[string]any{"tables": "keep", "confirm": "stop the mirror"})), 5*time.Minute))
	if m = leader.Expect(200, "GET", mpath, nil); m["state"] != "stopped" {
		t.Fatalf("after the stop the mirror is %v (%v)", m["state"], m["stateDetail"])
	}
	var slots, pubs int
	if err := sc.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_replication_slots WHERE slot_name LIKE 'kingres%'), (SELECT count(*) FROM pg_publication WHERE pubname LIKE 'kingres%')`).Scan(&slots, &pubs); err != nil {
		t.Fatal(err)
	}
	if slots != 0 || pubs != 0 {
		t.Errorf("the source keeps %d slots and %d publications of the mirror", slots, pubs)
	}
	if got, want := tgtState(), srcState(); got != want {
		t.Errorf("the kept tables differ from the source:\n source %s\n target %s", want, got)
	}
	var left int
	conn := c.Nodes[0].ServicePG("mdb")
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_trigger WHERE tgname LIKE 'kingres_mirror%'").Scan(&left); err == nil && left != 0 {
		t.Logf("the coordinator still has %d mirror triggers after a stop that keeps the tables", left)
	}
	_ = conn.Close(ctx)
}
