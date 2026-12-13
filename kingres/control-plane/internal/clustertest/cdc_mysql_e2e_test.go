// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// The permanent mirror of a MySQL source end to end (phase 25, the Debezium kinds): a cluster of three servers, a MySQL 8.4 server in a container (binary log with row images,
// GTID mode off, TLS with a CA of the trial), the runner of the kingres-cdc package started by a socket that the trial's script provides (KINGRES_TEST_CDC_SOCKET), and one
// mirror with a distributed table, a reference table and a local table, driven only through the REST operations. The test runs only when the script
// (scratchpad cdc-mysql-trial.sh) has made the container and the socket and named them in the environment.
//
//	KINGRES_TEST_MYSQL_CONTAINER  the name of the container (the test runs the mysql client inside it)
//	KINGRES_TEST_MYSQL_PORT       the port it publishes on 127.0.0.1
//	KINGRES_TEST_MYSQL_CA         the file of the CA that signed its certificate (the certificate names 127.0.0.1)
//	KINGRES_TEST_CDC_SOCKET       the unix socket whose connections are runners
func TestCdcMirrorMySQLEndToEnd(t *testing.T) {
	ctr, port, caFile, sock := os.Getenv("KINGRES_TEST_MYSQL_CONTAINER"), os.Getenv("KINGRES_TEST_MYSQL_PORT"), os.Getenv("KINGRES_TEST_MYSQL_CA"), os.Getenv("KINGRES_TEST_CDC_SOCKET")
	if ctr == "" || port == "" || caFile == "" || sock == "" {
		t.Skip("needs the MySQL container and the runner socket of the trial script")
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	pnum, _ := strconv.Atoi(port)
	// KINGRES_TEST_MYSQL_KIND=mariadb runs the same trial against a MariaDB container (its client is named in KINGRES_TEST_MYSQL_CLIENT); MariaDB always has GTIDs
	kind, client, acks := "mysql", "mysql", []string{"no_gtid"}
	if os.Getenv("KINGRES_TEST_MYSQL_KIND") == "mariadb" {
		kind, client, acks = "mariadb", "mariadb", nil
	}
	t.Setenv("KINGRES_TEST_LIVE_ALLOW_LOOPBACK", "1")
	t.Setenv("KINGRES_CDC_SOCKET", sock)
	my := func(sql string) string {
		t.Helper()
		cmd := exec.Command("docker", "exec", "-i", ctr, client, "-uroot", "-prootpw", "-N", "-B", "--init-command=SET SESSION group_concat_max_len=268435456")
		cmd.Stdin = strings.NewReader(sql)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("mysql: %s: %v\n%s", sql, err, out)
		}
		return strings.TrimSpace(strings.ReplaceAll(string(out), "mysql: [Warning] Using a password on the command line interface can be insecure.\n", ""))
	}
	my("DROP DATABASE IF EXISTS src; CREATE DATABASE src;" +
		"CREATE TABLE src.orders (id BIGINT PRIMARY KEY, tenant INT NOT NULL, v VARCHAR(100), amount DECIMAL(12,2), born DATETIME(6));" +
		"CREATE TABLE src.refs (id INT PRIMARY KEY, v VARCHAR(50));" +
		"CREATE TABLE src.notes (id INT PRIMARY KEY, body TEXT);" +
		"CREATE TABLE src.items (id INT AUTO_INCREMENT PRIMARY KEY, ref_id INT NOT NULL, label VARCHAR(30), CONSTRAINT fk_items_ref FOREIGN KEY (ref_id) REFERENCES src.refs (id));")
	my("INSERT INTO src.orders SELECT n, n % 7, CONCAT('row', n), n / 4, TIMESTAMPADD(MINUTE, n, '2026-01-01 00:00:00.123456') FROM (SELECT a.N + b.N * 10 + c.N * 100 + d.N * 1000 + 1 AS n FROM " +
		"(SELECT 0 N UNION SELECT 1 UNION SELECT 2 UNION SELECT 3 UNION SELECT 4 UNION SELECT 5 UNION SELECT 6 UNION SELECT 7 UNION SELECT 8 UNION SELECT 9) a, " +
		"(SELECT 0 N UNION SELECT 1 UNION SELECT 2 UNION SELECT 3 UNION SELECT 4 UNION SELECT 5 UNION SELECT 6 UNION SELECT 7 UNION SELECT 8 UNION SELECT 9) b, " +
		"(SELECT 0 N UNION SELECT 1 UNION SELECT 2 UNION SELECT 3 UNION SELECT 4 UNION SELECT 5 UNION SELECT 6 UNION SELECT 7 UNION SELECT 8 UNION SELECT 9) c, " +
		"(SELECT 0 N UNION SELECT 1 UNION SELECT 2 UNION SELECT 3) d) x;")
	my("INSERT INTO src.refs VALUES (1,'ref1'),(2,'ref2'),(3,'ref3'),(4,'ref4'),(5,'ref5'); INSERT INTO src.items (ref_id, label) VALUES (1,'a'),(2,'b'),(3,'c'),(4,'d'),(5,'e'); INSERT INTO src.notes VALUES (1,'n1'),(2,'n2'),(3,'n3'),(4,'n4'),(5,'n5'),(6,'n6'),(7,'n7'),(8,'n8'),(9,'n9'),(10,'n10'),(11,'n11'),(12,'n12');")

	ctx := context.Background()
	c := clustertest.FormTLS(t, 3, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "mdb", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	for _, n := range c.Nodes {
		n.Login(clustertest.AdminUser, clustertest.AdminPass)
	}
	leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"cdc": map[string]any{"enabled": true, "heartbeatSeconds": 10}})
	made := leader.Expect(201, "POST", "/cdc/sources", map[string]any{"name": "srcmy", "kind": kind, "host": "127.0.0.1", "port": pnum, "databaseName": "src",
		"userName": "dbz", "sslmode": "verify-full", "password": "dbzpw", "rootCertificate": string(ca)})
	srcID := int64(made["sourceId"].(float64))
	mir := leader.Expect(201, "POST", "/cdc/mirrors", map[string]any{"name": "m1", "sourceId": srcID, "databaseName": "mdb", "tables": []map[string]any{
		{"sourceSchema": "src", "sourceTable": "orders", "kind": "distributed", "distribution": map[string]any{"distributionColumn": "id"}},
		{"sourceSchema": "src", "sourceTable": "refs", "kind": "reference"},
		{"sourceSchema": "src", "sourceTable": "notes", "kind": "local"},
		{"sourceSchema": "src", "sourceTable": "items", "kind": "local"},
	}})
	mid := int64(mir["mirrorId"].(float64))
	mpath := fmt.Sprintf("/cdc/mirrors/%d", mid)
	failTask := func(what string, res map[string]any) {
		t.Helper()
		if res["state"] != "done" {
			t.Fatalf("%s: %v\n%s", what, res["error"], leader.LogTail(80))
		}
	}
	failTask("preflight", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/preflight", nil)), 3*time.Minute))
	got := leader.Expect(200, "GET", mpath, nil)
	pf, _ := got["preflight"].(map[string]any)
	t.Logf("preflight: state %v (%v) items %v", got["state"], got["stateDetail"], pf["items"])
	if got["state"] != "ready" || pf == nil {
		t.Fatalf("after the preflight the mirror is %v (%v), report %v", got["state"], got["stateDetail"], got["preflight"])
	}
	digest, _ := pf["digest"].(string)
	failTask("start", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/start", map[string]any{"preflightDigest": digest, "acknowledge": acks})), 8*time.Minute))

	// changes while the snapshot and the stream run
	my("UPDATE src.orders SET v = 'live-update' WHERE id % 10 = 0; DELETE FROM src.orders WHERE id % 97 = 0;" +
		"UPDATE src.refs SET v = 'changed' WHERE id < 3; INSERT INTO src.notes VALUES (1000, 'late'), (1001, 'later'); DELETE FROM src.notes WHERE id < 4;")
	my("INSERT INTO src.orders SELECT n, n % 7, CONCAT('live', n), n / 8, NOW(6) FROM (SELECT 5001 + a.N + b.N * 10 + c.N * 100 AS n FROM " +
		"(SELECT 0 N UNION SELECT 1 UNION SELECT 2 UNION SELECT 3 UNION SELECT 4 UNION SELECT 5 UNION SELECT 6 UNION SELECT 7 UNION SELECT 8 UNION SELECT 9) a, " +
		"(SELECT 0 N UNION SELECT 1 UNION SELECT 2 UNION SELECT 3 UNION SELECT 4 UNION SELECT 5 UNION SELECT 6 UNION SELECT 7 UNION SELECT 8 UNION SELECT 9) b, " +
		"(SELECT 0 N UNION SELECT 1 UNION SELECT 2 UNION SELECT 3 UNION SELECT 4 UNION SELECT 5 UNION SELECT 6 UNION SELECT 7) c) x;")

	srcState := func() string {
		return my("SELECT CONCAT(COUNT(*), ':', COALESCE(MD5(GROUP_CONCAT(CONCAT(id,'|',tenant,'|',COALESCE(v,'~'),'|',COALESCE(amount,'~'),'|',COALESCE(DATE_FORMAT(born,'%Y-%m-%d %H:%i:%s.%f'),'~')) ORDER BY id SEPARATOR ',')),'')) FROM src.orders;"+
			"SELECT CONCAT(COUNT(*), ':', COALESCE(MD5(GROUP_CONCAT(CONCAT(id,'|',COALESCE(v,'~')) ORDER BY id SEPARATOR ',')),'')) FROM src.refs;"+
			"SELECT CONCAT(COUNT(*), ':', COALESCE(MD5(GROUP_CONCAT(CONCAT(id,'|',COALESCE(body,'~')) ORDER BY id SEPARATOR ',')),'')) FROM src.notes;")
	}
	finished := false
	tgtState := func() string {
		chk := leader.ServicePG("mdb")
		if finished { // after the finish the tables belong to the administrator and the service role has no rights on them
			chk.Close(ctx)
			chk = leader.MustPG(clustertest.AdminUser, clustertest.AdminPass, "mdb")
		}
		defer chk.Close(ctx)
		var out []string
		for _, q := range []string{
			"select count(*)||':'||coalesce(md5(string_agg(id||'|'||tenant||'|'||coalesce(v,'~')||'|'||coalesce(amount::text,'~')||'|'||coalesce(to_char(born,'YYYY-MM-DD HH24:MI:SS.US'),'~'), ',' order by id)),'') from src.orders",
			"select count(*)||':'||coalesce(md5(string_agg(id||'|'||coalesce(v,'~'), ',' order by id)),'') from src.refs",
			"select count(*)||':'||coalesce(md5(string_agg(id||'|'||coalesce(body,'~'), ',' order by id)),'') from src.notes"} {
			var s string
			if err := chk.QueryRow(ctx, q).Scan(&s); err != nil {
				return "error: " + err.Error()
			}
			out = append(out, s)
		}
		return strings.Join(out, "\n")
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
	waitEqual("after the snapshot and the first changes", 4*time.Minute)
	var m map[string]any
	for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		if m = leader.Expect(200, "GET", mpath, nil); m["state"] == "streaming" {
			break
		}
	}
	if m["state"] != "streaming" {
		t.Fatalf("the mirror is %v (%v), not streaming", m["state"], m["stateDetail"])
	}
	for i, n := range c.Nodes {
		conn := n.ServicePG("mdb")
		_, err := conn.Exec(ctx, "INSERT INTO src.notes VALUES (777777, 'x')")
		_ = conn.Close(ctx)
		if err == nil {
			t.Errorf("server %d: a write by the service role to a mirrored table was accepted", i)
		}
	}

	// a truncate on the source blocks the table and pauses the mirror (P25-6, P25-11); the target keeps its rows
	// the first heartbeat of the stream (cdc.heartbeatSeconds, set to 10 s above; 60 s by default) gives the progress row the connector's token; a restart before it reads the snapshot again
	time.Sleep(14 * time.Second)
	{
		chk := leader.ServicePG("mdb")
		var pos string
		_ = chk.QueryRow(ctx, "select position::text||' / '||\"order\"::text from kingres_mirror.progress").Scan(&pos)
		chk.Close(ctx)
		t.Logf("progress before the truncate: %s", pos)
	}
	my("TRUNCATE TABLE src.notes")
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if m = leader.Expect(200, "GET", mpath, nil); m["state"] == "paused" {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if m["state"] != "paused" {
		t.Fatalf("a truncate on the source: the mirror is %v (%v), wanted paused\n%v", m["state"], m["stateDetail"], leader.Expect(200, "GET", mpath+"/events", nil)["items"])
	}
	tabs := leader.Expect(200, "GET", mpath+"/tables", nil)
	t.Logf("tables after the truncate: %v", tabs["items"])
	leader.Expect(200, "POST", mpath+"/tables/src/notes/apply-truncate", nil)
	my("INSERT INTO src.notes VALUES (2000, 'after')")
	waitEqual("after the truncate was applied", 4*time.Minute)

	if os.Getenv("KINGRES_TEST_MYSQL_CUTOVER") == "1" {
		my("INSERT INTO src.items (ref_id, label) VALUES (2, 'live'), (3, 'live2')")
		waitEqual("before the cutover", 4*time.Minute)
		for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
			if m = leader.Expect(200, "GET", mpath, nil); m["state"] == "streaming" {
				break
			}
		}
		failTask("plan", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover/plan", nil)), 3*time.Minute))
		cut := leader.Expect(200, "GET", mpath+"/cutover", nil)
		plan, _ := cut["plan"].(map[string]any)
		pdigest, _ := cut["planDigest"].(string)
		t.Logf("plan: %v", plan)
		req := map[string]any{"confirm": "the writers of the source are stopped", "planDigest": pdigest, "verification": "checksums", "owner": clustertest.AdminUser}
		if acks, _ := plan["requiredAcks"].([]any); len(acks) > 0 {
			var a []string
			for _, x := range acks {
				a = append(a, fmt.Sprint(x))
			}
			req["acknowledge"] = a
		}
		// a writer that was not stopped: the level refuses it
		stop := make(chan struct{})
		wdone := make(chan struct{})
		go func() {
			defer close(wdone)
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				cmd := exec.Command("docker", "exec", "-i", ctr, client, "-uroot", "-prootpw", "-e", fmt.Sprintf("INSERT INTO src.notes VALUES (%d, 'writer')", 50000+i))
				_ = cmd.Run()
				time.Sleep(300 * time.Millisecond)
			}
		}()
		res := leader.WaitTask(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover", req)), 6*time.Minute)
		close(stop)
		<-wdone
		t.Logf("level with a writer: %v %v", res["state"], res["error"])
		if res["state"] == "done" || !strings.Contains(fmt.Sprint(res["error"]), "writers_active") && !strings.Contains(fmt.Sprint(res["error"]), "cutover_not_level") {
			t.Fatalf("a writer that was not stopped must be found by the level: %v", res)
		}
		cres := leader.WaitTask(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover", req)), 10*time.Minute)
		if cres["state"] != "done" {
			t.Logf("the cutover record after the failure: %v", leader.Expect(200, "GET", mpath+"/cutover", nil))
			t.Logf("the events after the failure: %v", leader.Expect(200, "GET", mpath+"/events", nil)["items"])
		}
		failTask("cutover", cres)
		cut = leader.Expect(200, "GET", mpath+"/cutover", nil)
		t.Logf("cutover record: phase %v verification %v", cut["phase"], cut["verification"])
		failTask("finish", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/finish", map[string]any{"confirm": "finish the mirror: this cannot be undone", "owner": clustertest.AdminUser})), 8*time.Minute))
		finished = true
		if m = leader.Expect(200, "GET", mpath, nil); m["state"] != "finished" {
			t.Fatalf("after the finish the mirror is %v (%v)\n%s", m["state"], m["stateDetail"], leader.LogTail(80))
		}
		chk := leader.MustPG(clustertest.AdminUser, clustertest.AdminPass, "mdb")
		defer chk.Close(ctx)
		// the schema that the preparation made is nobody's but the owner's and the service role's: no entry for PUBLIC (grantee 0) in its privileges
		var publicEntries int
		if err := chk.QueryRow(ctx, "select count(*) from pg_catalog.pg_namespace n, pg_catalog.aclexplode(n.nspacl) a where n.nspname = 'src' and a.grantee = 0").Scan(&publicEntries); err != nil || publicEntries != 0 {
			t.Errorf("the schema src has %d privilege entries for PUBLIC (%v)", publicEntries, err)
		}
		var srcItems, items int
		_, _ = fmt.Sscan(my("SELECT COUNT(*) FROM src.items"), &srcItems)
		if err := chk.QueryRow(ctx, "select count(*) from src.items").Scan(&items); err != nil || items != srcItems {
			t.Errorf("items %d/%d %v", items, srcItems, err)
		}
		var newID, maxSrc int64
		_, _ = fmt.Sscan(my("SELECT MAX(id) FROM src.items"), &maxSrc)
		if err := chk.QueryRow(ctx, "INSERT INTO src.items (ref_id, label) VALUES (1, 'after') RETURNING id").Scan(&newID); err != nil {
			t.Errorf("a new item after the finish: %v", err)
		} else if newID <= maxSrc {
			t.Errorf("the identity hands out %d, not above the source's %d", newID, maxSrc)
		}
		if _, err := chk.Exec(ctx, "INSERT INTO src.items (ref_id, label) VALUES (9999, 'orphan')"); err == nil {
			t.Errorf("the foreign key of items is not enforced")
		}
		if got, want := tgtState(), srcState(); got != want {
			t.Errorf("after the finish the target differs from the source:\n source %s\n target %s", want, got)
		}
		return
	}
	failTask("stop", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/stop", map[string]any{"tables": "keep", "confirm": "stop the mirror"})), 5*time.Minute))
	if m = leader.Expect(200, "GET", mpath, nil); m["state"] != "stopped" {
		t.Fatalf("after the stop the mirror is %v (%v)", m["state"], m["stateDetail"])
	}
	if got, want := tgtState(), srcState(); got != want {
		t.Errorf("the kept tables differ from the source:\n source %s\n target %s", want, got)
	}
}
