// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Issues 78 and 79: the extensions of a database on every server. A database that was made without sharding gets sharding later (issue 78): kingres_shard is made on
// every server and the alert extensionDiffers does not stay. An extension that was made with SQL on one server (issue 79: pg_restore) is completed on the others by
// the install, the state becomes managed and the alert resolves.

func openExtAlerts(t *testing.T, n *clustertest.Node, db, ext string) []string {
	t.Helper()
	var out []string
	for _, a := range items(t, n.Expect(200, "GET", "/alerts?state=open&limit=200", nil)) {
		if a["kind"] == "extensionDiffers" && strings.Contains(fmt.Sprint(a), ext) && strings.Contains(fmt.Sprint(a), db) {
			out = append(out, fmt.Sprint(a["title"], " / ", a["message"]))
		}
	}
	return out
}

func extState(t *testing.T, n *clustertest.Node, db, ext string) (state string, version any) {
	t.Helper()
	for _, e := range items(t, n.Expect(200, "GET", "/databases/"+db+"/extensions", nil)) {
		if e["name"] == ext {
			s, _ := e["state"].(string)
			return s, e["version"]
		}
	}
	return "absent", nil
}

func extEverywhere(t *testing.T, c *clustertest.Cluster, db, name string) string {
	t.Helper()
	var got []string
	for _, n := range c.Nodes {
		got = append(got, psScalar(t, n, db, `SELECT coalesce((SELECT extversion || '@' || extnamespace::regnamespace::text FROM pg_extension WHERE extname = '`+name+`'), '-')`))
	}
	return strings.Join(got, " ")
}

func TestIssue78ShardingMadeLaterIsOnEveryServer(t *testing.T) {
	c := clustertest.FormWithExtra(t, 3, []string{"-partition-scheduler-interval", "3s"}, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "wallet"})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	if got := extEverywhere(t, c, "wallet", "kingres_shard"); got != "- - -" {
		t.Skipf("the database was made with sharding already (%s); the test needs one without", got)
	}
	leader.Expect(200, "PATCH", "/databases/wallet", map[string]any{"sharding": map[string]any{"enabled": true}})
	got := strings.Fields(extEverywhere(t, c, "wallet", "kingres_shard"))
	if len(got) != 3 || got[0] == "-" || got[1] != got[0] || got[2] != got[0] {
		t.Fatalf("kingres_shard on the servers after the sharding switch: %v", got)
	}
	// the request repeated changes nothing and does not fail
	leader.Expect(200, "PATCH", "/databases/wallet", map[string]any{"sharding": map[string]any{"enabled": true}})
	if st, _ := extState(t, leader, "wallet", "kingres_shard"); st != "managed" {
		t.Errorf("state of kingres_shard: %s, want managed", st)
	}
	// the plan says why it is not a switch, and does not say that it is not listed
	plan := leader.Expect(200, "POST", "/databases/wallet/extensions/kingres_shard/switch-plan", map[string]any{"state": "on"})
	if b := items2(plan["blockers"]); len(b) != 1 || b[0]["code"] != "alreadyInstalled" {
		t.Errorf("plan of kingres_shard: %v", plan["blockers"])
	}
	// a distributed table works from every server
	psExec(t, leader, "wallet", `CREATE TABLE w (id bigint PRIMARY KEY, v int)`)
	psExec(t, leader, "wallet", `SELECT kingres.create_distributed_table('w', 'id')`)
	psExec(t, leader, "wallet", `INSERT INTO w SELECT g, g FROM generate_series(1, 60) g`)
	if got := psScalar(t, c.Nodes[2], "wallet", `SELECT count(*) FROM w`); got != "60" {
		t.Errorf("rows seen from the third server: %s", got)
	}
	// no alert of the extension stays: the job runs every few intervals, so wait for a clean pass
	deadline := time.Now().Add(4 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(10 * time.Second)
		if len(openExtAlerts(t, leader, "wallet", "kingres_shard")) == 0 {
			// a pass must have run after the change: wait for one more interval and look again
			time.Sleep(40 * time.Second)
			if a := openExtAlerts(t, leader, "wallet", "kingres_shard"); len(a) != 0 {
				t.Fatalf("an alert is open for kingres_shard: %v", a)
			}
			return
		}
	}
	t.Fatalf("the alert of kingres_shard is still open: %v", openExtAlerts(t, leader, "wallet", "kingres_shard"))
}

func TestIssue79InstallCompletesAPartialExtension(t *testing.T) {
	c := clustertest.FormWithExtra(t, 3, []string{"-partition-scheduler-interval", "3s"}, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "w79"})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	follower := c.Nodes[1]
	// made with SQL on one server each (what pg_restore does): pgcrypto on a follower, btree_gist on the leader
	psExec(t, follower, "w79", `CREATE EXTENSION pgcrypto`)
	psExec(t, leader, "w79", `CREATE EXTENSION btree_gist`)
	// pg_trgm at two versions on two servers: the install must refuse it, with a reason
	psExec(t, c.Nodes[2], "w79", `CREATE EXTENSION pg_trgm VERSION '1.5'`)
	psExec(t, follower, "w79", `CREATE EXTENSION pg_trgm VERSION '1.6'`)
	leader.Expect(200, "PATCH", "/databases/w79", map[string]any{"sharding": map[string]any{"enabled": true}})
	// btree_gist was made on the leader: registering the other servers (add_node) brought it to them, so it is managed already
	if st, _ := extState(t, leader, "w79", "btree_gist"); st != "managed" {
		t.Errorf("state of btree_gist: %s, want managed", st)
	}
	for _, name := range []string{"pgcrypto"} {
		if st, _ := extState(t, leader, "w79", name); st != "partial" {
			t.Fatalf("state of %s before the install: %s, want partial", name, st)
		}
		p := leader.Expect(200, "POST", "/databases/w79/extensions/"+name+"/switch-plan", map[string]any{"state": "on"})
		if p["allowed"] != true {
			t.Fatalf("plan of %s: %v", name, p["blockers"])
		}
	}
	// the alert is raised (the job runs every few intervals)
	deadline := time.Now().Add(4 * time.Minute)
	for len(openExtAlerts(t, leader, "w79", "pgcrypto")) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("no alert for the partial pgcrypto; open: %v", items(t, leader.Expect(200, "GET", "/alerts?state=open&limit=200", nil)))
		}
		time.Sleep(5 * time.Second)
	}
	before := map[string]string{"pgcrypto": extEverywhere(t, c, "w79", "pgcrypto")}
	for _, name := range []string{"pgcrypto"} {
		body := leader.Expect(202, "POST", "/databases/w79/extensions", map[string]any{"name": name})
		if res := leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute); res["state"] != "done" {
			t.Fatalf("install %s: %v", name, res["error"])
		}
		got := strings.Fields(extEverywhere(t, c, "w79", name))
		if len(got) != 3 || got[0] == "-" || got[1] != got[0] || got[2] != got[0] {
			t.Fatalf("%s on the servers after the install: %v (before: %s)", name, got, before[name])
		}
		// the one that existed is kept: its version and schema are what they were
		for _, was := range strings.Fields(before[name]) {
			if was != "-" && was != got[0] {
				t.Errorf("%s was %s and is %s", name, was, got[0])
			}
		}
		if st, _ := extState(t, leader, "w79", name); st != "managed" {
			t.Errorf("state of %s after the install: %s, want managed", name, st)
		}
	}
	// on every server now: a second install is the 409 of before
	if st, _ := leader.Do("POST", "/databases/w79/extensions", map[string]any{"name": "pgcrypto"}, nil); st != 409 {
		t.Errorf("a second install of pgcrypto: %d, want 409", st)
	}
	// the alerts resolve
	deadline = time.Now().Add(5 * time.Minute)
	for len(openExtAlerts(t, leader, "w79", "pgcrypto")) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("an alert stays open: %v", openExtAlerts(t, leader, "w79", "pgcrypto"))
		}
		time.Sleep(5 * time.Second)
	}
	// a version that differs between servers is refused with a reason
	st, p := leader.Do("POST", "/databases/w79/extensions", map[string]any{"name": "pg_trgm"}, nil)
	if st != 409 && st != 422 {
		t.Errorf("install of pg_trgm with two versions: %d %v, want a refusal", st, p)
	}
}
