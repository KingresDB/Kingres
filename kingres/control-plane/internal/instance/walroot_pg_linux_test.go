// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// The WAL below the root with the real programs of the major under test (P13, both majors): initdb --waldir and pg_basebackup --waldir make the directory
// themselves when it is absent (and accept an empty one), pg_wal of the data directory becomes a link into the instance directory below the root, the
// markers beside it are never copied or seen by the tools, a standby is rebuilt after its pg_wal below the root was emptied, and the removal takes the
// directory with it.
func TestTheWalBelowTheRootWithTheRealProgramsOfThisMajor(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	base, err := os.MkdirTemp(os.Getenv("KINGRES_TEST_ROOT"), "kgw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	root := filepath.Join(base, "walroot")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	const cluster, server = "c1", "s1"
	if err := os.WriteFile(filepath.Join(root, walcheck.RootMarker), []byte(walcheck.MarkerText(cluster, server)), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := instance.New(instance.Options{Root: filepath.Join(base, "inst"), BinDir: pgtest.BinDir(), WalRoot: root, SocketDir: filepath.Join(base, "s")})
	if err != nil {
		t.Fatal(err)
	}
	m.SetWalFsType(func(string) (string, error) { return "ext4", nil }) // the scratch area may be any file system
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	port := pgtest.FreePort(t)
	hba := []instance.HBARule{{Type: "host", Databases: []string{"all"}, Users: []string{"all"}, Address: "127.0.0.0/8", Method: "scram-sha-256"}}
	set := instance.ManagedSettings{Port: port, ListenAddresses: "127.0.0.1", MaxConnections: 50}.WithWal(root, cluster, server, "ext4")
	if err := m.Init(ctx, instance.Spec{ID: 1, SuperuserPassword: pgtest.Password, HBA: hba, Settings: set}); err != nil {
		t.Fatalf("init with the WAL below the root: %v", err)
	}
	t.Cleanup(func() {
		c, cn := context.WithTimeout(context.Background(), time.Minute)
		defer cn()
		_ = m.Stop(c, 1)
		_ = m.Stop(c, instance.StandbyDirID(1))
	})
	data, _ := m.DataDir(1)
	want := filepath.Join(root, "1", "pg_wal")
	if tgt, err := os.Readlink(filepath.Join(data, "pg_wal")); err != nil || tgt != want {
		t.Fatalf("pg_wal is %q (%v), want a link to %s", tgt, err, want)
	}
	if st, err := os.Stat(filepath.Join(root, "1")); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("the instance directory: %v %v", st, err)
	}
	// replication from the standby, over TCP with the service role
	hbaPath := filepath.Join(data, "pg_hba.conf")
	b, _ := os.ReadFile(hbaPath)
	if err := os.WriteFile(hbaPath, append(b, []byte("host replication kingresd 127.0.0.1/32 scram-sha-256\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(ctx, 1); err != nil {
		t.Fatalf("start of the instance with its WAL below the root: %v", err)
	}
	dsn := func(p int, db string) string {
		s, err := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(p)}, pgconninfo.Pair{Key: "user", Value: "kingresd"}, pgconninfo.Pair{Key: "password", Value: pgtest.Password}, pgconninfo.Pair{Key: "dbname", Value: db}, pgconninfo.Pair{Key: "sslmode", Value: "disable"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	conn, err := pgx.Connect(ctx, dsn(port, "postgres"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_ls_waldir()").Scan(&n); err != nil || n == 0 {
		t.Fatalf("pg_ls_waldir: %d %v", n, err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_create_physical_replication_slot('s1')"); err != nil {
		t.Fatal(err)
	}
	// a standby: its own directory and token below the root
	sid := instance.StandbyDirID(1)
	sport := pgtest.FreePort(t)
	conninfo := dsn(port, "postgres")
	ss := instance.ManagedSettings{Port: sport, ListenAddresses: "127.0.0.1", MaxConnections: 50,
		Extra: map[string]string{"hot_standby": "on", "primary_conninfo": conninfo, "primary_slot_name": "s1"}}.WithWal(root, cluster, server, "ext4")
	ss.WalToken = "taken-from-the-own-instance"
	spec := instance.StandbySpec{ID: sid, Settings: ss, Trust: instance.NodeTrust{}, Conninfo: conninfo, Slot: "s1"}
	if err := m.InitStandby(ctx, spec); err != nil {
		t.Fatalf("a standby with its WAL below the root: %v", err)
	}
	// The agent clears the mark of an unfinished copy when InitStandby has succeeded; an instance that carries it is not started (issue 120).
	if err := m.ClearCopyUnfinished(sid); err != nil {
		t.Fatal(err)
	}
	sdata, _ := m.DataDir(sid)
	swant := filepath.Join(root, fmt.Sprint(sid), "pg_wal")
	if tgt, err := os.Readlink(filepath.Join(sdata, "pg_wal")); err != nil || tgt != swant {
		t.Fatalf("the standby's pg_wal is %q (%v), want %s", tgt, err, swant)
	}
	if err := m.Start(ctx, sid); err != nil {
		t.Fatalf("start of the standby: %v", err)
	}
	sconn, err := pgx.Connect(ctx, dsn(sport, "postgres"))
	if err != nil {
		t.Fatal(err)
	}
	var inRecovery bool
	if err := sconn.QueryRow(ctx, "SELECT pg_is_in_recovery()").Scan(&inRecovery); err != nil || !inRecovery {
		t.Fatalf("the standby is not in recovery: %v %v", inRecovery, err)
	}
	if err := sconn.QueryRow(ctx, "SELECT count(*) FROM pg_ls_waldir()").Scan(&n); err != nil || n == 0 {
		t.Fatalf("the standby's pg_ls_waldir: %d %v", n, err)
	}
	_ = sconn.Close(ctx)
	// a rebuild: stopped, the pg_wal below the root is emptied, the base backup finds it empty
	if err := m.Stop(ctx, sid); err != nil {
		t.Fatal(err)
	}
	if err := m.RebaseStandby(ctx, sid, instance.StandbySpec{ID: sid, Settings: ss, Conninfo: conninfo, Slot: "s1"}); err != nil {
		t.Fatalf("the rebuild of a standby with its WAL below the root: %v", err)
	}
	if tgt, err := os.Readlink(filepath.Join(sdata, "pg_wal")); err != nil || tgt != swant {
		t.Fatalf("after the rebuild pg_wal is %q (%v)", tgt, err)
	}
	if err := m.Start(ctx, sid); err != nil {
		t.Fatalf("start of the rebuilt standby: %v", err)
	}
	// the removal takes the directory below the root; the root marker goes with the last instance
	if err := m.Remove(ctx, sid); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, fmt.Sprint(sid))); err == nil {
		t.Fatal("the WAL directory of the removed standby is still there")
	}
	_ = conn.Close(ctx)
	if err := m.Remove(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(root); len(ents) != 0 {
		t.Fatalf("below the root after the last removal: %v", ents)
	}
}
