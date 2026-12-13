// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The live transfer end to end (phase 24): a cluster of three servers with a sharded database pushes to an external PostgreSQL server that is another instance on this
// machine (a build of kingresd with the tag kingres_testhooks lets the guard connect to loopback, KINGRES_TEST_LIVE_ALLOW_LOOPBACK=1). The target is started here with
// TLS (a certificate for 127.0.0.1) and trusts the root certificate of the cluster for the subscriptions (sslrootcert=system with SSL_CERT_FILE). KINGRES_E2E_TARGET_BIN
// names the program directory of the target when it is another major than the cluster's (default: the same install).

// externalPG is a PostgreSQL server of its own that plays the other server of a push.
type externalPG struct {
	t       *testing.T
	bin     string
	dir     string
	port    int
	caPEM   []byte
	running bool
	// nodeCert and nodeKey are a server certificate of the cluster that the target presents (PGSSLCERT, PGSSLKEY): on one machine every connection arrives from 127.0.0.1,
	// which the pg_hba.conf of the cluster lists as a node address (a certificate rule written before the rule of the transfer), so the target is let in as a node.
	nodeCert, nodeKey string
	// container and password: the source is a docker container (startSourcePG)
	container, password string
}

func (e *externalPG) pg(prog string, args ...string) (string, error) {
	cmd := exec.Command(filepath.Join(e.bin, prog), args...) //nolint:gosec // programs of the install under test
	cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+filepath.Join(filepath.Dir(e.bin), "lib")+":"+filepath.Join(filepath.Dir(e.bin), "lib", "x86_64-linux-gnu")+":"+os.Getenv("LD_LIBRARY_PATH"),
		"SSL_CERT_FILE="+filepath.Join(e.dir, "cluster-ca.pem"), "PGSSLCERT="+e.nodeCert, "PGSSLKEY="+e.nodeKey)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// startExternalPG makes and starts the target server: wal_level replica is enough (it subscribes), the workers are many because three groups send to it, and the login
// "pusher" is a superuser (the variant with another login is the second transfer).
func startExternalPG(t *testing.T, root string, clusterCA []byte, nodeCert, nodeKey string) *externalPG {
	t.Helper()
	bin := os.Getenv("KINGRES_E2E_TARGET_BIN")
	if bin == "" {
		bin = pgtest.BinDir()
	}
	e := &externalPG{t: t, bin: bin, dir: filepath.Join(root, "ext"), port: pgtest.FreePort(t), nodeCert: nodeCert, nodeKey: nodeKey}
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, "cluster-ca.pem"), clusterCA, 0o600); err != nil {
		t.Fatal(err)
	}
	// a certificate for 127.0.0.1; it is its own root
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(77), Subject: pkix.Name{CommonName: "external"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(key)
	e.caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	crt, keyf := filepath.Join(e.dir, "server.crt"), filepath.Join(e.dir, "server.key")
	if err := os.WriteFile(crt, e.caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyf, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(e.dir, "data")
	if out, err := e.pg("initdb", "-D", data, "-U", "postgres", "--auth-local=trust", "--auth-host=scram-sha-256", "-E", "UTF8"); err != nil {
		t.Fatalf("initdb: %v\n%s", err, out)
	}
	hba := "host all postgres 127.0.0.1/32 trust\nhostssl all all 127.0.0.1/32 scram-sha-256\n"
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(hba), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := strings.Join([]string{"-c port=" + strconv.Itoa(e.port), "-c listen_addresses=127.0.0.1", "-c unix_socket_directories=" + e.dir, "-c ssl=on", "-c ssl_cert_file=" + crt, "-c ssl_key_file=" + keyf,
		"-c max_worker_processes=32", "-c max_logical_replication_workers=16", "-c max_sync_workers_per_subscription=2", "-c password_encryption=scram-sha-256", "-c wal_level=logical", "-c max_wal_senders=16", "-c max_replication_slots=16"}, " ")
	if out, err := e.pg("pg_ctl", "-D", data, "-o", opts, "-w", "-t", "120", "-l", filepath.Join(e.dir, "server.log"), "start"); err != nil {
		t.Fatalf("pg_ctl start: %v\n%s\n%s", err, out, e.log())
	}
	e.running = true
	t.Cleanup(func() {
		if e.running {
			_, _ = e.pg("pg_ctl", "-D", data, "-m", "immediate", "-w", "-t", "60", "stop")
		}
	})
	return e
}

func (e *externalPG) log() string {
	if e.container != "" {
		out, _ := exec.Command("docker", "logs", "--tail", "60", e.container).CombinedOutput()
		return string(out)
	}
	b, _ := os.ReadFile(filepath.Join(e.dir, "server.log"))
	if len(b) > 6000 {
		b = b[len(b)-6000:]
	}
	return string(b)
}

// admin connects as the superuser postgres (no TLS, trust).
func (e *externalPG) admin(db string) *pgx.Conn {
	e.t.Helper()
	dsn, err := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(e.port)}, pgconninfo.Pair{Key: "user", Value: "postgres"},
		pgconninfo.Pair{Key: "dbname", Value: db}, pgconninfo.Pair{Key: "sslmode", Value: "disable"}, pgconninfo.Pair{Key: "connect_timeout", Value: "10"})
	if err != nil {
		e.t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		e.t.Fatal(err)
	}
	if e.password != "" {
		cfg.Password = e.password
	}
	c, err := pgx.ConnectConfig(context.Background(), cfg)
	if err != nil {
		e.t.Fatalf("connecting to the external server: %v\n%s", err, e.log())
	}
	e.t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func (e *externalPG) stop() {
	e.t.Helper()
	if e.container != "" {
		if out, err := exec.Command("docker", "stop", e.container).CombinedOutput(); err != nil {
			e.t.Fatalf("docker stop: %v %s", err, out)
		}
		e.running = false
		return
	}
	if out, err := e.pg("pg_ctl", "-D", filepath.Join(e.dir, "data"), "-m", "immediate", "-w", "-t", "60", "stop"); err != nil {
		e.t.Fatalf("pg_ctl stop: %v\n%s", err, out)
	}
	e.running = false
}

func findFile(root, name string) string {
	var found string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && info.Name() == name && found == "" {
			found = p
		}
		return nil
	})
	return found
}

// liveRig is the cluster, the database of the source and the external server of an end-to-end run.
type liveRig struct {
	t      *testing.T
	c      *clustertest.Cluster
	leader *clustertest.Node
	ext    *externalPG
	conn   int64
}

func (r *liveRig) get(id int64) map[string]any {
	return r.leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d", id), nil)
}

func (r *liveRig) waitState(id int64, d time.Duration, want ...string) map[string]any {
	r.t.Helper()
	deadline := time.Now().Add(d)
	var last map[string]any
	for time.Now().Before(deadline) {
		last = r.get(id)
		for _, w := range want {
			if last["state"] == w {
				return last
			}
		}
		if s := fmt.Sprint(last["state"]); s == "failed" || s == "broken" || s == "abandoned" {
			break
		}
		time.Sleep(3 * time.Second)
	}
	r.t.Fatalf("the transfer %d is %v (%v), wanted %v\n%s\ntarget log:\n%s", id, last["state"], last["stateDetail"], want, r.leader.LogTail(80), r.ext.log())
	return nil
}

// groupConns opens a service connection to the instance of every server (each is the primary of its group in a cluster that has no replica).
func (r *liveRig) groupConns(db string) []*pgx.Conn {
	var out []*pgx.Conn
	for _, n := range r.c.Nodes {
		out = append(out, n.ServicePG(db))
	}
	return out
}

func (r *liveRig) countLeft(db string) (slots, pubs, roles int) {
	for _, g := range r.groupConns(db) {
		var a, b, c int
		if err := g.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM pg_replication_slots WHERE slot_name LIKE 'kingres_xfer_%' OR slot_name ~ '^pg_[0-9]+_sync_'),
			(SELECT count(*) FROM pg_publication WHERE pubname LIKE 'kingres_xfer_%'), (SELECT count(*) FROM pg_roles WHERE rolname LIKE 'kingres_xfer_%')`).Scan(&a, &b, &c); err != nil {
			r.t.Fatal(err)
		}
		slots, pubs, roles = slots+a, pubs+b, roles+c
	}
	return
}

// newLiveRig forms the cluster, makes the source database and the target, saves the connection and tests it.
// typed makes the tables use an enum and a domain, which a cluster of several groups does not make on every group: it is used with one server only.
func newLiveRig(t *testing.T, servers int, typed bool) *liveRig {
	t.Helper()
	t.Setenv("KINGRES_TEST_LIVE_ALLOW_LOOPBACK", "1")
	c := clustertest.FormTLS(t, servers, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "ltx", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	r := &liveRig{t: t, c: c, leader: c.Leader()}
	for _, n := range c.Nodes {
		n.Login(clustertest.AdminUser, clustertest.AdminPass)
	}
	q := func(sql string) {
		t.Helper()
		r.leader.Expect(200, "POST", "/query", map[string]any{"database": "ltx", "sql": sql})
	}
	task := func(method, path string, body any) {
		t.Helper()
		out := r.leader.Expect(202, method, path, body)
		if res := r.leader.WaitTaskDone(clustertest.TaskID(out), 4*time.Minute); res["state"] != "done" {
			t.Fatalf("%s %s: %v", method, path, res["error"])
		}
	}
	mood, code := "text", "text"
	if typed {
		// the router does not carry a type to the other groups: each group gets its own, made on the group alone
		for _, g := range r.groupConns("ltx") {
			for _, s := range []string{"SET kingres_shard.enable_routing = off", "create type public.mood as enum ('ok', 'sad')", "create domain public.code as text check (value <> '')"} {
				if _, err := g.Exec(context.Background(), s); err != nil {
					t.Fatalf("%s: %v", s, err)
				}
			}
		}
		mood, code = "public.mood", "public.code"
	}
	for _, s := range []string{
		"create table public.orders (id bigint primary key, tenant int not null, v text)",
		"create table public.refdata (id int primary key, v text)",
		"create table public.notes (id serial primary key, body text, m " + mood + ", c " + code + ")",
	} {
		q(s)
	}
	{
		task("PUT", "/databases/ltx/schemas/public/tables/refdata/distribution", map[string]any{"method": "reference"})
		task("PUT", "/databases/ltx/schemas/public/tables/notes/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
		task("PUT", "/databases/ltx/schemas/public/tables/orders/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
	}
	for _, s := range []string{
		"insert into public.orders select g, g % 5, 'v' || g from generate_series(1, 300) g",
		"insert into public.refdata values (1, 'a'), (2, 'b'), (3, 'c')",
		"insert into public.notes (body, m, c) select 'n' || g, 'ok', 'c' || g from generate_series(1, 40) g",
	} {
		q(s)
	}
	caFile := findFile(r.leader.DataDir, "ca.crt")
	if caFile == "" {
		t.Fatalf("the root certificate of the cluster is not under %s", r.leader.DataDir)
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	r.ext = startExternalPG(t, c.Root, ca, filepath.Join(filepath.Dir(caFile), "server.crt"), filepath.Join(filepath.Dir(caFile), "server.key"))
	admin := r.ext.admin("postgres")
	for _, s := range []string{"CREATE DATABASE landing", "CREATE ROLE pusher LOGIN SUPERUSER PASSWORD 'pusher-pass-1'"} {
		if _, err := admin.Exec(context.Background(), s); err != nil {
			t.Fatal(err)
		}
	}
	r.leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"liveTransfer": map[string]any{"enabled": true}})
	made := r.leader.Expect(201, "POST", "/transfer-connections", map[string]any{"name": "landing", "purpose": "target", "host": "127.0.0.1", "port": r.ext.port, "databaseName": "landing",
		"userName": "pusher", "sslmode": "verify-full", "password": "pusher-pass-1", "rootCertificate": string(r.ext.caPEM)})
	r.conn = int64(made["connectionId"].(float64))
	res := r.leader.Expect(200, "POST", fmt.Sprintf("/transfer-connections/%d/test", r.conn), nil)
	if res["code"] != "ok" {
		t.Fatalf("the test of the connection: %v\n%s", res, r.ext.log())
	}
	return r
}

func (r *liveRig) start() int64 {
	r.t.Helper()
	out := r.leader.Expect(201, "POST", "/live-transfers", map[string]any{"databaseName": "ltx", "mode": "push", "connectionId": r.conn, "acknowledge": []string{"trusted_target", "transfer_role_any_address"}})
	return int64(out["transferId"].(float64))
}

func (r *liveRig) targetCount(tgt *pgx.Conn, table string) int {
	var n int
	if err := tgt.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		r.t.Fatalf("%s on the target: %v", table, err)
	}
	return n
}

func (r *liveRig) waitTargetCount(tgt *pgx.Conn, table string, want int, d time.Duration) {
	r.t.Helper()
	deadline := time.Now().Add(d)
	n := -1
	for time.Now().Before(deadline) {
		var got int
		if err := tgt.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&got); err == nil {
			if n = got; n == want {
				return
			}
		}
		time.Sleep(2 * time.Second)
	}
	r.t.Fatalf("%s on the target has %d rows, wanted %d\n%s", table, n, want, r.ext.log())
}

// TestLiveTransferEndToEnd: start (with the preflight), the copy, the stream, the setting of the sequences, a rotation of the replication password and an abandon that
// removes the tables; nothing of the transfer is left on a group, and the target holds no table and no subscription of it.
func TestLiveTransferEndToEnd(t *testing.T) { liveEndToEnd(t, 3, false) }

// TestLiveTransferWithTypesEndToEnd is the same with an enum type and a domain in a table (made on every group alone, as the router does not carry a type): the types and the sequences
// are made on the target before the tables and removed with them.
func TestLiveTransferWithTypesEndToEnd(t *testing.T) { liveEndToEnd(t, 3, true) }

func liveEndToEnd(t *testing.T, servers int, typed bool) {
	r := newLiveRig(t, servers, typed)
	id := r.start()
	st := r.waitState(id, 6*time.Minute, "streaming")
	t.Logf("streaming: %v", st)
	tgt := r.ext.admin("landing")
	for tb, want := range map[string]int{"public.orders": 300, "public.refdata": 3, "public.notes": 40} {
		r.waitTargetCount(tgt, tb, want, time.Minute)
	}
	// changes after the copy reach the target through the router's writes
	for _, s := range []string{"insert into public.orders select g, 1, 'late' from generate_series(301, 340) g", "insert into public.notes (body, m, c) values ('later', 'ok', 'x')"} {
		r.leader.Expect(200, "POST", "/query", map[string]any{"database": "ltx", "sql": s})
	}
	r.waitTargetCount(tgt, "public.orders", 340, time.Minute)
	r.waitTargetCount(tgt, "public.notes", 41, time.Minute)
	// the sequences
	res := r.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/sequence-settings", id), nil)
	if res["ok"] != true {
		t.Fatalf("set-sequences: %v", res)
	}
	var last int64
	if err := tgt.QueryRow(context.Background(), "SELECT last_value FROM public.notes_id_seq").Scan(&last); err != nil || last < 1000 {
		t.Errorf("notes_id_seq on the target: %d %v", last, err)
	}
	// the rotation (the copy phase already rotated the password once: the role of a group is a new one after this)
	// the observer rotates the password once by itself soon after the copy: that one is waited for, so that the rotation by hand is a second one
	r.waitRoles(func(n string) bool { return strings.HasSuffix(n, "_r2") }, 3*time.Minute)
	before := r.roleNames()
	r.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/secret-rotations", id), nil)
	r.leader.Expect(200, "POST", "/query", map[string]any{"database": "ltx", "sql": "insert into public.orders select g, 2, 'after rotation' from generate_series(341, 350) g"})
	r.waitTargetCount(tgt, "public.orders", 350, time.Minute)
	after := r.roleNames()
	if len(after) == 0 || len(after) != len(before) {
		t.Errorf("roles of the groups: %v before the rotation, %v after", before, after)
	}
	for g, names := range after {
		if len(names) != 1 || (len(before[g]) == 1 && before[g][0] == names[0]) {
			t.Errorf("group %d: the role was %v and is %v: the rotation must leave exactly one new role", g, before[g], names)
		}
	}
	// the abandon removes the tables of the transfer on the target
	r.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/abandon", id), map[string]any{"removeTargetTables": true})
	r.waitState(id, 3*time.Minute, "abandoned")
	if s, p, ro := r.countLeft("ltx"); s+p+ro != 0 {
		t.Errorf("left on the groups: %d slots, %d publications, %d roles", s, p, ro)
	}
	var n int
	if err := tgt.QueryRow(context.Background(), "SELECT (SELECT count(*) FROM pg_subscription) + (SELECT count(*) FROM pg_class WHERE relnamespace = 'public'::regnamespace)").Scan(&n); err != nil || n != 0 {
		t.Errorf("left on the target: %d %v", n, err)
	}
	for _, tn := range []string{"mood", "code"} {
		if !typed {
			break
		}
		if err := tgt.QueryRow(context.Background(), "SELECT count(*) FROM pg_type WHERE typname = $1 AND typnamespace = 'public'::regnamespace", tn).Scan(&n); err != nil || n != 0 {
			t.Errorf("the type %s is left on the target: %d %v", tn, n, err)
		}
	}
	// the database can be pushed again: a second transfer, and then an abandon with the target gone
	id2 := r.start()
	r.waitState(id2, 6*time.Minute, "streaming")
	r.ext.stop()
	st2, out := r.leader.Do("POST", fmt.Sprintf("/live-transfers/%d/abandon", id2), map[string]any{}, nil)
	if st2 != 200 {
		t.Fatalf("abandon with the target down: %d %v", st2, out)
	}
	time.Sleep(20 * time.Second)
	if got := r.get(id2); got["state"] != "abandoning" {
		t.Errorf("an abandon that cannot reach the target must wait: %v %v", got["state"], got["stateDetail"])
	}
	r.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/abandon", id2), map[string]any{"targetGone": true})
	fin := r.waitState(id2, 3*time.Minute, "abandoned")
	detail := fmt.Sprint(fin["stateDetail"])
	if !strings.HasPrefix(detail, "target_gone") || !strings.Contains(detail, "public.orders") || (typed && !strings.Contains(detail, "public.mood")) {
		t.Errorf("the record must list what is left on the target: %q", detail)
	}
	if s, p, ro := r.countLeft("ltx"); s+p+ro != 0 {
		t.Errorf("left on the groups after targetGone: %d slots, %d publications, %d roles", s, p, ro)
	}
}

// roleNames lists the roles of the transfers on every group, by the position of the group.
func (r *liveRig) roleNames() map[int][]string {
	r.t.Helper()
	out := map[int][]string{}
	for i, g := range r.groupConns("ltx") {
		rows, err := g.Query(context.Background(), "SELECT rolname FROM pg_roles WHERE rolname LIKE 'kingres_xfer_%' ORDER BY 1")
		if err != nil {
			r.t.Fatal(err)
		}
		for rows.Next() {
			var n string
			_ = rows.Scan(&n)
			out[i] = append(out[i], n)
		}
		rows.Close()
	}
	return out
}

// waitRoles waits until every group has exactly one role of a transfer and ok holds for its name.
func (r *liveRig) waitRoles(ok func(string) bool, d time.Duration) {
	r.t.Helper()
	end := time.Now().Add(d)
	var last map[int][]string
	for time.Now().Before(end) {
		last = r.roleNames()
		good := len(last) == len(r.c.Nodes)
		for _, names := range last {
			good = good && len(names) == 1 && ok(names[0])
		}
		if good {
			return
		}
		time.Sleep(2 * time.Second)
	}
	r.t.Fatalf("the roles of the groups did not settle within %s: %v", d, last)
}
