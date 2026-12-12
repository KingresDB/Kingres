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

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// incomingFixture is a three-server TLS cluster, an external source with the tables ia, ib (a foreign key to ia) and sq (a serial), a connection to it and the
// requesting role "inuser".
type incomingFixture struct {
	t      *testing.T
	c      *clustertest.Cluster
	leader *clustertest.Node
	src    *externalPG
	sc     *pgx.Conn
	conn   int64
}

func newIncomingFixture(t *testing.T) *incomingFixture {
	t.Helper()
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
	f := &incomingFixture{t: t, c: c, leader: leader, src: src, sc: src.admin("srcdb")}
	for _, s := range []string{
		"CREATE TABLE public.ia (id bigint PRIMARY KEY, tenant int NOT NULL, v text)",
		"CREATE TABLE public.ib (id int PRIMARY KEY, a_id bigint REFERENCES public.ia (id), note text)",
		"CREATE TABLE public.sq (id serial PRIMARY KEY, v text)",
		"INSERT INTO public.ia SELECT g, g % 5, 'v' || g FROM generate_series(1, 300) g",
		"INSERT INTO public.ib SELECT g, g, 'n' || g FROM generate_series(1, 50) g",
		"INSERT INTO public.sq (v) SELECT 's' || g FROM generate_series(1, 5) g",
		"SELECT nextval('public.sq_id_seq') FROM generate_series(1, 20)",
		"GRANT SELECT ON ALL TABLES IN SCHEMA public TO puller", "GRANT CREATE ON DATABASE srcdb TO puller",
		"ALTER TABLE public.ia OWNER TO puller", "ALTER TABLE public.ib OWNER TO puller", "ALTER TABLE public.sq OWNER TO puller", "ALTER SEQUENCE public.sq_id_seq OWNER TO puller",
	} {
		f.sx(s)
	}
	leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"liveTransfer": map[string]any{"enabled": true}})
	made := leader.Expect(201, "POST", "/transfer-connections", map[string]any{"name": "srcdb", "purpose": "source", "host": "127.0.0.1", "port": src.port, "databaseName": "srcdb",
		"userName": "puller", "sslmode": "verify-full", "password": "puller-pass-1", "rootCertificate": string(src.caPEM)})
	f.conn = int64(made["connectionId"].(float64))
	return f
}

func (f *incomingFixture) sx(sql string) {
	f.t.Helper()
	if _, err := f.sc.Exec(context.Background(), sql); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

// start makes the requesting role start the transfer of the database "landed" and returns its id; the session of the leader is the administrator again after it.
func (f *incomingFixture) start() int64 {
	f.t.Helper()
	if !f.leader.Login("inuser", "IN-Passw0rd-user-1") {
		f.t.Fatal("the requesting role cannot log in")
	}
	out := f.leader.Expect(201, "POST", "/live-transfers/incoming", map[string]any{"databaseName": "landed", "connectionId": f.conn})
	f.leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	return int64(out["transferId"].(float64))
}

func (f *incomingFixture) wait(id int64, d time.Duration, want string) map[string]any {
	f.t.Helper()
	deadline := time.Now().Add(d)
	var last map[string]any
	for time.Now().Before(deadline) {
		last = f.leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d", id), nil)
		if last["state"] == want {
			return last
		}
		if s := fmt.Sprint(last["state"]); (s == "failed" || s == "broken" || s == "abandoned" || s == "finished") && s != want {
			break
		}
		time.Sleep(3 * time.Second)
	}
	f.t.Fatalf("the transfer is %v (%v), wanted %s\n%s\nsource log:\n%s", last["state"], last["stateDetail"], want, f.leader.LogTail(120), f.src.log())
	return nil
}

// sourceLeft counts the slots and publications of transfers that the source still has.
func (f *incomingFixture) sourceLeft() int {
	var n int
	if err := f.sc.QueryRow(context.Background(), "SELECT (SELECT count(*) FROM pg_replication_slots WHERE slot_name LIKE 'kingres_xfer_%') + (SELECT count(*) FROM pg_publication WHERE pubname LIKE 'kingres_xfer_%')").Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *incomingFixture) dbCount(name string) int {
	var n int
	for _, node := range f.c.Nodes {
		var k int
		if err := node.ServicePG("postgres").QueryRow(context.Background(), "SELECT count(*) FROM pg_database WHERE datname = $1", name).Scan(&k); err != nil {
			f.t.Fatal(err)
		}
		n += k
	}
	return n
}

const finishStateQ = "select (select count(*)||':'||md5(string_agg(id||'|'||tenant||'|'||coalesce(v,'~'), ',' order by id)) from public.ia) || ' / ' || (select count(*)||':'||md5(string_agg(id||'|'||coalesce(a_id::text,'~')||'|'||coalesce(note,'~'), ',' order by id)) from public.ib) || ' / ' || (select count(*)||':'||md5(string_agg(id||'|'||v, ',' order by id)) from public.sq)"

// TestLiveTransferIncomingFinish takes an incoming transfer through its whole life: the copy, the stream, changes on the source, the cutover with the typed
// confirmation and the checksums, the foreign key, the sequences, the rename, and the objects that are gone.
func TestLiveTransferIncomingFinish(t *testing.T) {
	ctx := context.Background()
	f := newIncomingFixture(t)
	id := f.start()
	f.wait(id, 8*time.Minute, "streaming")
	for _, s := range []string{
		"INSERT INTO public.ia SELECT g, g % 5, 'live' || g FROM generate_series(301, 400) g",
		"UPDATE public.ia SET v = 'upd' WHERE id BETWEEN 10 AND 60",
		"UPDATE public.ib SET note = NULL WHERE id % 5 = 0",
		"INSERT INTO public.sq (v) VALUES ('late')",
	} {
		f.sx(s)
	}
	// the cutover needs the typed confirmation
	f.leader.Expect(422, "POST", fmt.Sprintf("/live-transfers/%d/cutover", id), map[string]any{"confirm": "yes", "verification": "counts"})
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/cutover", id), map[string]any{"confirm": "the writers of the source are stopped", "verification": "checksums"})
	done := f.wait(id, 10*time.Minute, "finished")
	t.Logf("finished: %v", done)
	var want string
	if err := f.sc.QueryRow(ctx, finishStateQ).Scan(&want); err != nil {
		t.Fatal(err)
	}
	// the database has its final name and the data is the source's
	var got string
	if err := f.c.Nodes[0].ServicePG("landed").QueryRow(ctx, finishStateQ).Scan(&got); err != nil || got != want {
		t.Fatalf("the data differs:\nsource  %s\ncluster %s (%v)", want, got, err)
	}
	// the requesting role can use it
	rc, err := f.c.Nodes[0].PG(ctx, "inuser", "IN-Passw0rd-user-1", "landed")
	if err != nil {
		t.Fatalf("the requesting role cannot connect to the final database: %v", err)
	}
	defer rc.Close(ctx)
	var valid int
	if err := rc.QueryRow(ctx, "SELECT count(*) FROM pg_constraint WHERE contype = 'f' AND convalidated AND conrelid = 'public.ib'::regclass").Scan(&valid); err != nil || valid != 1 {
		t.Errorf("the foreign key is not made and valid: %d %v", valid, err)
	}
	var next int64
	if err := rc.QueryRow(ctx, "SELECT nextval('public.sq_id_seq')").Scan(&next); err != nil || next < 26 {
		t.Errorf("the sequence is not ahead of the source's (last value 26): %d %v", next, err)
	}
	// sq is a local table: its sequence lives where its group is, and every node that has it must be ahead of the source
	seen := 0
	for i, n := range f.c.Nodes {
		var lv int64
		if err := n.ServicePG("landed").QueryRow(ctx, "SELECT last_value FROM public.sq_id_seq").Scan(&lv); err != nil {
			continue
		}
		seen++
		if lv < 26 {
			t.Errorf("node %d: the sequence is %d", i, lv)
		}
	}
	if seen == 0 {
		t.Error("no node has the sequence")
	}
	if n := f.dbCount("landed"); n < 3 {
		t.Errorf("the final database is on %d of 3 servers", n)
	}
	var priv int
	for _, node := range f.c.Nodes {
		var k int
		if err := node.ServicePG("postgres").QueryRow(ctx, "SELECT count(*) FROM pg_database WHERE datname LIKE $1", fmt.Sprintf("kingres_transfer_%d_%%", id)).Scan(&k); err == nil {
			priv += k
		}
	}
	if priv != 0 {
		t.Errorf("%d private databases are left", priv)
	}
	if n := f.sourceLeft(); n != 0 {
		t.Errorf("left on the source: %d", n)
	}
}

// TestLiveTransferIncomingVerificationFailsAndAbandon: a difference found at the cutover leaves the transfer in the cutover and names the table; the abandon of a
// transfer in the cutover removes everything.
func TestLiveTransferIncomingVerificationFailsAndAbandon(t *testing.T) {
	ctx := context.Background()
	f := newIncomingFixture(t)
	id := f.start()
	f.wait(id, 8*time.Minute, "streaming")
	var priv string
	if err := f.c.Nodes[0].ServicePG("postgres").QueryRow(ctx, "SELECT datname FROM pg_database WHERE datname LIKE $1", fmt.Sprintf("kingres_transfer_%d_%%", id)).Scan(&priv); err != nil {
		t.Fatal(err)
	}
	// a row that is gone from the cluster only (as a stray write would do)
	if _, err := f.c.Nodes[0].ServicePG(priv).Exec(ctx, "DELETE FROM public.sq WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/cutover", id), map[string]any{"confirm": "the writers of the source are stopped", "verification": "counts"})
	deadline := time.Now().Add(6 * time.Minute)
	var cur map[string]any
	for time.Now().Before(deadline) {
		cur = f.leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d", id), nil)
		if cur["state"] == "cutover" && fmt.Sprint(cur["stateDetail"]) == "verification_failed" {
			break
		}
		if cur["state"] == "finished" || cur["state"] == "failed" || cur["state"] == "broken" {
			t.Fatalf("the transfer is %v: a difference must stop it in the cutover", cur)
		}
		time.Sleep(3 * time.Second)
	}
	if cur["state"] != "cutover" || fmt.Sprint(cur["stateDetail"]) != "verification_failed" {
		t.Fatalf("the transfer is %v\n%s", cur, f.leader.LogTail(80))
	}
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/abandon", id), map[string]any{})
	f.wait(id, 4*time.Minute, "abandoned")
	if n := f.sourceLeft(); n != 0 {
		t.Errorf("left on the source: %d", n)
	}
	if n := f.dbCount(priv); n != 0 {
		t.Errorf("the private database is left on %d servers", n)
	}
	if n := f.dbCount("landed"); n != 0 {
		t.Errorf("a database of the final name exists on %d servers", n)
	}
}

// abandon asks for the abandon until it is accepted (a task of the transfer may still run) and waits for the end.
func (f *incomingFixture) abandon(id int64) {
	f.t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		code, _ := f.leader.Do("POST", fmt.Sprintf("/live-transfers/%d/abandon", id), map[string]any{}, nil)
		if code == 200 || code == 202 {
			break
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("the abandon is not accepted: %d", code)
		}
		time.Sleep(3 * time.Second)
	}
	f.wait(id, 5*time.Minute, "abandoned")
}

// TestLiveTransferIncomingAbandonWhileCopying abandons as soon as the transfer copies: nothing is left on the source or in the cluster.
func TestLiveTransferIncomingAbandonWhileCopying(t *testing.T) {
	f := newIncomingFixture(t)
	id := f.start()
	deadline := time.Now().Add(6 * time.Minute)
	for time.Now().Before(deadline) {
		cur := f.leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d", id), nil)
		if cur["state"] == "copying" || cur["state"] == "streaming" {
			break
		}
		time.Sleep(time.Second)
	}
	f.abandon(id)
	if n := f.sourceLeft(); n != 0 {
		t.Errorf("left on the source: %d", n)
	}
	var priv int
	for _, node := range f.c.Nodes {
		var k int
		if err := node.ServicePG("postgres").QueryRow(context.Background(), "SELECT count(*) FROM pg_database WHERE datname LIKE $1", fmt.Sprintf("kingres_transfer_%d_%%", id)).Scan(&k); err == nil {
			priv += k
		}
	}
	if priv != 0 {
		t.Errorf("%d private databases are left", priv)
	}
}

// TestLiveTransferIncomingStructureChange: a column added on the source stops the stream at that transaction with the code, and the abandon removes everything.
func TestLiveTransferIncomingStructureChange(t *testing.T) {
	f := newIncomingFixture(t)
	id := f.start()
	f.wait(id, 8*time.Minute, "streaming")
	f.sx("ALTER TABLE public.ia ADD COLUMN extra int")
	f.sx("INSERT INTO public.ia (id, tenant, v, extra) VALUES (9001, 1, 'after', 7)")
	cur := f.wait(id, 3*time.Minute, "paused")
	if fmt.Sprint(cur["stateDetail"]) != "structure_changed" {
		t.Errorf("the code of the pause is %v", cur["stateDetail"])
	}
	f.abandon(id)
	if n := f.sourceLeft(); n != 0 {
		t.Errorf("left on the source: %d", n)
	}
}
