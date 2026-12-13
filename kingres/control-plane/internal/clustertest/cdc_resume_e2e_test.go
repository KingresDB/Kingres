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

// The snapshot cursor of a mirror survives a crash of the leader (phase 25, design section 7): kingresd is killed while the snapshot of a large table is half way, started again,
// and the table is not copied from the beginning: the progress row held the cursor of the chunk that committed last, the snapshot goes on from it, and at the end the target
// equals the source. "Not restarted" is shown by the count of rows copied: a restart from the first row would copy the rows of the first run again, a resume only the chunk that
// was open.
func TestCdcMirrorSnapshotResumesAfterACrash(t *testing.T) {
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
	const total = 400000
	if _, err := sc.Exec(ctx, "CREATE TABLE public.big (id bigint PRIMARY KEY, payload text)"); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.Exec(ctx, fmt.Sprintf("INSERT INTO public.big SELECT i, repeat(md5(i::text), 3) FROM generate_series(1, %d) i", total)); err != nil {
		t.Fatal(err)
	}
	leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"cdc": map[string]any{"enabled": true, "snapshot": map[string]any{"chunkRows": 2000}}})
	made := leader.Expect(201, "POST", "/cdc/sources", map[string]any{"name": "srcpg", "kind": "postgres", "host": "127.0.0.1", "port": src.port, "databaseName": "srcdb",
		"userName": "mirrorer", "sslmode": "verify-full", "password": "mirror-pass-1", "rootCertificate": string(src.caPEM)})
	srcID := int64(made["sourceId"].(float64))
	mir := leader.Expect(201, "POST", "/cdc/mirrors", map[string]any{"name": "m1", "sourceId": srcID, "databaseName": "mdb", "tables": []map[string]any{
		{"sourceSchema": "public", "sourceTable": "big", "kind": "distributed", "distribution": map[string]any{"distributionColumn": "id"}},
	}})
	mpath := fmt.Sprintf("/cdc/mirrors/%d", int64(mir["mirrorId"].(float64)))
	if res := leader.WaitTask(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/preflight", nil)), 3*time.Minute); res["state"] != "done" {
		t.Fatalf("preflight: %v", res["error"])
	}
	pf, _ := leader.Expect(200, "GET", mpath, nil)["preflight"].(map[string]any)
	digest, _ := pf["digest"].(string)
	if res := leader.WaitTask(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/start", map[string]any{"preflightDigest": digest, "acknowledge": []string{"source_log_message"}})), 8*time.Minute); res["state"] != "done" {
		t.Fatalf("start: %v\n%s", res["error"], leader.LogTail(60))
	}

	copied := func(n *clustertest.Node) (int64, string) {
		st, body := n.Do("GET", mpath+"/tables", nil, nil)
		if st != 200 {
			return -1, ""
		}
		items, _ := body["items"].([]any)
		if len(items) == 0 {
			return -1, ""
		}
		row := items[0].(map[string]any)
		v, _ := row["rowsCopied"].(float64)
		s, _ := row["state"].(string)
		return int64(v), s
	}
	// kill the leader when the snapshot is between a fifth and a half done
	var atKill int64
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(150 * time.Millisecond) {
		n, st := copied(leader)
		if st == "mirrored" {
			t.Fatalf("the snapshot ended (%d rows) before the crash could be made; make the table larger", n)
		}
		if n >= total/5 && n <= total/2 {
			atKill = n
			break
		}
	}
	if atKill == 0 {
		t.Fatal("the snapshot did not reach a fifth of the table in time")
	}
	chk := leader.ServicePG("mdb")
	var cursors *string
	for i := 0; i < 20 && cursors == nil; i++ {
		if err := chk.QueryRow(ctx, "SELECT snapshot_cursors::text FROM kingres_mirror.progress").Scan(&cursors); err != nil {
			t.Fatal(err)
		}
		n, st := copied(leader)
		var pos, seq string
		_ = chk.QueryRow(ctx, "SELECT position::text, commit_seq::text FROM kingres_mirror.progress").Scan(&pos, &seq)
		t.Logf("poll %d: copied %d (%s) cursor %v seq %s pos %.80s", i, n, st, cursors != nil, seq, pos)
		if cursors == nil {
			time.Sleep(300 * time.Millisecond)
		}
	}
	if cursors == nil {
		t.Fatalf("the progress row holds no cursor while the snapshot runs\n%s", leader.LogTail(40))
	}
	t.Logf("killing kingresd with %d of %d rows copied; the cursor in the progress row: %.200s", atKill, total, *cursors)
	_ = chk.Close(ctx)
	leader.Kill()
	leader.Start()
	leader.Login(clustertest.AdminUser, clustertest.AdminPass)

	// the mirror finishes the snapshot; any server may lead now
	var final int64
	var st string
	var served *clustertest.Node
	for end := time.Now().Add(6 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		for _, n := range c.Nodes {
			if v, s := copied(n); v >= 0 {
				final, st, served = v, s, n
			}
		}
		if st == "mirrored" {
			break
		}
	}
	if st != "mirrored" || served == nil {
		t.Fatalf("after the crash the table is %q with %d rows copied\n%s", st, final, leader.LogTail(80))
	}
	t.Logf("rows copied in all: %d (table %d, copied before the crash %d)", final, total, atKill)
	if final < total || final > total+60000 {
		t.Errorf("rows copied %d: a resume copies the table once and at most what was in flight at the crash (the bound is 40000 events plus a chunk; a restart would copy the at least 80000 rows of the first run again (%d)", final, total)
	}
	var have int64
	var sum, want string
	tgt := served.ServicePG("mdb")
	defer tgt.Close(ctx)
	if err := tgt.QueryRow(ctx, "SELECT count(*), md5(string_agg(id || payload, ',' ORDER BY id)) FROM public.big").Scan(&have, &sum); err != nil {
		t.Fatal(err)
	}
	var cnt int64
	if err := sc.QueryRow(ctx, "SELECT count(*), md5(string_agg(id || payload, ',' ORDER BY id)) FROM public.big").Scan(&cnt, &want); err != nil {
		t.Fatal(err)
	}
	if have != cnt || sum != want {
		t.Errorf("the target has %d rows (%s), the source %d (%s)", have, sum, cnt, want)
	}
}
