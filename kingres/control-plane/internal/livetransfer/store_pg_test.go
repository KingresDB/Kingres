// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

func sysConn(t *testing.T) *pgx.Conn {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	return conn
}

func recordsOn(conn *pgx.Conn) livetransfer.Records {
	return livetransfer.Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if err := f(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}}
}

const insertTransfer = `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, name_hex, cluster_id, options, created_by, created_by_oid)
	VALUES ($1, $2, $3, '0123abcd', 'c1', '{}', 'alice', 16401) RETURNING transfer_id`

// failsWith runs a statement that must be refused by a constraint named in want.
func failsWith(t *testing.T, conn *pgx.Conn, want string, sql string, args ...any) {
	t.Helper()
	_, err := conn.Exec(context.Background(), sql, args...)
	if err == nil {
		t.Errorf("accepted: %s", sql)
		return
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("%s: error %q does not name %q", sql, err, want)
	}
}

// Migration 0053: the tables exist, the closed enums and the one-active-transfer-per-database index hold, the children go with their
// transfer, and the active count follows the states.
func TestMigrationAndActiveCount(t *testing.T) {
	conn := sysConn(t)
	ctx := context.Background()
	rs := recordsOn(conn)

	if n, err := rs.ActiveCount(ctx); err != nil || n != 0 {
		t.Fatalf("empty: %d %v", n, err)
	}
	var id int64
	if err := conn.QueryRow(ctx, insertTransfer, "out", "shop", livetransfer.StateStreaming).Scan(&id); err != nil {
		t.Fatal(err)
	}
	// One active transfer per database name (R12), whatever the direction.
	failsWith(t, conn, "live_transfer_one_active", insertTransfer, "in", "shop", livetransfer.StateDraft)
	// A transfer that is over does not count, so the name can be used again.
	var done int64
	if err := conn.QueryRow(ctx, insertTransfer, "in", "shop2", livetransfer.StateFinished).Scan(&done); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "UPDATE kingres_cp.live_transfer SET state = 'abandoned' WHERE transfer_id = $1", id); err != nil {
		t.Fatal(err)
	}
	if n, _ := rs.ActiveCount(ctx); n != 0 {
		t.Errorf("only ended transfers: %d active", n)
	}
	var again int64
	if err := conn.QueryRow(ctx, insertTransfer, "in", "shop", livetransfer.StatePaused).Scan(&again); err != nil {
		t.Fatalf("the name was not free after the end: %v", err)
	}
	if n, _ := rs.ActiveCount(ctx); n != 1 {
		t.Errorf("one paused transfer: %d active", n)
	}
	for _, s := range livetransfer.EndStates {
		if s == livetransfer.StatePaused || s == livetransfer.StateBroken {
			t.Errorf("%s must count as active: a broken or paused transfer still holds its objects", s)
		}
	}

	// The closed enums.
	failsWith(t, conn, "live_transfer_state_check", insertTransfer, "in", "x1", "running")
	failsWith(t, conn, "live_transfer_direction_check", insertTransfer, "sideways", "x2", "draft")
	failsWith(t, conn, "live_transfer_mode_only_out",
		`INSERT INTO kingres_cp.live_transfer (direction, database_name, state, mode, name_hex, cluster_id, options, created_by, created_by_oid)
		 VALUES ('in', 'x3', 'draft', 'push', '0123abcd', 'c1', '{}', 'a', 1)`)
	failsWith(t, conn, "name_hex_check", `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, name_hex, cluster_id, options, created_by, created_by_oid)
		 VALUES ('in', 'x4', 'draft', 'XYZ', 'c1', '{}', 'a', 1)`)

	// The children of a transfer go with it.
	mustExec(t, conn, `INSERT INTO kingres_cp.live_transfer_table (transfer_id, schema_name, table_name, kind, state) VALUES ($1, 'public', 't', 'local', 'pending')`, again)
	mustExec(t, conn, `INSERT INTO kingres_cp.live_transfer_object (transfer_id, side, kind, name, state) VALUES ($1, 'cluster', 'role', 'kingres_xfer_1', 'planned')`, again)
	mustExec(t, conn, `INSERT INTO kingres_cp.live_transfer_group (transfer_id, group_id, slot_name, publication, cut_lsn) VALUES ($1, 1, 's', 'p', '0/16B3748')`, again)
	mustExec(t, conn, `INSERT INTO kingres_cp.live_transfer_access (transfer_id, role_name, rules, revision) VALUES ($1, 'kingres_xfer_7', '[]', 1)`, again)
	failsWith(t, conn, "live_transfer_object_name", `INSERT INTO kingres_cp.live_transfer_object (transfer_id, side, kind, name, state) VALUES ($1, 'cluster', 'role', 'kingres_xfer_1', 'created')`, again)
	failsWith(t, conn, "live_transfer_object_kind_check", `INSERT INTO kingres_cp.live_transfer_object (transfer_id, side, kind, name, state) VALUES ($1, 'cluster', 'table_space', 'x', 'created')`, again)
	failsWith(t, conn, "role_name_check", `INSERT INTO kingres_cp.live_transfer_access (transfer_id, role_name, rules, revision) VALUES ($1, 'postgres', '[]', 1)`, id)
	mustExec(t, conn, `DELETE FROM kingres_cp.live_transfer WHERE transfer_id = $1`, again)
	for _, tbl := range []string{"live_transfer_table", "live_transfer_object", "live_transfer_group", "live_transfer_access"} {
		var n int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM kingres_cp."+tbl+" WHERE transfer_id = $1", again).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s kept %d rows of a deleted transfer (%v)", tbl, n, err)
		}
	}

	// The revision counter has exactly one row and cannot get a second.
	var rev int64
	if err := conn.QueryRow(ctx, "SELECT revision FROM kingres_cp.live_transfer_access_revision").Scan(&rev); err != nil || rev != 0 {
		t.Errorf("revision row: %d %v", rev, err)
	}
	failsWith(t, conn, "live_transfer_access_revision_pkey", "INSERT INTO kingres_cp.live_transfer_access_revision DEFAULT VALUES")

	// A connection: closed enums, a name that is not a plain word, and no `require` (every connection carries a password).
	const insConn = `INSERT INTO kingres_cp.transfer_connection (name, purpose, host, port, database_name, user_name, sslmode, created_by, created_by_oid)
		VALUES ($1, $2, 'db.example.org', $3, 'app', 'u', $4, 'alice', 16401)`
	mustExec(t, conn, insConn, "src-1", "source", 5432, "verify-full")
	failsWith(t, conn, "transfer_connection_name_key", insConn, "src-1", "target", 5432, "verify-ca")
	failsWith(t, conn, "transfer_connection_name_check", insConn, "Has Space", "target", 5432, "verify-ca")
	failsWith(t, conn, "transfer_connection_sslmode_check", insConn, "c3", "target", 5432, "require")
	failsWith(t, conn, "transfer_connection_purpose_check", insConn, "c4", "both", 5432, "verify-ca")
	failsWith(t, conn, "transfer_connection_port_check", insConn, "c5", "target", 70000, "verify-ca")
	// A connection that a transfer uses cannot be deleted under it.
	mustExec(t, conn, `UPDATE kingres_cp.live_transfer SET connection_id = (SELECT connection_id FROM kingres_cp.transfer_connection WHERE name = 'src-1') WHERE transfer_id = $1`, id)
	failsWith(t, conn, "live_transfer_connection_id_fkey", `DELETE FROM kingres_cp.transfer_connection WHERE name = 'src-1'`)
}

// A push has its target: a push with no connection is refused unless the transfer is over.
func TestAPushNeedsItsConnection(t *testing.T) {
	conn := sysConn(t)
	const ins = `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, mode, name_hex, cluster_id, options, created_by, created_by_oid)
		VALUES ('out', $1, $2, 'push', '0123abcd', 'c1', '{}', 'a', 1)`
	failsWith(t, conn, "live_transfer_push_has_connection", ins, "shop", "draft")
	mustExec(t, conn, ins, "shop", "finished")
}

// Switching off and creating a transfer are one decision under one lock: an off that starts while a creation is in flight waits for it and
// then finds the transfer.
func TestSwitchOffWaitsForACreationInFlight(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	a, b := in.Connect(t, "kingres_system"), in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, a); err != nil {
		t.Fatal(err)
	}
	// The creator holds the lock, inserts an active transfer and has not committed yet.
	txA, err := a.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := livetransfer.LockSwitch(ctx, txA); err != nil {
		t.Fatal(err)
	}
	if _, err := txA.Exec(ctx, insertTransfer, "out", "shop", livetransfer.StateDraft); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		txB, err := b.Begin(ctx)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = txB.Rollback(ctx) }()
		done <- livetransfer.GuardSwitchOff(ctx, txB)
	}()
	select {
	case err := <-done:
		t.Fatalf("the switch-off did not wait for the creation: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	if err := txA.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.TransferInProgress {
			t.Errorf("after the commit the transfer must be seen: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the switch-off never went on")
	}
	// With nothing active it goes through.
	if _, err := a.Exec(ctx, "UPDATE kingres_cp.live_transfer SET state = 'abandoned'"); err != nil {
		t.Fatal(err)
	}
	tx, _ := b.Begin(ctx)
	defer func() { _ = tx.Rollback(ctx) }()
	if err := livetransfer.GuardSwitchOff(ctx, tx); err != nil {
		t.Errorf("%v", err)
	}
}

func mustExec(t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// TestSlotsPerNodeCountsActiveSourceSlots reads the slots that active transfers recorded on their source groups, per instance; a slot of an ended
// transfer, a slot on the target and an object that is not a slot are not counted. Written for the cluster run (a PostgreSQL instance); not run on the host.
func TestSlotsPerNodeCountsActiveSourceSlots(t *testing.T) {
	conn := sysConn(t)
	ctx := context.Background()
	var active, ended int64
	if err := conn.QueryRow(ctx, insertTransfer, "out", "shop", "streaming").Scan(&active); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, insertTransfer, "out", "old", "finished").Scan(&ended); err != nil {
		t.Fatal(err)
	}
	add := func(id int64, side, kind, name string, node any) {
		t.Helper()
		if _, err := conn.Exec(ctx, `INSERT INTO kingres_cp.live_transfer_object (transfer_id, side, kind, name, node_id) VALUES ($1, $2, $3, $4, $5)`, id, side, kind, name, node); err != nil {
			t.Fatal(err)
		}
	}
	add(active, "source", "slot", "main1", 3)
	add(active, "source", "slot", "sync1", 3)
	add(active, "source", "slot", "main2", 4)
	add(active, "source", "publication", "pub", 3)
	add(active, "target", "slot", "elsewhere", 3)
	add(ended, "source", "slot", "gone", 3)
	got, err := recordsOn(conn).SlotsPerNode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[3] != 2 || got[4] != 1 {
		t.Errorf("slots per node %v, want map[3:2 4:1]", got)
	}
}
