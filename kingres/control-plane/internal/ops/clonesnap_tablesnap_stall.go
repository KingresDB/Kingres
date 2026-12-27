// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// The cut of a distributed table copies in sessions of its own on every server, while the session that called it holds SHARE UPDATE EXCLUSIVE on the source. A
// statement that wants the table for itself (a change of its definition) queues behind that lock, the sessions of the copy and every other reader and writer
// queue behind the statement, and the server sees no deadlock, since the calling session waits for its sessions and not for a lock. The copy is watched for
// this and canceled, so that the statement runs.

// cutStallGrace is how long the queue must stand before the copy is canceled: a change that takes its turn between two statements is not one.
var cutStallGrace = 5 * time.Second

// watchStalledCut watches the table on a session of its own and cancels the backend of the copy when such a queue stands. The returned function ends the
// watch and says whether the copy was canceled.
func watchStalledCut(ctx context.Context, watch *pgx.Conn, table string, pid uint32) (stop func() bool) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var canceled atomic.Bool
	go func() {
		defer close(done)
		tick := time.NewTicker(cutStallGrace / 10)
		defer tick.Stop()
		var since time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			var queued bool
			if err := watch.QueryRow(ctx, `WITH waiting AS (SELECT l.mode FROM pg_catalog.pg_locks l WHERE l.locktype = 'relation' AND NOT l.granted
					AND l.relation = $1::pg_catalog.text::pg_catalog.regclass AND l.database = (SELECT d.oid FROM pg_catalog.pg_database d WHERE d.datname = pg_catalog.current_database()))
				SELECT EXISTS (SELECT 1 FROM waiting WHERE mode = 'AccessExclusiveLock') AND EXISTS (SELECT 1 FROM waiting WHERE mode <> 'AccessExclusiveLock')`, table).Scan(&queued); err != nil || !queued {
				since = time.Time{}
				continue
			}
			if since.IsZero() {
				since = time.Now()
			}
			if time.Since(since) < cutStallGrace {
				continue
			}
			canceled.Store(true)
			_, _ = watch.Exec(ctx, `SELECT pg_catalog.pg_cancel_backend($1)`, int32(pid))
			return
		}
	}()
	return func() bool {
		cancel()
		<-done
		return canceled.Load()
	}
}
