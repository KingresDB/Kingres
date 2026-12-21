// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
)

// TestCdcMirrorStockSourceIssue112 is the case of issue 112 on a stock PostgreSQL source (KINGRES_P24_SOURCE_IMAGE: postgres:15, postgres:16 or postgres:17): one server, a
// sharded database, a source login with REPLICATION and CREATE that owns the table (not a superuser), the test of the source, the preflight with the modes auto and initial (it
// failed with 42883 on 15 and 16), the start, the initial copy, a transaction with an update, a delete and an insert, and a second mirror with the incremental snapshot (the
// watermarks are written by pg_logical_emit_message in the form the source has).
func TestCdcMirrorStockSourceIssue112(t *testing.T) {
	if os.Getenv("KINGRES_P24_SOURCE_IMAGE") == "" {
		t.Skip("KINGRES_P24_SOURCE_IMAGE is not set")
	}
	ctx := context.Background()
	t.Setenv("KINGRES_TEST_LIVE_ALLOW_LOOPBACK", "1")
	c := clustertest.FormTLS(t, 1, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "mdb", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	caFile := findFile(leader.DataDir, "ca.crt")
	ca, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	src := startSourcePG(t, c.Root, ca, filepath.Join(filepath.Dir(caFile), "server.crt"), filepath.Join(filepath.Dir(caFile), "server.key"))
	admin := src.admin("postgres")
	var ver string
	if err := admin.QueryRow(ctx, "SHOW server_version").Scan(&ver); err != nil {
		t.Fatal(err)
	}
	t.Logf("source server_version %s", ver)
	for _, s := range []string{"CREATE DATABASE srcdb", "CREATE ROLE mirrorer LOGIN REPLICATION PASSWORD 'mirror-pass-1'"} {
		if _, err := admin.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	sa := src.admin("srcdb")
	for _, s := range []string{"GRANT CREATE ON DATABASE srcdb TO mirrorer", "GRANT CREATE ON SCHEMA public TO mirrorer"} {
		if _, err := sa.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	// the dedicated login makes the tables, as in the report
	dsn, _ := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(src.port)}, pgconninfo.Pair{Key: "user", Value: "mirrorer"},
		pgconninfo.Pair{Key: "dbname", Value: "srcdb"}, pgconninfo.Pair{Key: "sslmode", Value: "disable"})
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Password = "mirror-pass-1"
	sc, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close(ctx)
	sx := func(sql string) {
		t.Helper()
		if _, err := sc.Exec(ctx, sql); err != nil {
			t.Fatalf("source: %s: %v", sql, err)
		}
	}
	for _, tb := range []string{"trades", "trades2"} {
		sx("CREATE TABLE public." + tb + " (id integer PRIMARY KEY, qty integer NOT NULL)")
		sx("INSERT INTO public." + tb + " SELECT n, n FROM generate_series(1,100) AS n")
	}
	leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"cdc": map[string]any{"enabled": true}})
	made := leader.Expect(201, "POST", "/cdc/sources", map[string]any{"name": "srcpg", "kind": "postgres", "host": "127.0.0.1", "port": src.port, "databaseName": "srcdb",
		"userName": "mirrorer", "sslmode": "verify-full", "password": "mirror-pass-1", "rootCertificate": string(src.caPEM)})
	srcID := int64(made["sourceId"].(float64))
	res := leader.Expect(200, "POST", fmt.Sprintf("/cdc/sources/%d/test", srcID), nil)
	if res["code"] != "ok" {
		t.Fatalf("the test of the source: %v\n%s", res, src.log())
	}
	t.Logf("source test: %v", res)

	create := func(name, table, mode string) string {
		m := leader.Expect(201, "POST", "/cdc/mirrors", map[string]any{"name": name, "sourceId": srcID, "databaseName": "mdb", "snapshotMode": mode, "tables": []map[string]any{
			{"sourceSchema": "public", "sourceTable": table, "kind": "distributed", "distribution": map[string]any{"distributionColumn": "id"}}}})
		return fmt.Sprintf("/cdc/mirrors/%d", int64(m["mirrorId"].(float64)))
	}
	preflight := func(path string) string {
		t.Helper()
		tk := leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", path+"/preflight", nil)), 3*time.Minute)
		if tk["state"] != "done" {
			t.Fatalf("preflight %s: %v\n%s", path, tk["error"], src.log())
		}
		got := leader.Expect(200, "GET", path, nil)
		pf, _ := got["preflight"].(map[string]any)
		if got["state"] != "ready" || pf == nil {
			t.Fatalf("after the preflight the mirror is %v (%v), report %v", got["state"], got["stateDetail"], got["preflight"])
		}
		t.Logf("preflight %s: %v", path, pf["items"])
		d, _ := pf["digest"].(string)
		return d
	}
	start := func(path, digest string, ack []string) {
		t.Helper()
		tk := leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", path+"/start", map[string]any{"preflightDigest": digest, "acknowledge": ack})), 8*time.Minute)
		if tk["state"] != "done" {
			t.Fatalf("start %s: %v\n%s\n%s", path, tk["error"], leader.LogTail(60), src.log())
		}
	}
	// mode auto: the preflight alone (the first two runs of the report), then the mirror is deleted
	auto := create("m-auto", "trades", "auto")
	preflight(auto)
	preflight(auto)
	leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "DELETE", auto, nil)), 3*time.Minute)

	// mode initial: preflight, start, the copy, one transaction of three kinds of change
	m1 := create("m-initial", "trades", "initial")
	start(m1, preflight(m1), []string{"source_log_message"}) // the native runner copies every table by the incremental snapshot whatever snapshotMode says
	equal := func(what, table string) {
		t.Helper()
		q := "select count(*)||':'||coalesce(md5(string_agg(id||'|'||qty, ',' order by id)),'') from public." + table
		var want, have string
		if err := sc.QueryRow(ctx, q).Scan(&want); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Minute)
		for time.Now().Before(deadline) {
			chk := leader.ServicePG("mdb")
			err := chk.QueryRow(ctx, q).Scan(&have)
			_ = chk.Close(ctx)
			if err == nil && have == want {
				t.Logf("%s: %s equal (%s)", what, table, want)
				return
			}
			time.Sleep(2 * time.Second)
		}
		t.Fatalf("%s: %s: source %s, target %s\n%s", what, table, want, have, leader.LogTail(60))
	}
	equal("initial copy", "trades")
	tx, err := sc.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"UPDATE public.trades SET qty = qty + 1000 WHERE id <= 10", "DELETE FROM public.trades WHERE id = 50", "INSERT INTO public.trades VALUES (101, 101)"} {
		if _, err := tx.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	equal("one transaction of update, delete and insert", "trades")
	// a rolled back update followed by a committed insert
	tx, _ = sc.Begin(ctx)
	_, _ = tx.Exec(ctx, "UPDATE public.trades SET qty = -1 WHERE id = 1")
	_ = tx.Rollback(ctx)
	sx("INSERT INTO public.trades VALUES (102, 102)")
	equal("rollback then insert", "trades")

	// mode incremental on a second table: the watermarks are messages of the log
	m2 := create("m-incr", "trades2", "incremental")
	start(m2, preflight(m2), []string{"source_log_message"})
	equal("incremental snapshot", "trades2")
	sx("UPDATE public.trades2 SET qty = 0 WHERE id % 2 = 0")
	sx("INSERT INTO public.trades2 VALUES (500, 500)")
	equal("stream after the incremental snapshot", "trades2")
	m := leader.Expect(200, "GET", m2, nil)
	t.Logf("incremental mirror: %v (%v)", m["state"], m["stateDetail"])
}
