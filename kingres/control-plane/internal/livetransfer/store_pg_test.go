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
		if _, err := conn.Exec(ctx, `INSERT INTO kingres_cp.live_transfer_object (transfer_id, side, kind, name, node_id, state) VALUES ($1, $2, $3, $4, $5, 'created')`, id, side, kind, name, node); err != nil {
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

// TestKeeperRecordsReadAndBreak runs the SQL of the keeper's record side against the migration: the transfers that are active and the ended ones that left
// an object, the objects with the group of a slot read from its name, the connections, and the break (only of an active transfer, with the code kept).
// Written for the cluster run (a PostgreSQL instance); not run on the host.
func TestKeeperRecordsReadAndBreak(t *testing.T) {
	conn := sysConn(t)
	ctx := context.Background()
	k := livetransfer.KeeperRecords{Records: recordsOn(conn)}
	var active, endedClean, endedLeft int64
	for _, c := range []struct {
		dst   *int64
		db    string
		state string
	}{{&active, "a", "streaming"}, {&endedClean, "b", "finished"}, {&endedLeft, "c", "failed"}} {
		if err := conn.QueryRow(ctx, insertTransfer, "out", c.db, c.state).Scan(c.dst); err != nil {
			t.Fatal(err)
		}
	}
	slot, _ := livetransfer.SlotName(active, 3)
	for _, o := range []struct {
		id         int64
		kind, name string
		node       any
		oid        any
		state      string
	}{{active, "slot", slot, 3, nil, "created"}, {active, "subscription", "sub", nil, int64(16500), "created"}, {endedLeft, "publication", "pub", nil, nil, "left"}, {endedClean, "table", "public.t", nil, nil, "dropped"}} {
		side := "source"
		if o.kind != "slot" {
			side = "target"
		}
		if _, err := conn.Exec(ctx, `INSERT INTO kingres_cp.live_transfer_object (transfer_id, side, kind, name, group_id, remote_oid, state) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			o.id, side, o.kind, o.name, o.node, o.oid, o.state); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := k.Transfers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != active || rows[1].ID != endedLeft || rows[1].Left != 1 || rows[0].Ended() || !rows[1].Ended() {
		t.Errorf("transfers %+v", rows)
	}
	objs, err := k.Objects(ctx, active)
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 2 || objs[0].Group != 3 || objs[1].OID != 16500 {
		t.Errorf("objects %+v", objs)
	}
	if err := k.Break(ctx, active, livetransfer.CodeRetentionCap); err != nil {
		t.Fatal(err)
	}
	if err := k.Break(ctx, endedLeft, livetransfer.CodeRetentionCap); err != nil {
		t.Fatal(err)
	}
	var st, detail string
	if err := conn.QueryRow(ctx, `SELECT state, state_detail FROM kingres_cp.live_transfer WHERE transfer_id = $1`, active).Scan(&st, &detail); err != nil || st != "broken" || detail != livetransfer.CodeRetentionCap {
		t.Errorf("active: %s %s %v", st, detail, err)
	}
	if err := conn.QueryRow(ctx, `SELECT state FROM kingres_cp.live_transfer WHERE transfer_id = $1`, endedLeft).Scan(&st); err != nil || st != "failed" {
		t.Errorf("an ended transfer must stay as it is: %s %v", st, err)
	}
	if _, err := k.Connections(ctx); err != nil {
		t.Fatal(err)
	}
	set, err := k.Settings(ctx)
	if err != nil || set.MaxRetainedWalBytes != livetransfer.Defaults().MaxRetainedWalBytes {
		t.Errorf("settings %+v %v", set, err)
	}
}

// TestReadSlotsReadsAPhysicalSlot runs the SQL of the slot reader against a real server: a slot that was just made and has no walsender is listed as
// inactive, not logical, and holds a retained distance that is never negative. Written for the cluster run (a PostgreSQL instance); not run on the host.
func TestReadSlotsReadsAPhysicalSlot(t *testing.T) {
	conn := sysConn(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `SELECT pg_create_physical_replication_slot('keeper_probe', true)`); err != nil {
		t.Fatal(err)
	}
	got, err := livetransfer.ReadSlots(ctx, conn, "s1", 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "keeper_probe" || got[0].Logical || got[0].Active || got[0].Server != "s1" || got[0].Group != 4 || got[0].RetainedBytes < 0 {
		t.Errorf("slots %+v", got)
	}
}

// TestRecordsJournalKeepsTheOrderPlanMakeMark runs the journal against the migration: an object is planned once (a second plan changes nothing), the same
// role name is kept per group, a mark and an OID land on the right row, a slot keeps the node of its group, and Transition writes the state and its detail.
// Written for the cluster run (a PostgreSQL instance); not run on the host.
func TestRecordsJournalKeepsTheOrderPlanMakeMark(t *testing.T) {
	conn := sysConn(t)
	ctx := context.Background()
	var id int64
	if err := conn.QueryRow(ctx, insertTransfer, "out", "shop", "preparing").Scan(&id); err != nil {
		t.Fatal(err)
	}
	j := livetransfer.RecordsJournal{Records: recordsOn(conn), TransferID: id, NodeOf: func(_ context.Context, g int) (int, bool) { return 100 + g, true }}
	role := livetransfer.Object{Side: livetransfer.SideSource, Kind: livetransfer.KindRole, Name: "kingres_xfer_1", Group: 0}
	role1 := role
	role1.Group = 1
	slot := livetransfer.Object{Side: livetransfer.SideSource, Kind: livetransfer.KindSlot, Name: "kingres_xfer_1_g1", Group: 1}
	sub := livetransfer.Object{Side: livetransfer.SideTarget, Kind: livetransfer.KindSubscription, Name: "sub", Group: 1}
	for _, o := range []livetransfer.Object{role, role1, role, slot, sub} {
		if err := j.Plan(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	objs, err := j.Objects(ctx)
	if err != nil || len(objs) != 4 {
		t.Fatalf("%+v %v", objs, err)
	}
	if err := j.Mark(ctx, role1, livetransfer.ObjCreated); err != nil {
		t.Fatal(err)
	}
	if err := j.SetOID(ctx, sub, 16500); err != nil {
		t.Fatal(err)
	}
	objs, _ = j.Objects(ctx)
	for _, o := range objs {
		switch {
		case o.Kind == livetransfer.KindRole && o.Group == 1 && o.State != livetransfer.ObjCreated, o.Kind == livetransfer.KindRole && o.Group == 0 && o.State != livetransfer.ObjPlanned:
			t.Errorf("the mark reached the wrong group: %+v", o)
		case o.Kind == livetransfer.KindSubscription && o.OID != 16500:
			t.Errorf("oid %+v", o)
		}
	}
	var node *int
	if err := conn.QueryRow(ctx, `SELECT node_id FROM kingres_cp.live_transfer_object WHERE transfer_id = $1 AND kind = 'slot'`, id).Scan(&node); err != nil || node == nil || *node != 101 {
		t.Errorf("the slot must keep the node of its group: %v %v", node, err)
	}
	if err := j.Transition(ctx, livetransfer.StateCopying, "ok"); err != nil {
		t.Fatal(err)
	}
	var st, d string
	if err := conn.QueryRow(ctx, `SELECT state, state_detail FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&st, &d); err != nil || st != "copying" || d != "ok" {
		t.Errorf("%s %s %v", st, d, err)
	}
}

// A secret that cannot be used pauses a transfer that is being made or streams, remembers where it was, and the pass takes it back; an abandon is never paused, and
// a transfer that was paused for another reason is not taken back by the pass.
func TestACredentialPauseAndItsResume(t *testing.T) {
	ctx := context.Background()
	conn := sysConn(t)
	p := livetransfer.RecordsCredentialPauses{Records: recordsOn(conn)}
	var streaming, abandoning, byHand int64
	for _, c := range []struct {
		state string
		id    *int64
		db    string
	}{{"streaming", &streaming, "a"}, {"abandoning", &abandoning, "b"}, {"streaming", &byHand, "c"}} {
		if err := conn.QueryRow(ctx, insertTransfer, "out", c.db, c.state).Scan(c.id); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := p.Pause(ctx, abandoning, "credential_missing"); err != nil || ok {
		t.Errorf("an abandon was paused: %v %v", ok, err)
	}
	if ok, err := p.Pause(ctx, streaming, "credential_missing"); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	var state, detail string
	var from string
	if err := conn.QueryRow(ctx, `SELECT state, state_detail, progress->>'pausedFrom' FROM kingres_cp.live_transfer WHERE transfer_id = $1`, streaming).Scan(&state, &detail, &from); err != nil || state != "paused" || detail != "credential_missing" || from != "streaming" {
		t.Fatalf("%s %s %s %v", state, detail, from, err)
	}
	// paused by hand (no pausedFrom, another detail): not ours
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state = 'paused', state_detail = 'by_hand' WHERE transfer_id = $1`, byHand); err != nil {
		t.Fatal(err)
	}
	ids, err := p.Paused(ctx)
	if err != nil || len(ids) != 1 || ids[0] != streaming {
		t.Fatalf("%v %v", ids, err)
	}
	got, err := livetransfer.ResumeOpened(ctx, p, func(context.Context, int64) error { return errors.New("still closed") })
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	got, err = livetransfer.ResumeOpened(ctx, p, func(context.Context, int64) error { return nil })
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	var d *string
	if err := conn.QueryRow(ctx, `SELECT state, state_detail FROM kingres_cp.live_transfer WHERE transfer_id = $1`, streaming).Scan(&state, &d); err != nil || state != "streaming" || d != nil {
		t.Errorf("%s %v %v", state, d, err)
	}
	if ok, _ := p.Resume(ctx, byHand); ok {
		t.Error("a transfer that was paused for another reason was taken back")
	}
}
