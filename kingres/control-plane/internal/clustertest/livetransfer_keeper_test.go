// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The keeper of the live transfer (phase 24) against a real cluster of three servers (with TLS, as the switch liveTransfer.enabled is written over it). No push is
// started: the tests write the record of a transfer and the slot that it would hold by hand, in the system database and on the group's primary, switch the
// feature on (the write of the switch wakes the gated keeper job) and let the keeper job of the leader find them. They need KINGRESD_BIN and a PostgreSQL
// build, and the second generates about 1.2 GiB of WAL.

type liveKeeperRig struct {
	n    *clustertest.Node
	sys  *pgx.Conn
	pg   *pgx.Conn
	id   int64
	slot string
}

// newLiveKeeperRig starts a cluster, writes the record of an outgoing transfer in the given state, made the given time ago, and makes the main slot of its
// group 0 (the group of the system database), recorded as created.
func newLiveKeeperRig(t *testing.T, state string, age time.Duration) *liveKeeperRig {
	t.Helper()
	// the groups of the topology (where the keeper finds the slots) exist once a database is sharded, and the topology reads a primary over the certificates of the
	// cluster, which a server that never joined another does not have: three servers
	c := clustertest.FormTLS(t, 3, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "shop", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	n := c.Leader()
	n.Login(clustertest.AdminUser, clustertest.AdminPass)
	ctx := context.Background()
	r := &liveKeeperRig{n: n, sys: n.ServicePG(sysdb.Database), pg: n.ServicePG("postgres")}
	if err := r.sys.QueryRow(ctx, `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, name_hex, cluster_id, options, created_by, created_by_oid, created_at, updated_at)
		VALUES ('out', 'shop', $1, '0123abcd', 'c-1', '{}', 'alice', 16401, now() - $2::interval, now() - $2::interval) RETURNING transfer_id`,
		state, fmt.Sprintf("%d seconds", int(age.Seconds()))).Scan(&r.id); err != nil {
		t.Fatal(err)
	}
	r.slot = fmt.Sprintf("kingres_xfer_%d_g0", r.id)
	if _, err := r.pg.Exec(ctx, `SELECT pg_create_logical_replication_slot($1, 'pgoutput')`, r.slot); err != nil {
		t.Fatal(err)
	}
	if _, err := r.sys.Exec(ctx, `INSERT INTO kingres_cp.live_transfer_object (transfer_id, side, kind, name, group_id, state) VALUES ($1, 'source', 'slot', $2, 0, 'created')`, r.id, r.slot); err != nil {
		t.Fatal(err)
	}
	// the keeper reads the slots from the topology of the groups: the slot is waited for there before the keeper may look
	r.waitFor(t, "the slot in the replication topology", 3*time.Minute, func() bool {
		for _, g := range items2(r.n.Expect(200, "GET", "/replication/topology", nil)["groups"]) {
			for _, s := range items2(g["slots"]) {
				if s["name"] == r.slot {
					return true
				}
			}
		}
		return false
	})
	// the keeper job is dormant while the switch is off and nothing woke it: the write of the switch is what reconciles it with the record that is active now
	liveEnable(t, n)
	return r
}

func (r *liveKeeperRig) setSetting(t *testing.T, key string, value int64) {
	t.Helper()
	if _, err := r.sys.Exec(context.Background(), `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, to_jsonb($2::bigint))
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, key, value); err != nil {
		t.Fatal(err)
	}
}

func (r *liveKeeperRig) slotExists(t *testing.T) bool {
	t.Helper()
	var n int
	if err := r.pg.QueryRow(context.Background(), `SELECT count(*) FROM pg_replication_slots WHERE slot_name = $1`, r.slot).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func (r *liveKeeperRig) state(t *testing.T) (state, detail string) {
	t.Helper()
	var d *string
	if err := r.sys.QueryRow(context.Background(), `SELECT state, state_detail FROM kingres_cp.live_transfer WHERE transfer_id = $1`, r.id).Scan(&state, &d); err != nil {
		t.Fatal(err)
	}
	if d != nil {
		detail = *d
	}
	return state, detail
}

// openAlert looks for an open alert of a kind whose subject names the transfer.
func (r *liveKeeperRig) openAlert(t *testing.T, kind string) bool {
	t.Helper()
	want := fmt.Sprintf("transfer:%d", r.id)
	for _, a := range items(t, r.n.Expect(200, "GET", "/alerts?state=open&limit=200", nil)) {
		if a["kind"] == kind && strings.Contains(fmt.Sprint(a), want) {
			return true
		}
	}
	return false
}

func (r *liveKeeperRig) waitFor(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("after %v: %s\n%s", d, what, r.n.LogTail(60))
		}
		time.Sleep(2 * time.Second)
	}
}

func (r *liveKeeperRig) audited(t *testing.T, action string) []map[string]any {
	t.Helper()
	return items(t, r.n.Expect(200, "GET", "/audit?action="+action+"&limit=50", nil))
}

// TestATargetThatNeverConnectsLosesItsSlot: a push whose target made its subscriptions and never connected sits in waiting_target. At half of
// maxIdleSlotMinutes the alert liveTransferWaiting is raised and the slot is kept; at maxIdleSlotMinutes the keeper drops the slot, the transfer is broken
// with the code target_never_connected, liveTransferBroken is critical, and the drop is in the audit log. The record is made 13 hours old so that the first
// pass sees a transfer that has waited longer than half of the default 24 hours.
func TestATargetThatNeverConnectsLosesItsSlot(t *testing.T) {
	r := newLiveKeeperRig(t, "waiting_target", 13*time.Hour)
	r.waitFor(t, "the alert liveTransferWaiting", 3*time.Minute, func() bool { return r.openAlert(t, "liveTransferWaiting") })
	if !r.slotExists(t) {
		t.Fatal("the slot was dropped before maxIdleSlotMinutes")
	}
	if st, _ := r.state(t); st != "waiting_target" {
		t.Fatalf("the state changed to %s before the limit", st)
	}
	// Shorten the limit below the time the transfer has waited: the next pass drops the slot.
	r.setSetting(t, "liveTransfer.maxIdleSlotMinutes", 5)
	r.waitFor(t, "the transfer to be broken", 3*time.Minute, func() bool { st, _ := r.state(t); return st == "broken" })
	if _, detail := r.state(t); detail != "target_never_connected" {
		t.Errorf("the code of the break is %q", detail)
	}
	if r.slotExists(t) {
		t.Error("the slot of a broken transfer is still there and holds WAL")
	}
	r.waitFor(t, "the alert liveTransferBroken", time.Minute, func() bool { return r.openAlert(t, "liveTransferBroken") })
	if len(r.audited(t, "liveTransfer.slotDropped")) != 1 || len(r.audited(t, "liveTransfer.broken")) != 1 {
		t.Errorf("the audit log must have one slotDropped and one broken event")
	}
}

// TestASlotOverTheCapIsDropped: a slot that holds more than maxRetainedWalBytes (1 GiB, the least that the setting takes) is dropped by the keeper and its
// transfer is broken with the code retention_cap; the instance is left with no slot that holds the WAL. About 1.2 GiB of WAL is written on the group's
// primary while the slot is there and nothing reads it.
func TestASlotOverTheCapIsDropped(t *testing.T) {
	r := newLiveKeeperRig(t, "streaming", time.Hour)
	r.setSetting(t, "liveTransfer.maxRetainedWalBytes", 1<<30)
	ctx := context.Background()
	if _, err := r.pg.Exec(ctx, `SELECT pg_logical_emit_message(true, 'kx', repeat('x', 8000000)) FROM generate_series(1, 150)`); err != nil {
		t.Fatal(err)
	}
	var held int64
	// The emission takes a while (seconds, longer on PostgreSQL 19): when the keeper looks while the WAL is still being written, the slot already holds more than the cap and
	// is dropped, which is what this test wants. A slot that is still there must hold more than the cap.
	err := r.pg.QueryRow(ctx, `SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)::bigint FROM pg_replication_slots WHERE slot_name = $1`, r.slot).Scan(&held)
	if err != nil && err != pgx.ErrNoRows {
		t.Fatal(err)
	}
	if err == nil && held < 1<<30 {
		t.Fatalf("the slot holds %d bytes, not enough to pass the cap", held)
	}
	r.waitFor(t, "the transfer to be broken", 4*time.Minute, func() bool { st, _ := r.state(t); return st == "broken" })
	if _, detail := r.state(t); detail != "retention_cap" {
		t.Errorf("the code of the break is %q", detail)
	}
	if r.slotExists(t) {
		t.Error("the slot that passed the cap was not dropped")
	}
	ev := r.audited(t, "liveTransfer.slotDropped")
	if len(ev) != 1 || !strings.Contains(fmt.Sprint(ev[0]), "retention_cap") {
		t.Errorf("the audit log: %v", ev)
	}
	r.waitFor(t, "the alert liveTransferBroken", time.Minute, func() bool { return r.openAlert(t, "liveTransferBroken") })
	// The instance reports nothing of this feature once the slot is gone: no alert of a slot that holds WAL stays open.
	r.waitFor(t, "the alert liveTransferSlotBehind to close", 2*time.Minute, func() bool { return !r.openAlert(t, "liveTransferSlotBehind") })
}

// items2 reads a list of objects out of a decoded body.
func items2(v any) []map[string]any {
	var out []map[string]any
	list, _ := v.([]any)
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
