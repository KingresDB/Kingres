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

// The edge cases of a MySQL or MariaDB mirror against a real source: a zero date in a key column, the years 0 and 20, a value that cannot be converted, a source that is stopped,
// a refused password and a purged binary log. It needs the same container and runner socket as TestCdcMirrorMySQLEndToEnd, and KINGRES_TEST_CDC_EDGE=1.
func TestCdcMirrorMySQLEdgeCases(t *testing.T) {
	ctr, port, caFile, sock := os.Getenv("KINGRES_TEST_MYSQL_CONTAINER"), os.Getenv("KINGRES_TEST_MYSQL_PORT"), os.Getenv("KINGRES_TEST_MYSQL_CA"), os.Getenv("KINGRES_TEST_CDC_SOCKET")
	if ctr == "" || port == "" || caFile == "" || sock == "" || os.Getenv("KINGRES_TEST_CDC_EDGE") != "1" {
		t.Skip("needs the MySQL container and the runner socket of the trial script, and KINGRES_TEST_CDC_EDGE=1")
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	pnum, _ := strconv.Atoi(port)
	kind, client := "mysql", "mysql"
	if os.Getenv("KINGRES_TEST_MYSQL_KIND") == "mariadb" {
		kind, client = "mariadb", "mariadb"
	}
	sh := dockerSQL(ctr, "", "", client, "-uroot", "-prootpw", "-N", "-B")
	my := func(sql string) string {
		t.Helper()
		out, err := sh(sql)
		out = strings.TrimSpace(strings.ReplaceAll(out, "mysql: [Warning] Using a password on the command line interface can be insecure.\n", ""))
		if err != nil {
			t.Fatalf("source: %s: %v\n%s", sql, err, out)
		}
		return out
	}
	my("DROP DATABASE IF EXISTS edge; CREATE DATABASE edge; USE edge;" +
		"CREATE TABLE k (d DATE PRIMARY KEY, v VARCHAR(20)); CREATE TABLE o (id INT PRIMARY KEY, v VARCHAR(20));" +
		"CREATE TABLE y (id INT PRIMARY KEY, d DATE NULL, dn DATE NOT NULL, dt DATETIME(6) NULL);" +
		"CREATE TABLE f (id INT PRIMARY KEY, d DATE NULL, t TIME NULL);" +
		"INSERT INTO k VALUES ('2020-01-01','a'); INSERT INTO o VALUES (1,'a'); INSERT INTO f VALUES (1,'2020-01-02','01:02:03');" +
		"SET SESSION sql_mode=''; INSERT INTO y VALUES (1,'0000-01-01','0000-01-01','0000-01-01 00:00:00'), (2,'0020-05-06','0020-05-06','0020-05-06 07:08:09.000001'), (3,'1000-01-01','1000-01-01','1000-01-01 00:00:00');")

	t.Setenv("KINGRES_TEST_LIVE_ALLOW_LOOPBACK", "1")
	t.Setenv("KINGRES_CDC_SOCKET", sock)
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
	made := leader.Expect(201, "POST", "/cdc/sources", map[string]any{"name": "src", "kind": kind, "host": "127.0.0.1", "port": pnum, "databaseName": "edge",
		"userName": "dbz", "sslmode": "verify-full", "password": "dbzpw", "rootCertificate": string(ca)})
	srcID := int64(made["sourceId"].(float64))

	start := func(name string, tables ...string) string {
		t.Helper()
		var ts []map[string]any
		for _, tb := range tables {
			ts = append(ts, map[string]any{"sourceSchema": "edge", "sourceTable": tb, "kind": "local"})
		}
		mir := leader.Expect(201, "POST", "/cdc/mirrors", map[string]any{"name": name, "sourceId": srcID, "databaseName": "mdb", "tables": ts})
		mp := fmt.Sprintf("/cdc/mirrors/%d", int64(mir["mirrorId"].(float64)))
		if res := leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mp+"/preflight", nil)), 3*time.Minute); res["state"] != "done" {
			t.Fatalf("preflight of %s: %v\n%s", name, res["error"], leader.LogTail(60))
		}
		got := leader.Expect(200, "GET", mp, nil)
		pf, _ := got["preflight"].(map[string]any)
		if got["state"] != "ready" {
			t.Fatalf("%s after the preflight: %v (%v) %v", name, got["state"], got["stateDetail"], pf["items"])
		}
		var acks []string
		items, _ := pf["items"].([]any)
		for _, it := range items {
			m, _ := it.(map[string]any)
			if m["severity"] != "acknowledge" {
				continue
			}
			code := fmt.Sprint(m["id"])
			if s := fmt.Sprint(m["subject"]); s != "<nil>" && s != "" && !strings.Contains(code, ":") {
				code += ":" + s
			}
			acks = append(acks, code)
		}
		digest, _ := pf["digest"].(string)
		if res := leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mp+"/start", map[string]any{"preflightDigest": digest, "acknowledge": acks})), 8*time.Minute); res["state"] != "done" {
			t.Fatalf("start of %s: %v\n%s", name, res["error"], leader.LogTail(60))
		}
		return mp
	}
	// wait looks at the mirror until ok or the time is over; it returns the last state and detail
	wait := func(mp string, d time.Duration, ok func(state, detail string) bool) (string, string, bool) {
		var state, detail string
		for end := time.Now().Add(d); ; time.Sleep(time.Second) {
			m := leader.Expect(200, "GET", mp, nil)
			state, detail = fmt.Sprint(m["state"]), fmt.Sprint(m["stateDetail"])
			if ok(state, detail) {
				return state, detail, true
			}
			if time.Now().After(end) {
				return state, detail, false
			}
		}
	}
	isState := func(want string) func(string, string) bool {
		return func(s, _ string) bool { return s == want }
	}
	events := func(mp string) string { return fmt.Sprint(leader.Expect(200, "GET", mp+"/events", nil)["items"]) }
	target := func(sql string) string {
		conn := leader.ServicePG("mdb")
		defer conn.Close(ctx)
		var s string
		if err := conn.QueryRow(ctx, sql).Scan(&s); err != nil {
			return "error: " + err.Error()
		}
		return s
	}
	waitTarget := func(sql, want string) {
		t.Helper()
		var got string
		for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
			if got = target(sql); got == want {
				return
			}
		}
		t.Errorf("%s: %q, want %q", sql, got, want)
	}
	stop := func(mp, tables string) {
		t.Helper()
		if res := leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mp+"/stop", map[string]any{"tables": tables, "confirm": "stop the mirror"})), 5*time.Minute); res["state"] != "done" {
			t.Fatalf("stop: %v\n%s", res["error"], leader.LogTail(60))
		}
	}
	const oRows = "select string_agg(id || v, ',' order by id) from edge.o"

	if flag := os.Getenv("KINGRES_TEST_CDC_UPGRADE_FLAG"); flag != "" {
		t.Run("upgrade of a running mirror from the runner of 0.5.6", func(t *testing.T) {
			_ = os.Remove(flag) // the socket script starts the old runner while the file does not exist
			my("CREATE TABLE edge.u (id INT AUTO_INCREMENT PRIMARY KEY, v VARCHAR(20), qty INT NOT NULL DEFAULT 5, made TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3), z DATETIME NULL); INSERT INTO edge.u (v) VALUES ('snap')")
			mp := start("mu", "u")
			if s, d, ok := wait(mp, 5*time.Minute, isState("streaming")); !ok {
				t.Fatalf("the old runner does not stream: %s %s %s", s, d, events(mp))
			}
			my("INSERT INTO edge.u (v) VALUES ('old')")
			const uq = "select string_agg(v || qty, ',' order by id) from edge.u"
			waitTarget(uq, "snap5,old5")
			leader.Expect(200, "POST", mp+"/pause", nil)
			if s, d, ok := wait(mp, time.Minute, isState("paused")); !ok {
				t.Fatalf("not paused: %s %s", s, d)
			}
			time.Sleep(5 * time.Second)
			if err := os.WriteFile(flag, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			my("INSERT INTO edge.u (v) VALUES ('paused')")
			leader.Expect(200, "POST", mp+"/resume", nil)
			my("SET SESSION sql_mode=''; INSERT INTO edge.u (v, z) VALUES ('new', '0000-00-00 00:00:00')")
			waitTarget(uq, "snap5,old5,paused5,new5")
			s, d, ok := wait(mp, 2*time.Minute, isState("streaming"))
			if !ok {
				t.Fatalf("with the new runner: %s %s %s", s, d, events(mp))
			}
			if res := leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mp+"/cutover/plan", nil)), 3*time.Minute); res["state"] != "done" {
				t.Fatalf("plan: %v", res["error"])
			}
			cut := leader.Expect(200, "GET", mp+"/cutover", nil)
			plan, _ := cut["plan"].(map[string]any)
			t.Logf("plan after the upgrade: defaults %v, not carried %v", plan["columnDefaults"], plan["notCarried"])
			var acks []string
			as, _ := plan["requiredAcks"].([]any)
			for _, x := range as {
				acks = append(acks, fmt.Sprint(x))
			}
			time.Sleep(30 * time.Second)
			req := map[string]any{"confirm": "the writers of the source are stopped", "planDigest": cut["planDigest"], "verification": "checksums", "owner": clustertest.AdminUser, "acknowledge": acks}
			if res := leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mp+"/cutover", req)), 15*time.Minute); res["state"] != "done" {
				t.Fatalf("cutover: %v %s", res["error"], events(mp))
			}
			if res := leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mp+"/finish", map[string]any{"confirm": "finish the mirror: this cannot be undone", "owner": clustertest.AdminUser})), 8*time.Minute); res["state"] != "done" {
				t.Fatalf("finish: %v", res["error"])
			}
			chk := leader.MustPG(clustertest.AdminUser, clustertest.AdminPass, "mdb")
			defer chk.Close(ctx)
			var row string
			if err := chk.QueryRow(ctx, "insert into edge.u (v) values ('after') returning qty || ' ' || (made is not null)").Scan(&row); err != nil || row != "5 true" {
				t.Errorf("a row that relies on the defaults: %q %v", row, err)
			}
		})
		return
	}

	t.Run("zero date in a primary key", func(t *testing.T) {
		mp := start("mk", "k", "o")
		if s, d, ok := wait(mp, 5*time.Minute, isState("streaming")); !ok {
			t.Fatalf("not streaming: %s %s", s, d)
		}
		my("SET SESSION sql_mode=''; INSERT INTO edge.k VALUES ('0000-00-00','zero')")
		s, d, ok := wait(mp, 2*time.Minute, isState("paused"))
		t.Logf("after the zero key: %s %s", s, d)
		if !ok || !strings.Contains(d+events(mp), "zero_date_in_key") {
			t.Fatalf("not paused for zero_date_in_key: %s %s %s", s, d, events(mp))
		}
		if strings.Contains(events(mp), "zero_date_converted") {
			t.Errorf("a key column must not be journalled as converted: %s", events(mp))
		}
		leader.Expect(200, "POST", mp+"/tables/edge/k/exclude", nil)
		leader.Expect(200, "POST", mp+"/resume", nil)
		my("INSERT INTO edge.o VALUES (2,'b')")
		waitTarget(oRows, "1a,2b")
		if s, d, ok = wait(mp, time.Minute, isState("streaming")); !ok {
			t.Errorf("after the exclude and the resume: %s %s %s", s, d, events(mp))
		}
		stop(mp, "drop")
		if got := target("select count(*)::text from pg_tables where schemaname = 'edge'"); got != "0" {
			t.Errorf("tables left after stop with drop: %s", got)
		}
		my("DELETE FROM edge.k WHERE v = 'zero'")
		mp = start("mk2", "k", "o")
		if s, d, ok = wait(mp, 5*time.Minute, isState("streaming")); !ok {
			t.Fatalf("the new mirror: %s %s", s, d)
		}
		waitTarget("select count(*)::text from edge.k", "1")
		waitTarget(oRows, "1a,2b")
		stop(mp, "keep")
	})

	t.Run("years 0 and 20, values that do not convert, engine failures", func(t *testing.T) {
		mp := start("my", "y")
		if s, d, ok := wait(mp, 5*time.Minute, isState("streaming")); !ok {
			t.Fatalf("not streaming: %s %s", s, d)
		}
		my("SET SESSION sql_mode=''; INSERT INTO edge.y VALUES (11,'0000-01-01','0000-01-01','0000-01-01 00:00:00'), (12,'0020-05-06','0020-05-06','0020-05-06 07:08:09.000001'), (13,'1000-01-01','1000-01-01','1000-01-01 00:00:00')")
		const ys = "select string_agg(id || '=' || coalesce(d::text,'null') || '|' || dn::text || '|' || coalesce(dt::text,'null'), ';' order by id) from edge.y"
		year0, y20, y1000 := "null|0001-01-01|null", "0020-05-06|0020-05-06|0020-05-06 07:08:09.000001", "1000-01-01|1000-01-01|1000-01-01 00:00:00"
		waitTarget(ys, "1="+year0+";2="+y20+";3="+y1000+";11="+year0+";12="+y20+";13="+y1000)
		if ev := events(mp); !strings.Contains(ev, "zero_date_converted") {
			t.Errorf("the year 0 of a column that is not in the key is not in the journal: %s", ev)
		} else {
			t.Logf("events after the years: %s", ev)
		}

		// the source is stopped and started again
		if out, err := exec.Command("docker", "stop", ctr).CombinedOutput(); err != nil {
			t.Fatalf("docker stop: %v %s", err, out)
		}
		s, d, _ := wait(mp, 90*time.Second, func(st, det string) bool { return st != "streaming" || det != "<nil>" && det != "" })
		t.Logf("with the source stopped: %s %s; events %s", s, d, events(mp))
		if out, err := exec.Command("docker", "start", ctr).CombinedOutput(); err != nil {
			t.Fatalf("docker start: %v %s", err, out)
		}
		for i := 0; i < 90; i++ {
			if _, err := sh("SELECT 1"); err == nil {
				break
			}
			time.Sleep(2 * time.Second)
		}
		my("INSERT INTO edge.y VALUES (21,'2020-01-21','2020-01-21',NULL)")
		s, d, _ = wait(mp, 3*time.Minute, isState("streaming"))
		if s == "paused" {
			leader.Expect(200, "POST", mp+"/resume", nil)
		}
		waitTarget("select count(*)::text from edge.y where id = 21", "1")

		// a refused password
		leader.Expect(200, "POST", mp+"/pause", nil)
		time.Sleep(40 * time.Second) // until the runner of the stream is gone: a resume before that keeps the connection
		my("ALTER USER 'dbz'@'%' IDENTIFIED BY 'other-pw'")
		leader.Expect(200, "POST", mp+"/resume", nil)
		s, d, ok := wait(mp, 2*time.Minute, func(st, det string) bool { return strings.Contains(det, "denied") || strings.Contains(det, "password") })
		t.Logf("with a refused password: %s %s; events %s", s, d, events(mp))
		if !ok && !strings.Contains(events(mp), "denied") {
			t.Errorf("no text says the password is refused: %s %s", s, d)
		}
		my("ALTER USER 'dbz'@'%' IDENTIFIED BY 'dbzpw'")
		if s, _, _ = wait(mp, 10*time.Second, isState("streaming")); s == "paused" {
			leader.Expect(200, "POST", mp+"/resume", nil)
		}
		my("INSERT INTO edge.y VALUES (22,'2020-01-22','2020-01-22',NULL)")
		waitTarget("select count(*)::text from edge.y where id = 22", "1")

		// the binary log that holds the position is purged while the mirror is paused
		leader.Expect(200, "POST", mp+"/pause", nil)
		if s, d, ok = wait(mp, time.Minute, isState("paused")); !ok {
			t.Fatalf("not paused: %s %s", s, d)
		}
		time.Sleep(40 * time.Second)
		my("INSERT INTO edge.y VALUES (23,'2020-01-23','2020-01-23',NULL); FLUSH BINARY LOGS; INSERT INTO edge.y VALUES (24,'2020-01-24','2020-01-24',NULL); FLUSH BINARY LOGS; DO SLEEP(2); PURGE BINARY LOGS BEFORE NOW()")
		leader.Expect(200, "POST", mp+"/resume", nil)
		s, d, ok = wait(mp, 3*time.Minute, func(st, det string) bool { return strings.Contains(det, "position_lost") })
		t.Logf("with the binary log purged: %s %s; events %s", s, d, events(mp))
		if !ok && !strings.Contains(events(mp), "position_lost") {
			t.Errorf("position_lost is not recognised: %s %s", s, d)
		}
		stop(mp, "keep")
	})

	t.Run("a long TIME value", func(t *testing.T) {
		my("CREATE TABLE edge.tm (id INT PRIMARY KEY, t TIME NULL); INSERT INTO edge.tm VALUES (1,'01:02:03')")
		mp := start("mt", "tm")
		if s, d, ok := wait(mp, 5*time.Minute, isState("streaming")); !ok {
			t.Fatalf("not streaming: %s %s", s, d)
		}
		my("INSERT INTO edge.tm VALUES (2,'838:59:59')")
		s, d, _ := wait(mp, 2*time.Minute, isState("paused"))
		ev := events(mp)
		t.Logf("after TIME 838:59:59: %s %s; target %s; events %s", s, d, target("select string_agg(id || '=' || coalesce(t::text,'null'), ';' order by id) from edge.tm"), ev)
		if strings.Contains(d+ev, "838:59") {
			t.Errorf("the failure text carries a value: %s %s", d, ev)
		}
		stop(mp, "keep")
	})

	t.Run("a date that no calendar has", func(t *testing.T) {
		my("CREATE TABLE edge.g (id INT PRIMARY KEY, v VARCHAR(5))")
		mp := start("mf", "f", "g")
		if s, d, ok := wait(mp, 5*time.Minute, isState("streaming")); !ok {
			t.Fatalf("not streaming: %s %s", s, d)
		}
		my("SET SESSION sql_mode='ALLOW_INVALID_DATES'; INSERT INTO edge.f VALUES (2,'2021-02-30','01:02:03')")
		s, d, paused := wait(mp, 10*time.Minute, isState("paused"))
		ev := events(mp)
		t.Logf("after the invalid date: %s %s; events %.3000s", s, d, ev)
		if strings.Contains(d+ev, "2021-02-30") {
			t.Errorf("the failure text carries a value: %s %s", d, ev)
		}
		if !paused {
			t.Fatalf("not paused: %s %s", s, d)
		}
		leader.Expect(200, "POST", mp+"/tables/edge/f/exclude", nil)
		leader.Expect(200, "POST", mp+"/resume", nil)
		my("INSERT INTO edge.g VALUES (1,'after')")
		var got string
		for end := time.Now().Add(3 * time.Minute); time.Now().Before(end) && got != "1"; time.Sleep(time.Second) {
			got = target("select count(*)::text from edge.g")
		}
		s, d, _ = wait(mp, time.Second, isState("streaming"))
		t.Logf("after the exclude of the table and the resume: %s %s, rows of g %s", s, d, got)
		stop(mp, "drop")
		// the way out: put the values right at the source, then a new mirror, which starts past the event
		my("UPDATE edge.f SET d = '2021-03-01' WHERE id = 2")
		mp = start("mf2", "f", "g")
		if s, d, ok := wait(mp, 5*time.Minute, isState("streaming")); !ok {
			t.Fatalf("the new mirror: %s %s %.2000s", s, d, events(mp))
		}
		my("INSERT INTO edge.g VALUES (2,'new')")
		waitTarget("select count(*)::text from edge.g", "2")
		t.Logf("the new mirror: rows of f %s", target("select string_agg(id || '=' || coalesce(d::text,'null'), ';' order by id) from edge.f"))
		stop(mp, "keep")
	})
}
