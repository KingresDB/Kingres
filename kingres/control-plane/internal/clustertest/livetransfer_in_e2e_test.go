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

// The incoming live transfer end to end (phase 24): an external PostgreSQL server (the source, wal_level logical, TLS) is read into a cluster of three servers through
// the real service: the report, the start, the private database with the structure and the distribution, the copy of every table, the postcopy, the stream, changes
// on the source, and the abandon. The data of the cluster is compared with the source by md5 of the rows.
func TestLiveTransferIncomingEndToEnd(t *testing.T) {
	t.Setenv("KINGRES_TEST_LIVE_ALLOW_LOOPBACK", "1")
	ctx := context.Background()
	c := clustertest.FormTLS(t, 3, nil, nil)
	leader := c.Leader()
	for _, n := range c.Nodes {
		n.Login(clustertest.AdminUser, clustertest.AdminPass)
	}
	leader.Expect(201, "POST", "/roles", map[string]any{"name": "inuser", "password": "IN-Passw0rd-user-1", "clusterRoles": []string{"kingres_admin"}})
	caFile := findFile(leader.DataDir, "ca.crt")
	if caFile == "" {
		t.Fatal("the root certificate of the cluster is not found")
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	src := startExternalPG(t, c.Root, ca, filepath.Join(filepath.Dir(caFile), "server.crt"), filepath.Join(filepath.Dir(caFile), "server.key"))
	admin := src.admin("postgres")
	for _, s := range []string{"CREATE DATABASE srcdb", "CREATE ROLE puller LOGIN REPLICATION PASSWORD 'puller-pass-1'"} {
		if _, err := admin.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	sc := src.admin("srcdb")
	sx := func(sql string) {
		t.Helper()
		if _, err := sc.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for _, s := range []string{
		"CREATE TABLE public.ia (id bigint PRIMARY KEY, tenant int NOT NULL, v text)",
		"CREATE TABLE public.ib (id int PRIMARY KEY, a_id bigint REFERENCES public.ia (id), note text)",
		"CREATE TABLE public.nk (a int, b text)",
		"INSERT INTO public.ia SELECT g, g % 5, 'v' || g FROM generate_series(1, 300) g",
		"INSERT INTO public.ib SELECT g, g, 'n' || g FROM generate_series(1, 50) g",
		"INSERT INTO public.nk SELECT g, 'k' || g FROM generate_series(1, 20) g",
		"GRANT SELECT ON ALL TABLES IN SCHEMA public TO puller", "GRANT CREATE ON DATABASE srcdb TO puller", "ALTER TABLE public.ia OWNER TO puller", "ALTER TABLE public.ib OWNER TO puller", "ALTER TABLE public.nk OWNER TO puller",
	} {
		sx(s)
	}
	leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"liveTransfer": map[string]any{"enabled": true}})
	made := leader.Expect(201, "POST", "/transfer-connections", map[string]any{"name": "srcdb", "purpose": "source", "host": "127.0.0.1", "port": src.port, "databaseName": "srcdb",
		"userName": "puller", "sslmode": "verify-full", "password": "puller-pass-1", "rootCertificate": string(src.caPEM)})
	conn := int64(made["connectionId"].(float64))
	if res := leader.Expect(200, "POST", fmt.Sprintf("/transfer-connections/%d/test", conn), nil); res["code"] != "ok" {
		t.Fatalf("the test of the connection: %v\n%s", res, src.log())
	}
	// the requesting role is the one that starts (it owns what is made)
	if !leader.Login("inuser", "IN-Passw0rd-user-1") {
		t.Fatal("the requesting role cannot log in")
	}
	in := leader
	prev := in.Expect(200, "POST", "/live-transfers/incoming/preview", map[string]any{"databaseName": "landed", "connectionId": conn})
	t.Logf("preview: %v", prev["report"])
	out := in.Expect(201, "POST", "/live-transfers/incoming", map[string]any{"databaseName": "landed", "connectionId": conn, "acknowledge": []string{"insert_only:public.nk"}})
	id := int64(out["transferId"].(float64))
	leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	wait := func(d time.Duration, want string) map[string]any {
		t.Helper()
		deadline := time.Now().Add(d)
		var last map[string]any
		for time.Now().Before(deadline) {
			last = leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d", id), nil)
			if last["state"] == want {
				return last
			}
			if s := fmt.Sprint(last["state"]); s == "failed" || s == "broken" || s == "abandoned" {
				break
			}
			time.Sleep(3 * time.Second)
		}
		t.Fatalf("the transfer is %v (%v), wanted %s\n%s\nsource log:\n%s", last["state"], last["stateDetail"], want, leader.LogTail(120), src.log())
		return nil
	}
	wait(8*time.Minute, "streaming")
	priv := privateNameOf(t, c, id)
	state := func(get func(string) string) string {
		return get("select count(*)||':'||coalesce(md5(string_agg(id||'|'||tenant||'|'||coalesce(v,'~'), ',' order by id)),'') from public.ia") + " / " +
			get("select count(*)||':'||coalesce(md5(string_agg(id||'|'||coalesce(a_id::text,'~')||'|'||coalesce(note,'~'), ',' order by id)),'') from public.ib") + " / " +
			get("select count(*)||':'||coalesce(md5(string_agg(a||'|'||coalesce(b,'~'), ',' order by a)),'') from public.nk")
	}
	srcState := func() string {
		return state(func(q string) string {
			var s string
			if err := sc.QueryRow(ctx, q).Scan(&s); err != nil {
				t.Fatal(err)
			}
			return s
		})
	}
	dstState := func() string {
		coord := c.Nodes[0].ServicePG(priv)
		return state(func(q string) string {
			var s string
			if err := coord.QueryRow(ctx, q).Scan(&s); err != nil {
				return "error: " + err.Error()
			}
			return s
		})
	}
	// changes on the source while the stream runs
	for _, s := range []string{
		"INSERT INTO public.ia SELECT g, g % 5, 'live' || g FROM generate_series(301, 400) g",
		"UPDATE public.ia SET v = 'upd' WHERE id BETWEEN 10 AND 60",
		"DELETE FROM public.ia WHERE id BETWEEN 200 AND 220 AND id NOT IN (SELECT a_id FROM public.ib)",
		"UPDATE public.ia SET id = id + 100000 WHERE id BETWEEN 250 AND 255",
		"UPDATE public.ib SET note = NULL WHERE id % 5 = 0",
		"INSERT INTO public.nk VALUES (99, 'late')",
	} {
		sx(s)
	}
	want := srcState()
	var got string
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if got = dstState(); got == want {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if got != want {
		t.Fatalf("the data differs:\nsource  %s\ncluster %s\n%s", want, got, leader.LogTail(80))
	}
	rep := leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d/report", id), nil)
	t.Logf("report: %v", rep["tables"])
	for _, tb := range rep["tables"].([]any) {
		m := tb.(map[string]any)
		if m["path"] == nil || m["path"] == "" {
			t.Errorf("table %v has no path in the report", m["name"])
		}
	}
	leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/abandon", id), map[string]any{})
	wait(3*time.Minute, "abandoned")
	var n int
	if err := sc.QueryRow(ctx, "SELECT (SELECT count(*) FROM pg_replication_slots WHERE slot_name LIKE 'kingres_xfer_%') + (SELECT count(*) FROM pg_publication WHERE pubname LIKE 'kingres_xfer_%')").Scan(&n); err != nil || n != 0 {
		t.Errorf("left on the source: %d %v", n, err)
	}
}

// privateNameOf reads the name of the private database of a transfer from the catalog of the first server.
func privateNameOf(t *testing.T, c *clustertest.Cluster, id int64) string {
	t.Helper()
	var name string
	pc := c.Nodes[0].ServicePG("postgres")
	if err := pc.QueryRow(context.Background(), "SELECT datname FROM pg_database WHERE datname LIKE $1", fmt.Sprintf("kingres_transfer_%d_%%", id)).Scan(&name); err != nil {
		t.Fatalf("the private database: %v", err)
	}
	return name
}
