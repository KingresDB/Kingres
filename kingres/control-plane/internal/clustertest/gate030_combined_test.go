// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

// The gate test of release 0.3.0 (integration plan 6.2 item 8): cluster.upgrade against a wal.move, a warm-up pass (memory.run) and a config.restart that are
// pending (rows 3, 6 and 7 of the matrix, section 4). The three tasks are made pending in the task table of a real cluster and are kept from the poll loop of the
// engine by a shared advisory lock on the guard key of the task (task.GuardKey), so they stay pending for as long as the test wants; the executions of a wal.move needs a
// real mount and has its own tests (run-walmove-docker.sh). Everything that the rows refuse is refused by the triggers of the system database of a real cluster.

const gateGuardBase = int64(5278100627742580736)

type heldTask struct {
	id   int64
	kind string
}

func sqlState(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	if err != nil {
		return "other:" + err.Error()
	}
	return ""
}

func TestGateUpgradeWhileMoveWarmupAndRestartArePending(t *testing.T) {
	r := newUpgradeRig(t, 3, upgradetest.Spec{})
	leader := r.c.Leader()
	ctx := context.Background()
	sys := leader.ServicePG("kingres_system")
	locker := leader.ServicePG("kingres_system") // holds the guard locks (session level)
	var held []heldTask
	nextID := int64(9000000)
	hold := func(kind, subjType, subjID, input string) (int64, string) {
		nextID++
		id := nextID
		if _, err := locker.Exec(ctx, `SELECT pg_advisory_lock_shared($1)`, gateGuardBase+id); err != nil {
			t.Fatal(err)
		}
		_, err := sys.Exec(ctx, `INSERT INTO kingres_cp.task (id, kind, state, subject_type, subject_id, input, created_by) OVERRIDING SYSTEM VALUE VALUES ($1, $2, 'pending', $3, $4, $5::jsonb, 'gate')`,
			id, kind, subjType, subjID, input)
		if err != nil {
			_, _ = locker.Exec(ctx, `SELECT pg_advisory_unlock_shared($1)`, gateGuardBase+id)
			return 0, sqlState(err)
		}
		held = append(held, heldTask{id, kind})
		return id, ""
	}
	finish := func(id int64) {
		if _, err := sys.Exec(ctx, `UPDATE kingres_cp.task SET state = 'failed', error = '{"detail":"gate test"}'::jsonb WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		_, _ = locker.Exec(ctx, `SELECT pg_advisory_unlock_shared($1)`, gateGuardBase+id)
	}
	state := func(id int64) string {
		var s string
		var holder *string
		if err := sys.QueryRow(ctx, `SELECT state, lease_holder FROM kingres_cp.task WHERE id = $1`, id).Scan(&s, &holder); err != nil {
			t.Fatal(err)
		}
		if holder != nil {
			s += " (claimed by " + *holder + ")"
		}
		return s
	}
	t.Cleanup(func() {
		c2 := leader.ServicePG("kingres_system")
		_, _ = c2.Exec(ctx, `UPDATE kingres_cp.task SET state = 'failed' WHERE id > 9000000 AND state IN ('pending','running','paused')`)
	})
	_ = pgx.ErrNoRows

	// 1. the three pending tasks. The move and the warm-up pass take part in no common row; config.restart and the move are not excluded either (rows 3 and 5
	// name instance tasks, preload tasks and memory.apply)
	moveServer := r.c.Nodes[1].Host
	moveID, code := hold("wal.move", "walmove", moveServer, `{}`)
	if code != "" {
		t.Fatalf("a wal.move on an idle cluster: %s", code)
	}
	warmID, code := hold("memory.run", "warmup", "run", `{}`)
	if code != "" {
		t.Fatalf("memory.run beside a pending wal.move: %s", code)
	}
	restartID, code := hold("config.restart", "config", "restart", `{}`)
	if code != "" {
		t.Fatalf("config.restart beside a pending wal.move: %s", code)
	}
	t.Logf("pending: wal.move %d, memory.run %d, config.restart %d", moveID, warmID, restartID)

	// 2. row 6, the move refuses the upgrade (a pending move counts), by the real request
	body := leader.Expect(202, "POST", "/upgrade/releases/"+r.rel.Spec.Version+"/fetch", nil)
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	runReq := map[string]any{"version": r.rel.Spec.Version, "confirm": r.rel.Spec.Version, "confirmBackup": true, "acceptOutageGroups": []int{0, 1, 2}}
	rc, rb := leader.Do("POST", "/upgrade/runs", runReq, nil)
	t.Logf("start of the upgrade beside a pending wal.move: %d %v %v", rc, rb["code"], rb["detail"])
	if rc != 409 {
		t.Fatalf("the upgrade started beside a pending wal.move: %d %v", rc, rb)
	}
	var upCount int
	_ = sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.task WHERE kind = 'cluster.upgrade'`).Scan(&upCount)
	if upCount != 0 {
		t.Errorf("%d upgrade tasks exist after the refusal", upCount)
	}
	// the trigger itself (the last line when the preflight is passed): an upgrade task made beside the pending move is refused with KX012
	if id3, code := hold("cluster.upgrade", "cluster", "upgrade", `{"version":"`+r.rel.Spec.Version+`"}`); code != "KX012" {
		t.Errorf("a cluster.upgrade task beside a pending wal.move: SQLSTATE %q, want KX012", code)
		if id3 != 0 {
			finish(id3)
		}
	}
	// the preflight also names the unfinished config.restart (P5): with the move and the restart let go the run starts beside the warm-up pass
	finish(moveID)
	finish(restartID)
	rc, rb = leader.Do("POST", "/upgrade/runs", runReq, nil)
	t.Logf("start of the upgrade beside a pending memory.run: %d %v %v", rc, rb["code"], rb["detail"])
	if rc != 202 {
		t.Fatalf("the upgrade did not start: %d %v", rc, rb)
	}
	id := clustertest.TaskID(rb)
	leader.Expect(200, "POST", fmt.Sprintf("/upgrade/runs/%v/pause", id), nil)
	var tb map[string]any
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		_, tb = leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
		if tb["state"] == "paused" || tb["state"] == "failed" || tb["state"] == "done" {
			break
		}
	}
	if tb["state"] != "paused" {
		t.Fatalf("the run is %v: %v", tb["state"], tb["error"])
	}
	// row 6: while the run is paused a move, a staged memory change and an install of the warm-up extensions are refused with KX012
	for _, c := range []struct{ kind, st, sid, in string }{
		{"wal.move", "walmove", r.c.Nodes[2].Host, `{}`},
		{"memory.apply", "memory", "apply", `{"mode":"stage"}`},
		{"warmup.install", "warmup", "database:shop", `{}`},
	} {
		if _, code := hold(c.kind, c.st, c.sid, c.in); code != "KX012" {
			t.Errorf("%s beside a paused upgrade: SQLSTATE %q, want KX012", c.kind, code)
		}
	}
	// a revert of the memory settings is not refused (the way back stays open)
	if id2, code := hold("memory.apply", "memory", "apply", `{"mode":"revert"}`); code != "" {
		t.Errorf("a revert beside a paused upgrade: %q", code)
	} else {
		finish(id2)
	}
	if s := state(warmID); !strings.HasPrefix(s, "pending") {
		t.Errorf("memory.run is %s", s)
	}
	// a config.restart made now (the state is none: no row refuses it while the run is paused and the cluster is not mixed) stays pending
	restart2, code := hold("config.restart", "config", "restart", `{}`)
	if code != "" {
		t.Fatalf("config.restart beside a paused run before the state is mixed: %q", code)
	}
	// the run goes on and fails at the install of the second follower: one server holds the target, the state is mixed
	var followers []string
	for _, nd := range r.c.Nodes {
		if nd != leader {
			followers = append(followers, nd.Host)
		}
	}
	sort.Strings(followers)
	if err := r.helpers[followers[1]].SetRules(upgradetest.Rule{Match: "--install", Not: "--dry-run", Mode: "fail", Output: "dpkg: error processing package kingres (--install): no space left on device"}); err != nil {
		t.Fatal(err)
	}
	leader.Expect(200, "POST", fmt.Sprintf("/upgrade/runs/%v/resume", id), nil)
	tb = r.waitRun(t, id, 8*time.Minute)
	// the pending config.restart refuses the config.apply of the run (it switches the routing settings off): the run stops at that step before any install, the cluster is not mixed, and the
	// error is retryable. This is how a restart made while the run is paused is kept apart from the upgrade.
	errs := fmt.Sprint(tb["error"])
	t.Logf("first resume beside a pending config.restart: %v: %v", tb["state"], errs)
	if tb["state"] != "failed" || !strings.Contains(errs, "operation_in_progress") || !strings.Contains(errs, "Switch the routing settings off") {
		t.Fatalf("the run did not stop at the routing step: %v", tb)
	}
	if _, st0 := leader.Do("GET", "/upgrade", nil, nil); st0["state"] != "none" {
		t.Fatalf("the state is %v although nothing was installed", st0["state"])
	}
	finish(restart2)
	rc, rb = leader.Do("POST", "/upgrade/runs", runReq, nil)
	if rc != 202 {
		t.Fatalf("the second run did not start: %d %v", rc, rb)
	}
	id = clustertest.TaskID(rb)
	tb = r.waitRun(t, id, 8*time.Minute)
	_, status := leader.Do("GET", "/upgrade", nil, nil)
	t.Logf("the run: %v; the state: %v; error %v; steps %v", tb["state"], status["state"], tb["error"], stepStatesByName(tb))
	if (tb["state"] != "failed" && tb["state"] != "paused") || status["state"] != "mixed" {
		t.Fatalf("expected a failed or paused run and a mixed cluster: %v %v", tb["state"], status["state"])
	}
	// row 7: the state refuses new tasks of the kinds outside the allow-list, with the run failed
	if _, code := hold("config.restart", "config", "restart3", `{}`); code != "KX010" {
		t.Errorf("config.restart in the state mixed: %q, want KX010", code)
	}
	if _, code := hold("preload.update", "cluster", "preload", `{}`); code != "KX010" {
		t.Errorf("preload.update in the state mixed: %q, want KX010", code)
	}
	if rcode, _ := leader.Do("POST", "/databases", map[string]any{"name": "gate_excluded"}, nil); rcode != 409 {
		t.Errorf("database.create in the state mixed: %d", rcode)
	}
}

var _ = clustertest.TaskID
