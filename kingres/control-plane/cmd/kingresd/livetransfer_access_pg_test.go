// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

var accessSeq int32

type accessEnv struct {
	conn    *pgx.Conn
	records livetransfer.Records
}

func accessSys(t *testing.T) accessEnv {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE "+sysdb.Database); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	return accessEnv{conn: conn, records: livetransfer.Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
		mu.Lock()
		defer mu.Unlock()
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if err := f(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}}}
}

func (e accessEnv) transfer(t *testing.T, state, options string) int64 {
	t.Helper()
	var id int64
	n := atomic.AddInt32(&accessSeq, 1)
	if err := e.conn.QueryRow(context.Background(), `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, name_hex, cluster_id, options, progress, created_by, created_by_oid)
		VALUES ('out', $3, $1, $4, 'c1', $2::jsonb, '{}', 'alice', 16401) RETURNING transfer_id`, state, options, fmt.Sprintf("db%d", n), fmt.Sprintf("%08x", n)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

type applyLog struct {
	mu     sync.Mutex
	sets   []instance.TransferRules
	fail   error
	active int32
	maxAct int32
}

func (a *applyLog) apply(_ context.Context, set instance.TransferRules) error {
	n := atomic.AddInt32(&a.active, 1)
	defer atomic.AddInt32(&a.active, -1)
	a.mu.Lock()
	if n > a.maxAct {
		a.maxAct = n
	}
	a.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sets = append(a.sets, set)
	return a.fail
}

func (a *applyLog) calls() int { a.mu.Lock(); defer a.mu.Unlock(); return len(a.sets) }

func newAccess(e accessEnv, a *applyLog) liveAccess {
	return liveAccess{store: livetransfer.AccessStore{Records: e.records}, apply: a.apply, st: newAccessState()}
}

// The pass applies the set every time (no skip on a set that was applied before), a failed apply is returned and keeps the keeper wanted, and the next pass that works
// clears it.
func TestAccessPassAppliesAgainAndRetriesAFailedApply(t *testing.T) {
	e := accessSys(t)
	ctx := context.Background()
	a := &applyLog{}
	r := &accessReconciler{liveAccess: newAccess(e, a), records: e.records}
	if ok, _ := r.Needed(ctx); !ok {
		t.Error("a start without any apply yet must want the pass")
	}
	for i := 0; i < 2; i++ {
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if a.calls() != 2 {
		t.Errorf("the empty set must be applied at every pass, got %d", a.calls())
	}
	if ok, err := r.Needed(ctx); ok || err != nil {
		t.Errorf("nothing to do: %v %v", ok, err)
	}
	a.fail = errors.New("server 2 is down")
	if err := r.Pass(ctx); err == nil {
		t.Fatal("a failed apply must be returned")
	}
	if ok, _ := r.Needed(ctx); !ok {
		t.Error("a failed apply must keep the keeper wanted even with the switch off")
	}
	a.fail = nil
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, _ := r.Needed(ctx); ok {
		t.Error("an apply that worked clears it")
	}
}

// Put stops on an apply that failed; Remove never fails the step, but the row is gone and the keeper stays wanted (the old flag that skipped the empty set is gone).
func TestAccessPutAndRemoveWithAnApplyFailure(t *testing.T) {
	e := accessSys(t)
	ctx := context.Background()
	a := &applyLog{}
	acc := newAccess(e, a)
	id := e.transfer(t, livetransfer.StateCopying, `{"targetAddresses":["203.0.113.0/24"],"acknowledge":[]}`)
	a.fail = errors.New("server 3 is down")
	if err := acc.Put(ctx, e.records, id); err == nil {
		t.Fatal("a start whose rules cannot be applied everywhere must stop")
	}
	a.fail = nil
	if err := acc.Put(ctx, e.records, id); err != nil {
		t.Fatal(err)
	}
	if last := a.sets[len(a.sets)-1]; len(last.Rules) == 0 {
		t.Fatal("the set applied by Put has no rules")
	}
	a.fail = errors.New("server 3 is down")
	if err := acc.Remove(ctx, id); err != nil {
		t.Fatalf("Remove must not fail the step: %v", err)
	}
	if !acc.st.dirty {
		t.Error("a removal that was not applied everywhere must be marked")
	}
	set, err := acc.store.Set(ctx)
	if err != nil || len(set.Rules) != 0 {
		t.Errorf("the row must be gone: %+v %v", set, err)
	}
	// a request that cannot be read stops the start
	bad := e.transfer(t, livetransfer.StateCopying, `"x"`)
	if err := acc.Put(ctx, e.records, bad); err == nil {
		t.Error("an unreadable request must stop the start")
	}
}

// The keeper pass, Put and Remove never apply at the same time.
func TestAccessCallsAreSerialised(t *testing.T) {
	e := accessSys(t)
	ctx := context.Background()
	a := &applyLog{}
	acc := newAccess(e, a)
	r := &accessReconciler{liveAccess: acc, records: e.records}
	id := e.transfer(t, livetransfer.StateCopying, `{"targetAddresses":["203.0.113.0/24"]}`)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(3)
		go func() { defer wg.Done(); _ = r.Pass(ctx) }()
		go func() { defer wg.Done(); _ = acc.Put(ctx, e.records, id) }()
		go func() { defer wg.Done(); _ = acc.Remove(ctx, id) }()
	}
	wg.Wait()
	if a.maxAct > 1 {
		t.Errorf("%d applies ran at once", a.maxAct)
	}
}

// reportLegacy names an active transfer without rows once, skips one that has rows, and does not repeat itself.
func TestReportLegacyOnce(t *testing.T) {
	e := accessSys(t)
	ctx := context.Background()
	a := &applyLog{}
	var reports []int64
	r := &accessReconciler{liveAccess: newAccess(e, a), records: e.records, audit: func(_ context.Context, action string, d map[string]any) {
		if action != "liveTransfer.accessUnlimited" {
			t.Errorf("action %q", action)
		}
		reports = append(reports, d["transferId"].(int64))
	}}
	old := e.transfer(t, livetransfer.StateStreaming, `{}`)
	withRules := e.transfer(t, livetransfer.StateStreaming, `{"targetAddresses":["203.0.113.0/24"]}`)
	if err := r.Put(ctx, e.records, withRules); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(reports) != 1 || reports[0] != old {
		t.Fatalf("reports %v, want the transfer %d once", reports, old)
	}
	again := e.transfer(t, livetransfer.StateStreaming, `{}`)
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 2 || reports[1] != again {
		t.Errorf("a second legacy transfer is reported once: %v", reports)
	}
}
