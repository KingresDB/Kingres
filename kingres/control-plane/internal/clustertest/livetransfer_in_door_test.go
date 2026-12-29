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

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// noLogin fails when the requesting role can open a session of the database on any server, over TCP with or without TLS or over the local socket, or through the
// SQL console.
func noLogin(t *testing.T, f *incomingFixture, db, when string) {
	t.Helper()
	refusedEverywhere(t, f, db, when, true)
}

// refusedEverywhere is noLogin; with shut false only the logins over TCP are tried, which the rules of the transfer refuse from before the private database exists.
func refusedEverywhere(t *testing.T, f *incomingFixture, db, when string, shut bool) {
	t.Helper()
	ctx := context.Background()
	for i, n := range f.c.Nodes {
		var sockets string
		if err := n.ServicePG("postgres").QueryRow(ctx, "SHOW unix_socket_directories").Scan(&sockets); err != nil {
			t.Fatal(err)
		}
		socket, _, _ := strings.Cut(sockets, ",")
		tries := [][2]string{{"127.0.0.1", "disable"}, {"127.0.0.1", "require"}, {n.Host, "disable"}, {n.Host, "require"}}
		if shut {
			tries = append(tries, [2]string{strings.TrimSpace(socket), "disable"})
		}
		for _, try := range tries {
			cfg, err := pgx.ParseConfig("sslmode=" + try[1])
			if err != nil {
				t.Fatal(err)
			}
			cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password, cfg.Fallbacks = try[0], uint16(n.PGPort), db, "inuser", "IN-Passw0rd-user-1", nil //nolint:gosec // test ports
			cfg.ConnectTimeout = 10 * time.Second
			c, err := pgx.ConnectConfig(ctx, cfg)
			if err == nil {
				_ = c.Close(ctx)
				t.Errorf("%s: the requesting role logs in on server %d over %v", when, i, try)
			} else if !strings.Contains(err.Error(), "SQLSTATE 28000") {
				t.Errorf("%s: server %d over %v: not refused by the access rules: %v", when, i, try, err)
			}
		}
	}
	if !shut {
		return
	}
	if code, body := f.leader.Do("POST", "/query", map[string]any{"database": db, "sql": "select 1"}, nil); code != 404 {
		t.Errorf("%s: the SQL console answers %d for the private database: %v", when, code, body)
	}
}

// TestLiveTransferIncomingThePrivateDatabaseIsShut: from the end of the structure step the requesting role cannot open a session of the private database on any server,
// while the sessions that carry its rows to the other servers work. Every server is stopped and started in the copy, in the step after it and in the stream: the
// transfer goes on each time without a new sign-in of the role. A transfer whose database is not yet shut (as one that an earlier release started) is shut again. A
// CONNECTION LIMIT of the role that refuses a session is named.
func TestLiveTransferIncomingThePrivateDatabaseIsShut(t *testing.T) {
	ctx := context.Background()
	hold := t.TempDir()
	t.Setenv("KINGRES_TEST_LIVE_STEP_DIR", hold)
	holdAt := func(step string) {
		_ = os.Remove(filepath.Join(hold, "live.at"))
		if err := os.WriteFile(filepath.Join(hold, "live.hold"), []byte(step), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	release := func() {
		if err := os.Remove(filepath.Join(hold, "live.hold")); err != nil {
			t.Fatal(err)
		}
	}
	var f *incomingFixture
	var id int64 // the transfer under test, once it is started
	reached := func(step string) {
		defer func() {
			if t.Failed() && f != nil {
				_, body := f.leader.Do("GET", "/live-transfers", nil, nil)
				t.Logf("waiting for %s; the transfers: %v", step, body)
				var e string
				_ = f.c.Nodes[0].ServicePG("kingres_system").QueryRow(context.Background(), "SELECT coalesce(string_agg(kind || ' ' || state || ' ' || coalesce(error::text, ''), '; '), '') FROM kingres_cp.task WHERE kind LIKE 'transfer.%'").Scan(&e)
				t.Logf("the tasks: %.1500s", e)
				for i, n := range f.c.Nodes {
					for _, line := range strings.Split(n.LogTail(200000), "\n") {
						if strings.Contains(line, "not proved shut") {
							t.Logf("server %d: %.900s", i, line)
						}
					}
				}
			}
		}()
		until(t, 8*time.Minute, "the transfer to reach "+step, func() bool {
			b, err := os.ReadFile(filepath.Join(hold, "live.at"))
			if err == nil && strings.TrimSpace(string(b)) == step {
				return true
			}
			if f != nil && id != 0 {
				if _, body := f.leader.Do("GET", fmt.Sprintf("/live-transfers/%d", id), nil, nil); body["state"] == "failed" {
					t.Fatalf("the transfer failed before %s", step)
				}
			}
			return false
		})
	}
	f = newIncomingFixture(t)
	f.sx("CREATE TABLE public.dq (id serial PRIMARY KEY, v text)")
	f.sx("INSERT INTO public.dq (v) SELECT 'd' || g FROM generate_series(1, 500) g")
	f.sx("ALTER TABLE public.dq OWNER TO puller")
	f.sx("ALTER SEQUENCE public.dq_id_seq OWNER TO puller")
	// authentication_timeout is a setting of each instance: the step that shuts the private database waits for the largest one, here that of the second server
	loginTimeout := func(set string) {
		c := f.c.Nodes[1].ServicePG("postgres")
		defer func() { _ = c.Close(ctx) }()
		for _, q := range []string{"ALTER SYSTEM " + set, "SELECT pg_catalog.pg_reload_conf()"} {
			if _, err := c.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	waiting := func(id int64, seconds int) {
		want := fmt.Sprintf("waiting_for_logins: %d s", seconds)
		defer func() {
			if !t.Failed() {
				return
			}
			_, body := f.leader.Do("GET", fmt.Sprintf("/live-transfers/%d", id), nil, nil)
			t.Logf("the transfer: %v", body)
			for i, n := range f.c.Nodes {
				c := n.ServicePG("postgres")
				var v, src string
				_ = c.QueryRow(ctx, "SELECT setting, source FROM pg_catalog.pg_settings WHERE name = 'authentication_timeout'").Scan(&v, &src)
				_ = c.Close(ctx)
				t.Logf("server %d: authentication_timeout %s (%s)", i, v, src)
				for _, line := range strings.Split(n.LogTail(200000), "\n") {
					if strings.Contains(line, "logins under way") || strings.Contains(line, "not proved shut") {
						t.Logf("server %d: %.600s", i, line)
					}
				}
			}
		}()
		until(t, 5*time.Minute, "the transfer to say that it waits for logins", func() bool {
			_, body := f.leader.Do("GET", fmt.Sprintf("/live-transfers/%d", id), nil, nil)
			if body["state"] == "failed" {
				t.Fatalf("the transfer failed before it waited: %v", body)
			}
			return strings.Contains(fmt.Sprint(body), want)
		})
	}
	tables := []any{
		map[string]any{"schema": "public", "name": "ia", "kind": "local"}, map[string]any{"schema": "public", "name": "ib", "kind": "local"},
		map[string]any{"schema": "public", "name": "sq", "kind": "local"},
		map[string]any{"schema": "public", "name": "dq", "kind": "distributed", "distribution": map[string]any{"column": "id", "bucketCount": 12}}}
	start := func() int64 {
		f.leader.Login("inuser", "IN-Passw0rd-user-1")
		out := f.leader.Expect(201, "POST", "/live-transfers/incoming", map[string]any{"databaseName": "landed", "connectionId": f.conn, "tables": tables})
		f.leader.Login(clustertest.AdminUser, clustertest.AdminPass)
		return int64(out["transferId"].(float64))
	}
	// a wait longer than the minute the cancel is given below: an abandon is answered as for any step of the prepare, and a cancel of the task ends the wait at once
	loginTimeout("SET authentication_timeout = '80s'")
	first := start()
	waiting(first, 82)
	code, body := f.leader.Do("POST", fmt.Sprintf("/live-transfers/%d/abandon", first), map[string]any{}, nil)
	t.Logf("abandon while the prepare waits: %d %v", code, body)
	var task int64
	sys := f.c.Nodes[0].ServicePG("kingres_system")
	if err := sys.QueryRow(ctx, "SELECT id FROM kingres_cp.task WHERE kind = 'transfer.in.prepare' ORDER BY id DESC LIMIT 1").Scan(&task); err != nil {
		t.Fatal(err)
	}
	_ = sys.Close(ctx)
	if code, body := f.leader.Do("POST", fmt.Sprintf("/tasks/%d/cancel", task), nil, nil); code >= 300 {
		t.Fatalf("cancel: %d %v", code, body)
	}
	asked := time.Now()
	foWaitTask(t, f.leader, task, time.Minute, "failed", "done")
	f.wait(first, time.Minute, "failed")
	t.Logf("the canceled prepare ended after %s", time.Since(asked).Round(time.Second))

	loginTimeout("SET authentication_timeout = '90s'")
	holdAt("in.structure")
	id = start()
	reached("in.structure")
	priv := privateNameOf(t, f.c, id)
	refusedEverywhere(t, f, priv, "before the structure", false)

	// a session of the role that is open on another server when the structure is made: over its local socket, the one way in that is open then
	other := f.c.Nodes[1]
	if !other.Login("inuser", "IN-Passw0rd-user-1") {
		t.Fatal("login on the second server")
	}
	defer other.Login(clustertest.AdminUser, clustertest.AdminPass)
	if _, err := other.ServicePG("postgres").Exec(ctx, "GRANT CONNECT ON DATABASE "+priv+" TO inuser"); err != nil {
		t.Fatal(err)
	}
	var sockets string
	if err := other.ServicePG("postgres").QueryRow(ctx, "SHOW unix_socket_directories").Scan(&sockets); err != nil {
		t.Fatal(err)
	}
	socket, _, _ := strings.Cut(sockets, ",")
	cfg, err := pgx.ParseConfig("sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Fallbacks = strings.TrimSpace(socket), uint16(other.PGPort), priv, "inuser", nil //nolint:gosec // test ports
	old, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("the session on the second server: %v", err)
	}
	defer func() { _ = old.Close(ctx) }()
	release()
	time.Sleep(2 * time.Second)
	holdAt("in.copying")
	waiting(id, 92)
	loginTimeout("RESET authentication_timeout")
	reached("in.copying")
	if _, err := old.Exec(ctx, "SELECT 1"); err == nil {
		t.Error("the session of the role on the second server lives on after the structure step")
	}
	other.Login(clustertest.AdminUser, clustertest.AdminPass)
	noLogin(t, f, priv, "at the start of the copy")

	restart := func() {
		for _, n := range f.c.Nodes {
			n.Kill()
		}
		for _, n := range f.c.Nodes {
			n.Start()
		}
		until(t, 3*time.Minute, "the restarted servers to take a sign-in", func() bool { return f.leader.Login(clustertest.AdminUser, clustertest.AdminPass) })
	}
	// every server is stopped in the copy; the copy goes on to the step after it
	holdAt("in.indexes")
	restart()
	reached("in.indexes")
	noLogin(t, f, priv, "after the copy")

	// every server is stopped after the copy, and the record that the database is shut is gone, as for a transfer of an earlier release
	for _, n := range f.c.Nodes {
		n.Kill()
	}
	for _, n := range f.c.Nodes {
		n.Start()
	}
	until(t, 3*time.Minute, "the restarted servers to take a sign-in", func() bool { return f.leader.Login(clustertest.AdminUser, clustertest.AdminPass) })
	reached("in.indexes")
	if _, err := f.c.Nodes[0].ServicePG("kingres_system").Exec(ctx, "DELETE FROM kingres_cp.cluster_setting WHERE key IN ('livetransfer.in.closed', 'livetransfer.in.proved')"); err != nil {
		t.Fatal(err)
	}
	holdAt("in.streaming")
	reached("in.streaming")
	noLogin(t, f, priv, "after the database was shut again")
	release()
	f.wait(id, 8*time.Minute, "streaming")

	// every server is stopped in the stream while the source goes on writing
	for _, n := range f.c.Nodes {
		n.Kill()
	}
	f.sx("INSERT INTO public.dq (v) SELECT 'down' || g FROM generate_series(1, 100) g")
	f.sx("UPDATE public.ia SET v = 'down' WHERE id < 100")
	for _, n := range f.c.Nodes {
		n.Start()
	}
	until(t, 3*time.Minute, "the restarted servers to take a sign-in", func() bool { return f.leader.Login(clustertest.AdminUser, clustertest.AdminPass) })
	f.wait(id, 5*time.Minute, "streaming")
	noLogin(t, f, priv, "in the stream after a restart")

	// the CONNECTION LIMIT of the role refuses the sessions on the other servers (each server keeps its own copy of the role)
	limit := func(n int) {
		for i, node := range f.c.Nodes {
			if _, err := node.ServicePG("postgres").Exec(ctx, fmt.Sprintf("ALTER ROLE inuser CONNECTION LIMIT %d", n)); err != nil {
				t.Fatalf("server %d: %v", i, err)
			}
		}
	}
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/pause", id), nil)
	f.wait(id, time.Minute, "paused")
	limit(0)
	f.sx("INSERT INTO public.dq (v) SELECT 'limit' || g FROM generate_series(1, 100) g")
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/resume", id), nil)
	var last map[string]any
	seen := ""
	until(t, 3*time.Minute, "the transfer to name the CONNECTION LIMIT", func() bool {
		last = f.leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d", id), nil)
		if cur := fmt.Sprint(last["state"], " / ", last["stateDetail"]); cur != seen {
			seen = cur
			t.Log(cur)
		}
		return strings.Contains(fmt.Sprint(last["stateDetail"]), "CONNECTION LIMIT 0")
	})
	limit(-1)
	if last["state"] == "paused" {
		f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/resume", id), nil)
	}
	f.wait(id, 5*time.Minute, "streaming")

	// a server that cannot be asked holds the stream, although the rows of these tables are all on the leader's server
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/pause", id), nil)
	f.wait(id, time.Minute, "paused")
	f.c.Nodes[2].Kill()
	f.sx("UPDATE public.ia SET v = 'server_down' WHERE id < 10")
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/resume", id), nil)
	leaderDB := f.c.Nodes[0].ServicePG(priv)
	applied := func() (n int) {
		if err := leaderDB.QueryRow(ctx, "SELECT count(*) FROM public.ia WHERE v = 'server_down'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	time.Sleep(90 * time.Second)
	if n := applied(); n != 0 {
		t.Errorf("%d changes were applied while a server could not be asked", n)
	}
	f.c.Nodes[2].Start()
	until(t, 5*time.Minute, "the stream to go on", func() bool { return applied() > 0 })
	f.wait(id, 5*time.Minute, "streaming")

	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/cutover", id), map[string]any{"confirm": "the writers of the source are stopped", "verification": "checksums"})
	f.wait(id, 10*time.Minute, "finished")
	const dq = "select count(*)||':'||md5(string_agg(id||'|'||v, ',' order by id)) from public.dq"
	for _, q := range []string{finishStateQ, dq} {
		var want, got string
		if err := f.sc.QueryRow(ctx, q).Scan(&want); err != nil {
			t.Fatal(err)
		}
		if err := f.c.Nodes[0].ServicePG("landed").QueryRow(ctx, q).Scan(&got); err != nil || got != want {
			t.Fatalf("the data differs:\nsource  %s\ncluster %s (%v)", want, got, err)
		}
	}
}
