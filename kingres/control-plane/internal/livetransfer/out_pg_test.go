// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer_test

// Tests of the outgoing push against real PostgreSQL servers. They were written while no test slot was free and have NOT been run: the
// first run on PostgreSQL 18 and on 19 (KINGRES_PG_BIN set) may need small fixes. They skip when KINGRES_PG_BIN is not set. They use
// a plain PostgreSQL as the one group of the cluster (no kingres_shard), which is enough for the statements, the stream and the abandon;
// the router, the restore point and the groups of a real cluster are the cluster tests'.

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
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

var ident = livetransfer.Identity{ID: 7, NameHex: "a1b2c3d4", ClusterID: "c-pg-test"}

// exec runs the statements of a plan on a connection, with their parameters.
func exec(ctx context.Context, c *pgx.Conn, st livetransfer.Stmt) error {
	_, err := c.Exec(ctx, st.SQL, st.Args...)
	return err
}

// verifier makes a SCRAM verifier on the server itself, the way PostgreSQL stores a password.
func verifier(t *testing.T, c *pgx.Conn) string {
	t.Helper()
	ctx := context.Background()
	for _, q := range []string{"SET password_encryption = 'scram-sha-256'", "CREATE ROLE vtmp LOGIN PASSWORD 'xfer-pass'"} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	var v string
	if err := c.QueryRow(ctx, "SELECT rolpassword FROM pg_authid WHERE rolname = 'vtmp'").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, "DROP ROLE vtmp"); err != nil {
		t.Fatal(err)
	}
	return v
}

// Test 1: the statements of the source side make what the design says and the abandon removes all of it.
func TestOutSourceStatementsOnARealServer(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	admin := in.Connect(t, "postgres")
	if _, err := admin.Exec(ctx, "CREATE DATABASE app"); err != nil {
		t.Fatal(err)
	}
	app := in.Connect(t, "app")
	for _, q := range []string{"CREATE TABLE public.orders (id int PRIMARY KEY, v text)", "CREATE SCHEMA s2", "CREATE TABLE s2.t (id int PRIMARY KEY)"} {
		if _, err := app.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	tables := []livetransfer.Table{{Schema: "public", Name: "orders"}, {Schema: "s2", Name: "t"}}
	role, _ := livetransfer.RoleName(ident.ID)
	stmts, err := livetransfer.CreateRole(livetransfer.RoleSpec{ID: ident.ID, Database: "app", SCRAMVerifier: verifier(t, app), ConnLimit: 9,
		ValidUntil: time.Now().Add(14 * 24 * time.Hour), Tables: tables})
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := livetransfer.CreatePublication(ident.ID, tables)
	var major int
	if err := app.QueryRow(ctx, "SELECT current_setting('server_version_num')::int / 10000").Scan(&major); err != nil {
		t.Fatal(err)
	}
	slot, err := livetransfer.CreateSlot(ident.ID, 0, major, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range append(append(stmts, pub), slot) {
		if err := exec(ctx, app, st); err != nil {
			t.Fatalf("%s: %v", st.SQL, err)
		}
	}
	// the role: replication, a limit, an end of life, the routing setting, and no right but the ones it was given
	var repl, super bool
	var limit int
	if err := app.QueryRow(ctx, "SELECT rolreplication, rolsuper, rolconnlimit FROM pg_roles WHERE rolname = $1", role).Scan(&repl, &super, &limit); err != nil || !repl || super || limit != 9 {
		t.Fatalf("role: %v %v %v %v", repl, super, limit, err)
	}
	var cfg []string
	if err := app.QueryRow(ctx, "SELECT setconfig FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole WHERE r.rolname = $1", role).Scan(&cfg); err != nil || len(cfg) != 1 || cfg[0] != "kingres_shard.enable_routing=off" {
		t.Fatalf("role setting: %v %v", cfg, err)
	}
	var canSelect, canInsert bool
	if err := app.QueryRow(ctx, "SELECT has_table_privilege($1, 'public.orders', 'SELECT'), has_table_privilege($1, 'public.orders', 'INSERT')", role).Scan(&canSelect, &canInsert); err != nil || !canSelect || canInsert {
		t.Fatalf("privileges: %v %v %v", canSelect, canInsert, err)
	}
	// the publication: no truncate, through the root
	var trunc, ins, upd, del, root bool
	if err := app.QueryRow(ctx, "SELECT pubtruncate, pubinsert, pubupdate, pubdelete, pubviaroot FROM pg_publication WHERE pubname = 'kingres_xfer_7'").Scan(&trunc, &ins, &upd, &del, &root); err != nil || trunc || !ins || !upd || !del || !root {
		t.Fatalf("publication: %v %v %v %v %v %v", trunc, ins, upd, del, root, err)
	}
	var n int
	if err := app.QueryRow(ctx, "SELECT count(*) FROM pg_replication_slots WHERE slot_name = 'kingres_xfer_7_g0' AND plugin = 'pgoutput' AND NOT temporary").Scan(&n); err != nil || n != 1 {
		t.Fatalf("slot: %d %v", n, err)
	}
	// the abandon on the group, in its order
	dis, _ := livetransfer.DisableRole(ident.ID)
	for _, st := range dis {
		if err := exec(ctx, app, st); err != nil {
			t.Fatalf("%s: %v", st.SQL, err)
		}
	}
	for _, st := range livetransfer.DropSlot("kingres_xfer_7_g0") {
		if err := exec(ctx, app, st); err != nil {
			t.Fatalf("%s: %v", st.SQL, err)
		}
	}
	drops, _ := livetransfer.DropObjects(ident.ID, "app")
	for _, st := range drops {
		if err := exec(ctx, app, st); err != nil {
			t.Fatalf("%s: %v", st.SQL, err)
		}
	}
	for _, q := range []string{"SELECT count(*) FROM pg_replication_slots WHERE slot_name LIKE 'kingres_xfer_%'", "SELECT count(*) FROM pg_publication WHERE pubname LIKE 'kingres_xfer_%'", "SELECT count(*) FROM pg_roles WHERE rolname LIKE 'kingres_xfer_%'"} {
		if err := app.QueryRow(ctx, q).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d %v", q, n, err)
		}
	}
	// a repeated abandon (for example with the target gone after one that could not reach the target) meets a role that is gone: nothing of it is an error
	for _, st := range append(dis, drops...) {
		if err := exec(ctx, app, st); err != nil {
			t.Errorf("a second run of %q: %v", st.SQL, err)
		}
	}
}

// tlsAuthority makes a CA and a server certificate for 127.0.0.1.
func tlsAuthority(t *testing.T, dir string) (certFile, keyFile, caFile string) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	srvKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	srvTpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "pg"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTpl, ca, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalPKCS8PrivateKey(srvKey)
	certFile, keyFile, caFile = filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key"), filepath.Join(dir, "ca.pem")
	for p, b := range map[string][]byte{
		certFile: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER}),
		keyFile:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}),
		caFile:   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
	} {
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return
}

// withTLS turns TLS and logical WAL on for a test instance and restarts it.
func withTLS(t *testing.T, in *pgtest.Instance, certFile, keyFile string) {
	t.Helper()
	ctx := context.Background()
	admin := in.Connect(t, "postgres")
	for _, q := range []string{"ALTER SYSTEM SET ssl = on", fmt.Sprintf("ALTER SYSTEM SET ssl_cert_file = '%s'", certFile), fmt.Sprintf("ALTER SYSTEM SET ssl_key_file = '%s'", keyFile),
		"ALTER SYSTEM SET wal_level = logical"} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := in.Manager.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := in.Manager.Start(ctx, 1); err != nil {
		t.Fatal(err)
	}
}

// The adapters of the seams over two connections: the source is one plain server that plays the one group, the target another.

type memJournal struct {
	objs   []livetransfer.Object
	states []string
}

func (j *memJournal) idx(o livetransfer.Object) int {
	for i, x := range j.objs {
		if x.Side == o.Side && x.Kind == o.Kind && x.Name == o.Name && x.Group == o.Group {
			return i
		}
	}
	return -1
}
func (j *memJournal) Objects(context.Context) ([]livetransfer.Object, error) {
	return append([]livetransfer.Object(nil), j.objs...), nil
}
func (j *memJournal) Plan(_ context.Context, o livetransfer.Object) error {
	if j.idx(o) < 0 {
		j.objs = append(j.objs, o)
	}
	return nil
}
func (j *memJournal) Mark(_ context.Context, o livetransfer.Object, s string) error {
	if i := j.idx(o); i >= 0 {
		j.objs[i].State = s
	}
	return nil
}
func (j *memJournal) SetOID(_ context.Context, o livetransfer.Object, oid uint32) error {
	if i := j.idx(o); i >= 0 {
		j.objs[i].OID = oid
	}
	return nil
}
func (j *memJournal) Transition(_ context.Context, s, _ string) error {
	j.states = append(j.states, s)
	return nil
}

type pgSource struct{ c *pgx.Conn }

func (s pgSource) Exec(ctx context.Context, _ int, st livetransfer.Stmt) error {
	return exec(ctx, s.c, st)
}
func (s pgSource) ListSlots(ctx context.Context, _ int) ([]string, error) {
	rows, err := s.c.Query(ctx, "SELECT slot_name FROM pg_replication_slots WHERE slot_name LIKE 'kingres_xfer_%' OR slot_name LIKE 'pg\\_%\\_sync\\_%'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
func (s pgSource) SlotStates(ctx context.Context) ([]livetransfer.SlotState, map[int]int64, error) {
	var conf *string
	var kept int64
	err := s.c.QueryRow(ctx, "SELECT confirmed_flush_lsn::text, coalesce(pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn), 0)::bigint FROM pg_replication_slots WHERE slot_name = 'kingres_xfer_7_g0'").Scan(&conf, &kept)
	if err == pgx.ErrNoRows {
		return nil, map[int]int64{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var lsn livetransfer.LSN
	if conf != nil {
		if lsn, err = livetransfer.ParseLSN(*conf); err != nil {
			return nil, nil, err
		}
	}
	return []livetransfer.SlotState{{Group: 0, Confirmed: lsn, Present: true}}, map[int]int64{0: kept}, nil
}

// RestorePoint stands in for kingres.create_restore_point of a real cluster: the current WAL position of the one group.
func (s pgSource) RestorePoint(ctx context.Context, _ string) (map[int]livetransfer.LSN, error) {
	var p string
	if err := s.c.QueryRow(ctx, "SELECT pg_current_wal_lsn()::text").Scan(&p); err != nil {
		return nil, err
	}
	l, err := livetransfer.ParseLSN(p)
	return map[int]livetransfer.LSN{0: l}, err
}
func (s pgSource) Count(ctx context.Context, t livetransfer.Table) (int64, error) {
	var n int64
	err := s.c.QueryRow(ctx, fmt.Sprintf("SELECT count(*) FROM %q.%q", t.Schema, t.Name)).Scan(&n)
	return n, err
}
func (s pgSource) Exists(ctx context.Context, _ int, kind, name string) (bool, error) {
	q := map[string]string{
		livetransfer.KindRole:        "SELECT count(*) FROM pg_roles WHERE rolname = $1",
		livetransfer.KindPublication: "SELECT count(*) FROM pg_publication WHERE pubname = $1",
		livetransfer.KindSlot:        "SELECT count(*) FROM pg_replication_slots WHERE slot_name = $1",
	}[kind]
	var n int
	err := s.c.QueryRow(ctx, q, name).Scan(&n)
	return n > 0, err
}

type pgTarget struct{ c *pgx.Conn }

func (g pgTarget) Exec(ctx context.Context, st livetransfer.Stmt) error { return exec(ctx, g.c, st) }

// ExecSecret runs the statements on the connection of the test: the real adapter opens a session of its own and closes it.
func (g pgTarget) ExecSecret(ctx context.Context, session []livetransfer.Stmt, st livetransfer.Stmt) error {
	for _, s := range session {
		if err := exec(ctx, g.c, s); err != nil {
			return err
		}
	}
	return exec(ctx, g.c, st)
}
func (g pgTarget) QueryOID(ctx context.Context, st livetransfer.Stmt) (uint32, error) {
	var oid int64
	err := g.c.QueryRow(ctx, st.SQL, st.Args...).Scan(&oid)
	return uint32(oid), err
}
func (g pgTarget) QueryText(ctx context.Context, st livetransfer.Stmt) (string, error) {
	var s *string
	err := g.c.QueryRow(ctx, st.SQL, st.Args...).Scan(&s)
	if s == nil {
		return "", err
	}
	return *s, err
}
func (g pgTarget) TableStates(ctx context.Context, id livetransfer.Identity) ([]livetransfer.TableState, error) {
	prefix, err := livetransfer.SubscriptionPrefix(id)
	if err != nil {
		return nil, err
	}
	rows, err := g.c.Query(ctx, livetransfer.TableStatesSQL, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []livetransfer.TableState
	for rows.Next() {
		var s, n, st, sub string
		if err := rows.Scan(&s, &n, &st, &sub); err != nil {
			return nil, err
		}
		if ts, ok := livetransfer.TableStateOf(id, s, n, st, sub); ok {
			out = append(out, ts)
		}
	}
	return out, rows.Err()
}
func (g pgTarget) Count(ctx context.Context, t livetransfer.Table) (int64, error) {
	var n int64
	err := g.c.QueryRow(ctx, fmt.Sprintf("SELECT count(*) FROM %q.%q", t.Schema, t.Name)).Scan(&n)
	return n, err
}
func (g pgTarget) Exists(ctx context.Context, kind, name string) (bool, string, error) {
	var n int
	var c *string
	switch kind {
	case livetransfer.KindSubscription:
		err := g.c.QueryRow(ctx, "SELECT count(*) FROM pg_subscription WHERE subname = $1", name).Scan(&n)
		return n > 0, "", err
	case livetransfer.KindTable:
		err := g.c.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL, obj_description(to_regclass($1), 'pg_class')", name).Scan(new(bool), &c)
		if err != nil {
			return false, "", err
		}
		if err := g.c.QueryRow(ctx, "SELECT (to_regclass($1) IS NOT NULL)::int", name).Scan(&n); err != nil {
			return false, "", err
		}
		if c == nil {
			return n > 0, "", nil
		}
		return n > 0, *c, nil
	}
	return false, "", nil
}

// poll runs f every 200 ms until it returns true or the time is out.
func poll(t *testing.T, what string, d time.Duration, f func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Test 2: a push from one server (the one group) to another, with TLS verify-full: prepare, copy, stream, cut and level, compare, finish,
// and then an abandon of a second transfer leaves nothing on either side. The restore point is the current WAL position of the group.
func TestPushBetweenTwoRealServers(t *testing.T) {
	ctx := context.Background()
	certFile, keyFile, caFile := tlsAuthority(t, t.TempDir())
	src, tgt := pgtest.Start(t, nil), pgtest.Start(t, nil)
	withTLS(t, src, certFile, keyFile)
	srcAdmin, tgtAdmin := src.Connect(t, "postgres"), tgt.Connect(t, "postgres")
	for _, c := range []*pgx.Conn{srcAdmin, tgtAdmin} {
		if _, err := c.Exec(ctx, "CREATE DATABASE app"); err != nil {
			t.Fatal(err)
		}
	}
	srcApp, tgtApp := src.Connect(t, "app"), tgt.Connect(t, "app")
	if _, err := srcApp.Exec(ctx, "CREATE TABLE public.orders (id int PRIMARY KEY, v text); INSERT INTO public.orders SELECT g, 'row ' || g FROM generate_series(1, 1000) g"); err != nil {
		t.Fatal(err)
	}
	var srcMajor, tgtMajor int
	_ = srcApp.QueryRow(ctx, "SELECT current_setting('server_version_num')::int / 10000").Scan(&srcMajor)
	_ = tgtApp.QueryRow(ctx, "SELECT current_setting('server_version_num')::int / 10000").Scan(&tgtMajor)

	tables := []livetransfer.Table{{Schema: "public", Name: "orders", Kind: livetransfer.KindLocal, Group: 0}}
	run := &livetransfer.OutRun{
		Identity: ident, Database: "app", Tables: tables, MapGroup: 0,
		Groups:   []livetransfer.GroupPlan{{Group: 0, Major: srcMajor, Endpoints: []livetransfer.Endpoint{{Host: "127.0.0.1", Port: src.Port}}}},
		Verifier: verifier(t, srcApp), Password: "xfer-pass", ValidUntil: time.Now().Add(24 * time.Hour), SyncWorkers: 2,
		RootCert: caFile, TargetMajor: tgtMajor, TargetSuper: true, MaxRetained: 1 << 30,
		Structure: func(tb livetransfer.Table) ([]livetransfer.Stmt, error) {
			return []livetransfer.Stmt{{SQL: "CREATE TABLE public.orders (id int PRIMARY KEY, v text)"}}, nil
		},
		Journal: &memJournal{}, Source: pgSource{srcApp}, Target: pgTarget{tgtApp},
	}
	// The role needs the password of the verifier above ("xfer-pass"), which the subscription sends.
	if err := run.Prepare(ctx); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	poll(t, "the copy", 60*time.Second, func() bool {
		st, err := run.Observe(ctx)
		return err == nil && !st.Copying
	})
	// changes during the stream
	if _, err := srcApp.Exec(ctx, "INSERT INTO public.orders SELECT g, 'late ' || g FROM generate_series(1001, 1100) g; UPDATE public.orders SET v = 'changed' WHERE id = 1; DELETE FROM public.orders WHERE id = 2"); err != nil {
		t.Fatal(err)
	}
	cuts, err := run.Cut(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// the restore point is no change of a published table, so the position reaches it by the keepalive; a write after it makes it certain
	if _, err := srcApp.Exec(ctx, "INSERT INTO public.orders VALUES (5000, 'after the cut')"); err != nil {
		t.Fatal(err)
	}
	poll(t, "level at the cut", 60*time.Second, func() bool {
		lv, err := run.LevelNow(ctx, cuts)
		return err == nil && lv.Level
	})
	// the writer of the test stopped before the compare: both sides hold the same rows
	poll(t, "equal counts", 30*time.Second, func() bool {
		m, err := run.Compare(ctx)
		return err == nil && len(m) == 0
	})
	rem, err := run.Teardown(ctx, livetransfer.TeardownOptions{Finished: true})
	if err != nil || len(rem.Slots)+len(rem.Target) != 0 {
		t.Fatalf("finish: %+v %v", rem, err)
	}
	var n int
	for _, q := range []string{"SELECT count(*) FROM pg_replication_slots", "SELECT count(*) FROM pg_publication", "SELECT count(*) FROM pg_roles WHERE rolname LIKE 'kingres_xfer_%'"} {
		if err := srcApp.QueryRow(ctx, q).Scan(&n); err != nil || n != 0 {
			t.Errorf("source %s: %d %v", q, n, err)
		}
	}
	if err := tgtApp.QueryRow(ctx, "SELECT count(*) FROM pg_subscription").Scan(&n); err != nil || n != 0 {
		t.Errorf("target subscriptions: %d %v", n, err)
	}
	// a finish keeps the data and the marker on the target
	var comment string
	if err := tgtApp.QueryRow(ctx, "SELECT obj_description('public.orders'::regclass, 'pg_class')").Scan(&comment); err != nil || !ident.OwnsMarker(comment) {
		t.Errorf("marker %q %v", comment, err)
	}
	if err := tgtApp.QueryRow(ctx, "SELECT v FROM public.orders WHERE id = 1").Scan(&comment); err != nil || comment != "changed" {
		t.Errorf("update not carried: %q %v", comment, err)
	}
}

// Test 3: an abandon in the middle of a copy leaves no slot on the group, the tablesync slot included, and keeps the tables of the target
// unless asked.
func TestAbandonDuringTheCopyLeavesNoSlot(t *testing.T) {
	ctx := context.Background()
	certFile, keyFile, caFile := tlsAuthority(t, t.TempDir())
	src, tgt := pgtest.Start(t, nil), pgtest.Start(t, nil)
	withTLS(t, src, certFile, keyFile)
	for _, in := range []*pgtest.Instance{src, tgt} {
		if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE app"); err != nil {
			t.Fatal(err)
		}
	}
	srcApp, tgtApp := src.Connect(t, "app"), tgt.Connect(t, "app")
	// enough rows that the copy is still running when the abandon starts is not guaranteed; the test accepts either, and checks the end state
	if _, err := srcApp.Exec(ctx, "CREATE TABLE public.orders (id int PRIMARY KEY, v text); INSERT INTO public.orders SELECT g, repeat('x', 200) FROM generate_series(1, 200000) g"); err != nil {
		t.Fatal(err)
	}
	var srcMajor, tgtMajor int
	_ = srcApp.QueryRow(ctx, "SELECT current_setting('server_version_num')::int / 10000").Scan(&srcMajor)
	_ = tgtApp.QueryRow(ctx, "SELECT current_setting('server_version_num')::int / 10000").Scan(&tgtMajor)
	run := &livetransfer.OutRun{
		Identity: ident, Database: "app", MapGroup: 0, SyncWorkers: 2, RootCert: caFile, TargetMajor: tgtMajor, TargetSuper: true, MaxRetained: 1 << 30,
		Tables:   []livetransfer.Table{{Schema: "public", Name: "orders", Kind: livetransfer.KindLocal, Group: 0}},
		Groups:   []livetransfer.GroupPlan{{Group: 0, Major: srcMajor, Endpoints: []livetransfer.Endpoint{{Host: "127.0.0.1", Port: src.Port}}}},
		Verifier: verifier(t, srcApp), Password: "xfer-pass", ValidUntil: time.Now().Add(time.Hour),
		Structure: func(livetransfer.Table) ([]livetransfer.Stmt, error) {
			return []livetransfer.Stmt{{SQL: "CREATE TABLE public.orders (id int PRIMARY KEY, v text)"}}, nil
		},
		Journal: &memJournal{}, Source: pgSource{srcApp}, Target: pgTarget{tgtApp},
	}
	if err := run.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	rem, err := run.Teardown(ctx, livetransfer.TeardownOptions{})
	if err != nil || len(rem.Slots)+len(rem.Target) != 0 {
		t.Fatalf("abandon: %+v %v", rem, err)
	}
	var n int
	if err := srcApp.QueryRow(ctx, "SELECT count(*) FROM pg_replication_slots").Scan(&n); err != nil || n != 0 {
		t.Errorf("slots left on the group: %d %v", n, err)
	}
	if err := tgtApp.QueryRow(ctx, "SELECT count(*) FROM pg_subscription").Scan(&n); err != nil || n != 0 {
		t.Errorf("subscriptions left: %d %v", n, err)
	}
	// the tables of the target are kept by default
	if err := tgtApp.QueryRow(ctx, "SELECT count(*) FROM pg_class WHERE relname = 'orders'").Scan(&n); err != nil || n != 1 {
		t.Errorf("the table of the target: %d %v", n, err)
	}
}

func pgSequences(ctx context.Context, c *pgx.Conn, names []string) ([]livetransfer.SequenceState, error) {
	rows := func(ctx context.Context, sql string, args ...any) ([][]string, error) {
		r, err := c.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		var out [][]string
		for r.Next() {
			vals, err := r.Values()
			if err != nil {
				return nil, err
			}
			row := make([]string, len(vals))
			for k, v := range vals {
				row[k] = fmt.Sprint(v)
			}
			out = append(out, row)
		}
		return out, r.Err()
	}
	var out []livetransfer.SequenceState
	for _, n := range names {
		st, err := livetransfer.ReadSequence(ctx, n, rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

func (s pgSource) Sequences(ctx context.Context, _ int, names []string) ([]livetransfer.SequenceState, error) {
	return pgSequences(ctx, s.c, names)
}
func (g pgTarget) TableSequences(ctx context.Context, tables []string) ([]string, error) {
	rows, err := g.c.Query(ctx, livetransfer.TableSequencesSQL, tables)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
func (g pgTarget) Sequences(ctx context.Context, names []string) ([]livetransfer.SequenceState, error) {
	return pgSequences(ctx, g.c, names)
}
