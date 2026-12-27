// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The shape of the stall of a cut: the caller holds the lock and waits for a reader of the table, the reader waits behind a change of the definition that waits
// for the lock. The watch cancels the caller, and the change and the reader go through.
func TestIntegrationAStalledCutIsCanceled(t *testing.T) {
	o, c := storageOps(t)
	ctx := context.Background()
	execAll(t, c, `CREATE TABLE public.cut_t (id int)`, `SET statement_timeout = '60s'`)
	old := cutStallGrace
	cutStallGrace = 500 * time.Millisecond
	t.Cleanup(func() { cutStallGrace = old })
	watch, alter, read := pgConnect(t, o, "postgres"), pgConnect(t, o, "postgres"), pgConnect(t, o, "postgres")
	execAll(t, c, `BEGIN`, `LOCK TABLE public.cut_t IN SHARE UPDATE EXCLUSIVE MODE`, `SELECT pg_advisory_xact_lock(7)`)
	stop := watchStalledCut(ctx, watch, "public.cut_t", c.PgConn().PID())
	errs := make(chan error, 2)
	go func() {
		_, err := alter.Exec(ctx, `ALTER TABLE public.cut_t ADD COLUMN n int`)
		errs <- err
	}()
	waitLockQueue(t, watch, 1)
	go func() {
		_, err := read.Exec(ctx, `SELECT * FROM public.cut_t`)
		errs <- err
	}()
	// the caller waits, in this statement, the way it waits for the sessions of the cut
	_, err := c.Exec(ctx, `SELECT pg_sleep(30)`)
	if !stop() || err == nil {
		t.Fatalf("the caller was not canceled: %v", err)
	}
	execAll(t, c, `ROLLBACK`)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
}

// waitLockQueue waits until n lock requests of relations are not granted.
func waitLockQueue(t *testing.T, c *pgx.Conn, n int) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		var got int
		if err := c.QueryRow(context.Background(), `SELECT count(*) FROM pg_locks WHERE locktype = 'relation' AND NOT granted`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got >= n {
			return
		}
	}
	t.Fatal("no lock queue")
}
