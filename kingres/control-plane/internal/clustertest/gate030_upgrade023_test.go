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

// The manual upgrade of a cluster from 0.2.3 to this tree (gate of release 0.3.0, item 4). KW_OLD_BIN is a directory with kingresd and kingres-watchdog of the tag
// kingres-0.2.3-pg18 (built with kingres_testhooks); KINGRESD_BIN is the binary of this tree. The cluster is made with the old binary, filled, and then restarted server by server
// with the new binary: the followers first, the leader last (the draft of "From 0.2.x to 0.3.0"). Every step records what happens; the test fails only for what the draft
// promises and what a user would be hurt by (data, sign-in, a server that does not come back).
func TestGateManualUpgradeFrom023(t *testing.T) {
	oldDir := os.Getenv("KW_OLD_BIN")
	if oldDir == "" {
		t.Skip("KW_OLD_BIN (kingresd of 0.2.3) is not set")
	}
	newBin := os.Getenv("KINGRESD_BIN")
	oldBin := filepath.Join(oldDir, "kingresd")
	t.Setenv("KINGRESD_BIN", oldBin)
	ctx := context.Background()
	c := clustertest.FormWithExtra(t, 3, standbyArgs, nil)
	waitStandbys(t, c, 1)
	leader := c.Leader()
	var followers []*clustertest.Node
	for _, n := range c.Nodes {
		if n != leader {
			followers = append(followers, n)
		}
	}
	q := func(n *clustertest.Node, db, sql string) map[string]any {
		t.Helper()
		return n.Expect(200, "POST", "/query", map[string]any{"database": db, "sql": sql})
	}
	task := func(method, path string, body any) {
		t.Helper()
		out := leader.Expect(202, method, path, body)
		if res := leader.WaitTaskDone(clustertest.TaskID(out), 4*time.Minute); res["state"] != "done" {
			t.Fatalf("%s %s: %v", method, path, res["error"])
		}
	}
	body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "up023", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
	leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	q(leader, "up023", "create table public.d_hash (id bigint primary key, tenant int not null, v text)")
	q(leader, "up023", "create table public.refdata (id int primary key, v text)")
	task("PUT", "/databases/up023/schemas/public/tables/d_hash/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
	task("PUT", "/databases/up023/schemas/public/tables/refdata/distribution", map[string]any{"method": "reference"})
	q(leader, "up023", "insert into public.d_hash select g, g % 7, 'row' || g from generate_series(1, 3000) g")

	count := func(n *clustertest.Node, sql string) string {
		out := q(n, "up023", sql)
		return fmt.Sprint(out["rows"])
	}
	sum := func(n *clustertest.Node) string {
		return count(n, "select count(*), sum(id), sum(tenant), md5(string_agg(v, ',' order by id)) from public.d_hash")
	}
	base := sum(leader)
	baseRef := count(leader, "select count(*) from public.refdata")
	t.Logf("baseline: d_hash %s, refdata %s", base, baseRef)

	versions := func() string {
		_, b := leader.Do("GET", "/servers", nil, nil)
		var sb strings.Builder
		items, _ := b["items"].([]any)
		for _, it := range items {
			m, _ := it.(map[string]any)
			fmt.Fprintf(&sb, "%v=%v/%v ", m["id"], m["version"], m["state"])
		}
		return sb.String()
	}
	migVersion := func(n *clustertest.Node) string {
		var v int
		if err := n.ServicePG("kingres_system").QueryRow(ctx, `SELECT coalesce(max(version),0) FROM kingres_cp.schema_migration`).Scan(&v); err != nil {
			return "error " + err.Error()
		}
		return fmt.Sprint(v)
	}
	alerts := func(label string) {
		_, b := leader.Do("GET", "/alerts?state=open&limit=200", nil, nil)
		items, _ := b["items"].([]any)
		var kinds []string
		for _, it := range items {
			m, _ := it.(map[string]any)
			kinds = append(kinds, fmt.Sprintf("%v(%v)", m["kind"], m["subject"]))
		}
		t.Logf("ALERTS %s: %d open: %s", label, len(items), strings.Join(kinds, ", "))
	}
	migLines := func(n *clustertest.Node) string {
		raw, _ := os.ReadFile(n.LogFile)
		var out []string
		for _, l := range strings.Split(string(raw), "\n") {
			if strings.Contains(strings.ToLower(l), "migrat") || strings.Contains(l, "newer") || strings.Contains(l, "upgrading the system database") {
				out = append(out, l)
			}
		}
		if len(out) > 6 {
			out = out[len(out)-6:]
		}
		return strings.Join(out, "\n      ")
	}
	t.Logf("before: migration %s; %s", migVersion(leader), versions())
	alerts("before")

	// the order: follower 1, follower 2, leader last. After the first new server we look at who migrated and whether the old ones go on.
	f1, f2 := followers[0], followers[1]
	t.Setenv("KINGRESD_BIN", newBin)
	f1.Stop()
	f1.Start()
	f1.Login(clustertest.AdminUser, clustertest.AdminPass)
	t.Logf("STEP 1: follower %s now runs the new binary. migration versions (leader, f1, f2): %s %s %s; versions %s", f1.Host, migVersion(leader), migVersion(f1), migVersion(f2), versions())
	t.Logf("migration lines in the log of the new follower:\n      %s", migLines(f1))
	t.Logf("migration lines in the log of the old leader:\n      %s", migLines(leader))
	alerts("one new server, just started")
	// (b) the old servers carry on: sign-in, a read and a write through each, a task through the leader
	for _, o := range []*clustertest.Node{leader, f2} {
		t.Logf("old server %s: sign-in %v; read %s", o.Host, o.Login(clustertest.AdminUser, clustertest.AdminPass), sum(o))
	}
	q(leader, "up023", "insert into public.d_hash values (50000, 3, 'mixed-write')")
	if code, b := leader.Do("POST", "/databases", map[string]any{"name": "up023_mixed"}, nil); true {
		t.Logf("database.create on the old leader while one server is new: %d %v", code, b["code"])
	}
	// the follower that has already migrated its own system database, restarted with the OLD binary
	f1.Stop()
	t.Setenv("KINGRESD_BIN", oldBin)
	f1.StartForExit()
	exited := f1.WaitExit(90 * time.Second)
	t.Logf("old binary restarted on the migrated %s: exited=%v; migration versions now (leader, f1, f2): %s %s %s\n      %s", f1.Host, exited, migVersion(leader), "n/a", migVersion(f2), migLines(f1))
	oldRefused := exited
	if !exited {
		code, _ := f1.Do("GET", "/healthz", nil, nil)
		t.Logf("the old kingresd on the migrated server stays up: healthz %d, sign-in %v, log lines about the schema: %s", code, f1.Login(clustertest.AdminUser, clustertest.AdminPass), migLines(f1))
	}
	if !exited {
		f1.Stop()
	}
	t.Setenv("KINGRESD_BIN", newBin)
	f1.Start()
	f1.Login(clustertest.AdminUser, clustertest.AdminPass)
	// the old follower that has not migrated: restarted with the old binary it runs
	f2.Stop()
	t.Setenv("KINGRESD_BIN", oldBin)
	f2.Start()
	t.Logf("old binary restarted on the not yet migrated %s: runs; sign-in %v", f2.Host, f2.Login(clustertest.AdminUser, clustertest.AdminPass))
	f2.Stop()
	t.Setenv("KINGRESD_BIN", newBin)
	f2.Start()
	f2.Login(clustertest.AdminUser, clustertest.AdminPass)
	t.Logf("migration versions after both followers are new (leader old, f1, f2): %s %s %s", migVersion(leader), migVersion(f1), migVersion(f2))
	t.Logf("STEP 2: follower %s runs the new binary; versions %s", f2.Host, versions())
	for i := 0; i < 24; i++ {
		t.Logf("t+%ds after the second follower is new: migration versions (leader, f1, f2) %s %s %s", i*5, migVersion(leader), migVersion(f1), migVersion(f2))
		if migVersion(leader) == "49" {
			break
		}
		time.Sleep(5 * time.Second)
	}
	t.Logf("leader log lines about the system database:\n      %s", migLines(leader))
	alerts("two new servers, leader old")
	// the long wait of the draft's claim about serverFactsUnreadable: only when asked for
	if os.Getenv("KW_WAIT_FACTS") != "" {
		for m := 1; m <= 12; m++ {
			time.Sleep(time.Minute)
			if m == 3 || m == 6 || m == 11 || m == 12 {
				alerts(fmt.Sprintf("leader still old, +%d min", m))
			}
		}
	}
	leader.Stop()
	leader.Start()
	for i := 0; i < 20 && !leader.Login(clustertest.AdminUser, clustertest.AdminPass); i++ {
		time.Sleep(3 * time.Second)
	}
	t.Logf("migration versions before the leader restarts (leader, f1, f2): %s %s %s", migVersion(leader), migVersion(f1), migVersion(f2))
	t.Logf("STEP 3: the leader %s runs the new binary; versions %s", leader.Host, versions())
	time.Sleep(30 * time.Second)

	// the end: healthy?
	var lead *clustertest.Node
	for _, n := range c.Nodes {
		if code, _ := n.Do("GET", "/healthz", nil, nil); code != 200 {
			t.Errorf("%s: healthz %d", n.Host, code)
		}
		n.Login(clustertest.AdminUser, clustertest.AdminPass)
		lead = n
	}
	leader = lead
	alerts("end")
	t.Logf("end: migrations %s; %s", migVersion(leader), versions())
	after := sum(leader)
	t.Logf("d_hash after: %s (base %s plus the one row written while mixed)", after, base)
	if !strings.Contains(after, "3001 ") {
		t.Errorf("d_hash lost or gained rows: %s -> %s", base, after)
	}
	for _, n := range c.Nodes {
		if got := sum(n); got != after {
			t.Errorf("%s reads %s, want %s", n.Host, got, after)
		}
	}
	t.Logf("refdata after: %s", count(leader, "select count(*) from public.refdata"))
	// REST and console
	for _, n := range c.Nodes {
		for _, p := range []string{"/upgrade", "/warmup/settings", "/servers", "/cluster", "/alerts"} {
			code, _ := n.Do("GET", p, nil, nil)
			t.Logf("GET %s on %s: %d", p, n.Host, code)
		}
		if code, raw := n.DoRaw("GET", "/", nil); true {
			t.Logf("console / on %s: %d (%d bytes)", n.Host, code, len(raw))
		}
	}
	// a write and a task on the upgraded cluster
	q(leader, "up023", "insert into public.d_hash values (100000, 1, 'after')")
	body = leader.Expect(202, "POST", "/databases", map[string]any{"name": "up023_after"})
	if res := leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute); res["state"] != "done" {
		t.Errorf("database.create after the upgrade: %v", res["error"])
	}
	// the check
	t.Logf("check_cluster: %v", checkCluster(t, leader))
	t.Logf("old binary refused to start after the migrations: %v", oldRefused)
}

func checkCluster(t *testing.T, n *clustertest.Node) any {
	rows, err := n.ServicePG("up023").Query(context.Background(), "select * from kingres.check_cluster()")
	if err != nil {
		return err.Error()
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		v, _ := rows.Values()
		out = append(out, fmt.Sprint(v))
	}
	return out
}
