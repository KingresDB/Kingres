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
	ctx := context.Background()
	for i, n := range f.c.Nodes {
		var sockets string
		if err := n.ServicePG("postgres").QueryRow(ctx, "SHOW unix_socket_directories").Scan(&sockets); err != nil {
			t.Fatal(err)
		}
		socket, _, _ := strings.Cut(sockets, ",")
		for _, try := range [][2]string{{"127.0.0.1", "disable"}, {"127.0.0.1", "require"}, {n.Host, "disable"}, {n.Host, "require"}, {strings.TrimSpace(socket), "disable"}} {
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
	reached := func(step string) {
		until(t, 8*time.Minute, "the transfer to reach "+step, func() bool {
			b, err := os.ReadFile(filepath.Join(hold, "live.at"))
			return err == nil && strings.TrimSpace(string(b)) == step
		})
	}
	f := newIncomingFixture(t)
	f.sx("CREATE TABLE public.dq (id serial PRIMARY KEY, v text)")
	f.sx("INSERT INTO public.dq (v) SELECT 'd' || g FROM generate_series(1, 500) g")
	f.sx("ALTER TABLE public.dq OWNER TO puller")
	f.sx("ALTER SEQUENCE public.dq_id_seq OWNER TO puller")
	if !f.leader.Login("inuser", "IN-Passw0rd-user-1") {
		t.Fatal("login")
	}
	holdAt("in.copying")
	tables := []any{
		map[string]any{"schema": "public", "name": "ia", "kind": "local"}, map[string]any{"schema": "public", "name": "ib", "kind": "local"},
		map[string]any{"schema": "public", "name": "sq", "kind": "local"},
		map[string]any{"schema": "public", "name": "dq", "kind": "distributed", "distribution": map[string]any{"column": "id", "bucketCount": 12}}}
	out := f.leader.Expect(201, "POST", "/live-transfers/incoming", map[string]any{"databaseName": "landed", "connectionId": f.conn, "tables": tables})
	id := int64(out["transferId"].(float64))
	f.leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	reached("in.copying")
	priv := privateNameOf(t, f.c, id)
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
	if _, err := f.c.Nodes[0].ServicePG("kingres_system").Exec(ctx, "DELETE FROM kingres_cp.cluster_setting WHERE key = 'livetransfer.in.closed'"); err != nil {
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
