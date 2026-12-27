// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// A column of a PostgreSQL source that a sequence belongs to and that takes NULL (a serial after DROP NOT NULL, or a sequence with OWNED BY): the target column takes NULL too and is no
// identity column, the rows with NULL arrive from the first copy and from the stream, and the cutover reports the sequence (nullable_column) and lists the default. A NOT NULL serial is
// still made an identity column.
func TestCdcMirrorPostgresNullableSequence(t *testing.T) {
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
	sx := func(sql string) {
		t.Helper()
		if _, err := sc.Exec(ctx, sql); err != nil {
			t.Fatalf("source: %s: %v", sql, err)
		}
	}
	for _, tb := range []string{"big", "small"} {
		sx("CREATE TABLE public." + tb + " (id serial PRIMARY KEY, n serial, v text)")
		sx("ALTER TABLE public." + tb + " ALTER COLUMN n DROP NOT NULL")
		sx("CREATE SEQUENCE public." + tb + "_o_seq")
		sx("ALTER TABLE public." + tb + " ADD o integer DEFAULT nextval('public." + tb + "_o_seq')")
		sx("ALTER SEQUENCE public." + tb + "_o_seq OWNED BY public." + tb + ".o")
		sx("INSERT INTO public." + tb + " (v) SELECT 'r' || i FROM generate_series(1, 200) i")
		sx("INSERT INTO public." + tb + " (n, o, v) VALUES (NULL, NULL, 'null-copy')")
	}

	// a table as a mirror of an older release has it: the target column is an identity although the source column takes NULL (here NOT NULL is dropped after the mirror made the column)
	sx("CREATE TABLE public.old (id serial PRIMARY KEY, n serial, v text)")
	sx("INSERT INTO public.old (v) SELECT 'r' || i FROM generate_series(1, 20) i")

	leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"cdc": map[string]any{"enabled": true, "cutover": map[string]any{"quietSeconds": 5}}})
	made := leader.Expect(201, "POST", "/cdc/sources", map[string]any{"name": "srcpg", "kind": "postgres", "host": "127.0.0.1", "port": src.port, "databaseName": "srcdb",
		"userName": "mirrorer", "sslmode": "verify-full", "password": "mirror-pass-1", "rootCertificate": string(src.caPEM)})
	mir := leader.Expect(201, "POST", "/cdc/mirrors", map[string]any{"name": "m1", "sourceId": int64(made["sourceId"].(float64)), "databaseName": "mdb", "tables": []map[string]any{
		{"sourceSchema": "public", "sourceTable": "big", "kind": "distributed", "distribution": map[string]any{"distributionColumn": "id"}},
		{"sourceSchema": "public", "sourceTable": "small", "kind": "local"},
		{"sourceSchema": "public", "sourceTable": "old", "kind": "local"},
	}})
	mpath := fmt.Sprintf("/cdc/mirrors/%d", int64(mir["mirrorId"].(float64)))
	taskOK := func(what string, res map[string]any) {
		t.Helper()
		if res["state"] != "done" {
			t.Fatalf("%s: %v\n%s", what, res["error"], leader.LogTail(80))
		}
	}
	taskOK("preflight", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/preflight", nil)), 3*time.Minute))
	pf, _ := leader.Expect(200, "GET", mpath, nil)["preflight"].(map[string]any)
	taskOK("start", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/start", map[string]any{"preflightDigest": pf["digest"], "acknowledge": []string{"source_log_message"}})), 8*time.Minute))
	rows := func(tb string) string {
		t.Helper()
		tc := leader.ServicePG("mdb")
		defer tc.Close(ctx)
		var s string
		if err := tc.QueryRow(ctx, "SELECT count(*) || ':' || count(*) FILTER (WHERE n IS NULL AND o IS NULL) FROM public."+tb).Scan(&s); err != nil {
			return "error: " + err.Error()
		}
		return s
	}
	waitRows := func(want string) {
		t.Helper()
		for _, tb := range []string{"big", "small"} {
			var got string
			for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
				if got = rows(tb); got == want {
					break
				}
			}
			if got != want {
				m := leader.Expect(200, "GET", mpath, nil)
				t.Fatalf("%s has %s rows:NULL rows, want %s; the mirror is %v (%v); %v\n%s", tb, got, want, m["state"], m["stateDetail"], leader.Expect(200, "GET", mpath+"/events", nil)["items"], leader.LogTail(40))
			}
		}
	}
	waitRows("201:1")
	sx("ALTER TABLE public.old ALTER COLUMN n DROP NOT NULL")
	for _, tb := range []string{"big", "small"} {
		sx("INSERT INTO public." + tb + " (n, o, v) VALUES (NULL, NULL, 'null-stream')")
		sx("UPDATE public." + tb + " SET n = NULL, o = NULL WHERE v = 'r7'")
	}
	waitRows("202:3")

	taskOK("plan", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover/plan", nil)), 3*time.Minute))
	cut := leader.Expect(200, "GET", mpath+"/cutover", nil)
	plan, _ := cut["plan"].(map[string]any)
	t.Logf("plan: sequences %v; not carried %v", plan["sequences"], plan["notCarried"])
	var acks []string
	reported := 0
	seqs, _ := plan["sequences"].([]any)
	for _, x := range seqs {
		s, _ := x.(map[string]any)
		if s["disposition"] == "reported" && s["reason"] == "nullable_column" {
			reported++
			acks = append(acks, fmt.Sprint(s["needsAck"]))
		}
	}
	if len(seqs) != 8 || reported != 4 {
		t.Fatalf("want 8 sequences of which 4 are reported as nullable_column: %v", seqs)
	}
	for _, want := range []string{"public.big: default of column n (next value of ", "public.big: default of column o (next value of ", "public.small: default of column n (next value of ", "public.small: default of column o (next value of "} {
		if !strings.Contains(fmt.Sprint(plan["notCarried"]), want) {
			t.Errorf("notCarried lacks %q: %v", want, plan["notCarried"])
		}
	}
	if strings.Contains(fmt.Sprint(plan["notCarried"]), "public.old: default of column n") {
		t.Errorf("the column that is an identity already must keep its sequence: %v", plan["notCarried"])
	}
	sx("ALTER DATABASE srcdb SET default_transaction_read_only = on")
	time.Sleep(8 * time.Second)
	taskOK("cutover", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover", map[string]any{"confirm": "the writers of the source are stopped",
		"planDigest": cut["planDigest"], "verification": "checksums", "owner": clustertest.AdminUser, "acknowledge": acks})), 8*time.Minute))
	taskOK("finish", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/finish", map[string]any{"confirm": "finish the mirror: this cannot be undone", "owner": clustertest.AdminUser})), 8*time.Minute))
	chk := leader.MustPG(clustertest.AdminUser, clustertest.AdminPass, "mdb")
	defer chk.Close(ctx)
	var old string
	if err := chk.QueryRow(ctx, "INSERT INTO public.old (v) VALUES ('after') RETURNING (id > 20) || ',' || (n > 20)").Scan(&old); err != nil || old != "true,true" {
		t.Errorf("a new row of the table with the identity column of an older release: %q %v", old, err)
	}
	for _, tb := range []string{"big", "small"} {
		var got string
		if err := chk.QueryRow(ctx, "SELECT string_agg(attname || '=' || attnotnull || ',' || (attidentity <> ''), ';' ORDER BY attname) FROM pg_attribute WHERE attrelid = 'public."+tb+"'::regclass AND attname IN ('id', 'n', 'o')").Scan(&got); err != nil || got != "id=true,true;n=false,false;o=false,false" {
			t.Errorf("the columns of %s: %q %v", tb, got, err)
		}
		if _, err := chk.Exec(ctx, "INSERT INTO public."+tb+" (v) VALUES ('after')"); err != nil {
			t.Errorf("a new row of %s: %v", tb, err)
		}
		if err := chk.QueryRow(ctx, "SELECT (id > 200) || ',' || (n IS NULL) || ',' || (o IS NULL) FROM public."+tb+" WHERE v = 'after'").Scan(&got); err != nil || got != "true,true,true" {
			t.Errorf("a new row of %s: %q %v", tb, got, err)
		}
	}
}
