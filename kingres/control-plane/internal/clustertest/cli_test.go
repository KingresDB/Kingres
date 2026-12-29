// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cli"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// kingres-cli against a real cluster: three servers that serve HTTPS, the CLI trusting the certificate of
// the server through its CA file and talking to a server that is not the manager leader (the leader's answer
// is relayed). It runs the commands an operator uses, end to end: sign in, look at the cluster, create a
// database, distribute tables, run SQL, export a table and import the file again, export and validate a
// database archive, change the configuration, read the ledger, the audit log and the alerts, and drain and
// remove a server, following the tasks with --wait.

type cliRun struct {
	t    *testing.T
	home string
	vars map[string]string
}

// do runs the CLI. A command that follows a task (--wait) or ends a session (logout) is given --retry 3: the server answers 503 with Retry-After while its own
// instance restarts (a loaded machine makes that last longer than the 10 s the server waits), and the default of the CLI is not to repeat.
func (r *cliRun) do(args ...string) (int, string, string) {
	r.t.Helper()
	if len(args) > 0 && (args[0] == "logout" || slices.Contains(args, "--wait")) {
		args = append(slices.Clone(args), "--retry", "3")
	}
	var out, errb bytes.Buffer
	app := &cli.App{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Getenv: func(k string) string { return r.vars[k] }, PollInterval: 500 * time.Millisecond}
	code := cli.Main(context.Background(), app, args)
	return code, out.String(), errb.String()
}

// ok runs a command that must succeed and returns what it printed.
func (r *cliRun) ok(args ...string) string {
	r.t.Helper()
	code, out, errs := r.do(args...)
	if code != 0 {
		r.t.Fatalf("kingres-cli %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, out, errs)
	}
	return out
}

func (r *cliRun) json(args ...string) map[string]any {
	r.t.Helper()
	out := r.ok(append(args, "--json")...)
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		r.t.Fatalf("kingres-cli %s: not JSON: %v\n%s", strings.Join(args, " "), err, out)
	}
	return m
}

func TestCLIEndToEnd(t *testing.T) {
	c := clustertest.FormTLS(t, 3, nil, nil)
	leader := c.Leader()
	for _, n := range c.Nodes {
		n.Login(clustertest.AdminUser, clustertest.AdminPass)
	}
	// The CLI talks to a follower.
	front := c.Nodes[1]
	home := t.TempDir()
	r := &cliRun{t: t, home: home, vars: map[string]string{
		"KINGRES_CONFIG":  filepath.Join(home, "cli.json"),
		"KINGRES_URL":     "https://" + front.RestAddr(),
		"KINGRES_CA_FILE": filepath.Join(front.Dir, "public.crt"),
	}}

	// Without a sign-in the CLI is refused (exit 4), and an untrusted certificate is exit 3.
	if code, _, errs := r.do("server", "list"); code != cli.ExitAuth {
		t.Fatalf("not signed in: exit %d %s", code, errs)
	}
	bad := &cliRun{t: t, home: home, vars: map[string]string{"KINGRES_CONFIG": r.vars["KINGRES_CONFIG"], "KINGRES_URL": r.vars["KINGRES_URL"]}}
	if code, _, _ := bad.do("health", "live"); code != cli.ExitConnect {
		t.Fatalf("untrusted certificate: exit %d", code)
	}

	t.Run("sign in", func(t *testing.T) {
		r.vars["KINGRES_PASSWORD"] = clustertest.AdminPass
		out := r.ok("login", "--user", clustertest.AdminUser)
		if !strings.Contains(out, "signed in as "+clustertest.AdminUser) || strings.Contains(out, clustertest.AdminPass) {
			t.Fatalf("login output %q", out)
		}
		delete(r.vars, "KINGRES_PASSWORD")
		b, _ := os.ReadFile(r.vars["KINGRES_CONFIG"])
		if strings.Contains(string(b), clustertest.AdminPass) {
			t.Fatal("the password is in the config file")
		}
		if me := r.json("whoami"); me["username"] != clustertest.AdminUser {
			t.Fatalf("whoami %v", me)
		}
		if code, _, _ := (&cliRun{t: t, vars: map[string]string{"KINGRES_URL": r.vars["KINGRES_URL"], "KINGRES_CA_FILE": r.vars["KINGRES_CA_FILE"], "KINGRES_CONFIG": filepath.Join(home, "x.json"), "KINGRES_PASSWORD": "wrong"}}).do("login", "--user", clustertest.AdminUser); code != cli.ExitAuth {
			t.Fatalf("wrong password: exit %d", code)
		}
	})

	t.Run("look at the cluster", func(t *testing.T) {
		if out := r.ok("health", "ready"); !strings.Contains(out, "CHECK") {
			t.Fatalf("ready %q", out)
		}
		st := r.json("cluster", "status")
		if st["name"] != "multi" {
			t.Fatalf("cluster status %v", st)
		}
		servers := r.json("server", "list")["items"].([]any)
		if len(servers) != 3 {
			t.Fatalf("servers %v", servers)
		}
		if out := r.ok("server", "list"); !strings.Contains(out, leader.Host) {
			t.Fatalf("server table %q", out)
		}
		r.ok("server", "show", leader.Host)
		if top := r.json("cluster", "topology")["groups"].([]any); len(top) < 1 {
			t.Fatalf("topology %v", top)
		}
		r.ok("failover", "status")
		r.ok("rebalance", "status")
		r.ok("alert", "list")
		r.ok("config", "summary")
		r.ok("role", "list")
		r.ok("cluster-roles")
	})

	// A table that SQL creates exists on the server that ran the statement, and the manager works on its
	// own catalog: from here on the CLI talks to the manager leader (the follower was used for the reads above).
	r = &cliRun{t: t, home: home, vars: map[string]string{
		"KINGRES_CONFIG":   filepath.Join(home, "leader.json"),
		"KINGRES_URL":      "https://" + leader.RestAddr(),
		"KINGRES_CA_FILE":  filepath.Join(leader.Dir, "public.crt"),
		"KINGRES_PASSWORD": clustertest.AdminPass,
	}}
	r.ok("login", "--user", clustertest.AdminUser)
	delete(r.vars, "KINGRES_PASSWORD")

	t.Run("database and tables", func(t *testing.T) {
		out := r.ok("database", "create", "clidb", "--sharded", "--buckets", "12", "--ledger-mode", "optIn", "--wait")
		if !strings.Contains(out, "done") {
			t.Fatalf("create output %q", out)
		}
		if out := r.ok("database", "list"); !strings.Contains(out, "clidb") {
			t.Fatalf("database list %q", out)
		}
		r.ok("database", "show", "clidb")
		q := func(sql string) string { return r.ok("query", "--database", "clidb", sql) }
		q("create table public.orders (id bigint primary key, customer int not null, note text)")
		q("create table public.countries (code text primary key, name text)")
		q("insert into public.orders select g, g % 7, 'n' || g from generate_series(1, 200) g")
		q("insert into public.countries values ('NL', 'Netherlands'), ('IR', 'Iran')")
		r.ok("table", "distribute", "clidb/public.orders", "--column", "id", "--wait")
		r.ok("table", "reference", "clidb/public.countries", "--wait")
		tbl := r.json("table", "show", "clidb/public.orders")
		if d, _ := tbl["distribution"].(map[string]any); d["method"] != "hash" {
			t.Fatalf("table show %v", tbl)
		}
		if out := r.ok("table", "list", "clidb"); !strings.Contains(out, "orders") || !strings.Contains(out, "hash") || !strings.Contains(out, "reference") {
			t.Fatalf("table list %q", out)
		}
		if out := q("select count(*) as n from public.orders"); !strings.Contains(out, "200") {
			t.Fatalf("count %q", out)
		}
		// A refused request shows the problem and exits 8.
		if code, _, errs := r.do("table", "distribute", "clidb/public.orders", "--column", "id"); code != cli.ExitRejected && code != cli.ExitConflict {
			t.Fatalf("distribute twice: exit %d %s", code, errs)
		}
		r.ok("task", "list", "--limit", "5")
		r.ok("audit", "list", "--action", "createDatabase")
		for _, it := range r.json("audit", "list", "--action", "createDatabase")["items"].([]any) {
			if ev := it.(map[string]any); ev["resourceType"] != "database" || ev["resourceId"] == "" || ev["resourceId"] == nil {
				t.Errorf("the audit record of createDatabase names %v %v", ev["resourceType"], ev["resourceId"])
			}
		}
		if m := r.json("audit", "list", "--action", "createDatabase")["items"].([]any); len(m) == 0 {
			t.Fatal("the audit log does not show createDatabase")
		}
	})

	t.Run("export and import", func(t *testing.T) {
		r.ok("api", "call", "updateClusterSettings", "--data", `{"dataTransfer":{"enabled":true,"maxConcurrent":4}}`, "--yes")
		csv := filepath.Join(home, "orders.csv")
		r.ok("table", "export", "clidb/public.orders", "--out", csv)
		b, err := os.ReadFile(csv)
		if err != nil || strings.Count(string(b), "\n") != 201 {
			t.Fatalf("exported file: %v lines %d", err, strings.Count(string(b), "\n"))
		}
		r.ok("query", "--database", "clidb", "create table public.orders2 (like public.orders)")
		r.ok("table", "import", "clidb/public.orders2", "--file", csv, "--header", "skip", "--wait")
		if out := r.ok("query", "--database", "clidb", "select count(*) as n from public.orders2"); !strings.Contains(out, "200") {
			t.Fatalf("imported count %q", out)
		}
		arch := filepath.Join(home, "clidb.kdb")
		r.ok("database", "export", "clidb", "--out", arch)
		if st, err := os.Stat(arch); err != nil || st.Size() == 0 {
			t.Fatalf("archive %v", err)
		}
		r.ok("database", "validate-archive", "--file", arch, "--wait")
		r.ok("database", "import", "--file", arch, "--name", "clidb2", "--wait", "--wait-timeout", "15m")
		if out := r.ok("query", "--database", "clidb2", "select count(*) as n from public.orders"); !strings.Contains(out, "200") {
			t.Fatalf("imported database count %q", out)
		}
		r.ok("export", "list")
	})

	t.Run("configuration", func(t *testing.T) {
		if m := r.json("config", "preview", "--set", "cluster:work_mem=8MB"); m["valid"] != true {
			t.Fatalf("preview %v", m)
		}
		r.ok("config", "apply", "--set", "cluster:work_mem=8MB", "--wait")
		if out := r.ok("config", "changes", "--name", "work_mem"); !strings.Contains(out, "work_mem") {
			t.Fatalf("changes %q", out)
		}
		r.ok("config", "param", "work_mem")
	})

	t.Run("ledger", func(t *testing.T) {
		r.ok("ledger", "status", "clidb")
		r.ok("ledger", "overview")
		r.ok("ledger", "digests", "clidb")
		r.ok("ledger", "anchors", "clidb")
	})

	t.Run("rebalance and drain", func(t *testing.T) {
		r.ok("rebalance", "plan")
		victim := c.Nodes[2]
		if victim == leader || victim == front {
			t.Fatal("test setup: the victim must be neither the leader nor the front")
		}
		r.ok("server", "drain-preview", victim.Host)
		// The standbys of a new cluster may still be coming up: the drain is refused with 409 group_degraded until
		// they are healthy (exit code 7), and the operator repeats it.
		for end := time.Now().Add(5 * time.Minute); ; time.Sleep(3 * time.Second) {
			code, out, errs := r.do("server", "drain", victim.Host, "--remove-when-done", "--acknowledge-local-data", "--wait", "--wait-timeout", "25m", "--yes")
			if code == 0 {
				break
			}
			if code != cli.ExitConflict || !strings.Contains(errs, "group_degraded") || time.Now().After(end) {
				t.Fatalf("server drain: exit %d stdout: %s stderr: %s", code, out, errs)
			}
		}
		// The removal is the task that --remove-when-done makes after the drain task has ended: wait for the server
		// to go, and ask for the removal with the CLI if it has not started.
		var servers []any
		for end, asked := time.Now().Add(3*time.Minute), false; ; time.Sleep(2 * time.Second) {
			servers = r.json("server", "list")["items"].([]any)
			if len(servers) == 2 {
				break
			}
			if !asked && time.Now().After(end.Add(-2*time.Minute)) {
				asked = true
				if code, out, errs := r.do("server", "remove", victim.Host, "--yes", "--wait"); code != 0 && code != cli.ExitConflict {
					t.Fatalf("server remove: exit %d %s %s", code, out, errs)
				}
			}
			if time.Now().After(end) {
				t.Fatalf("servers after the drain and removal: %v", servers)
			}
		}
		// The data survived.
		if out := r.ok("query", "--database", "clidb", "select count(*) as n from public.orders"); !strings.Contains(out, "200") {
			t.Fatalf("count after the drain %q", out)
		}
		// Drop the second database.
		r.ok("database", "drop", "clidb2", "--yes", "--wait")
		if out := r.ok("database", "list"); strings.Contains(out, "clidb2") {
			t.Fatalf("dropped database is listed:\n%s", out)
		}
	})

	t.Run("sign out", func(t *testing.T) {
		r.ok("logout")
		if code, _, _ := r.do("server", "list"); code != cli.ExitAuth {
			t.Fatalf("after logout: exit %d", code)
		}
	})
}
