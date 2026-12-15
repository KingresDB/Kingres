// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// NoticeRouter hands the notices of PostgreSQL (RAISE NOTICE, warnings) to whoever watches the
// connection they came on. A driver takes its notice handler when the connection is made, so the
// handler is installed on every connection (Handler) and the watcher is attached afterwards (Watch).
type NoticeRouter struct{ sinks sync.Map }

// Handler is the notice handler for pgx.ConnConfig.OnNotice.
func (r *NoticeRouter) Handler() pgconn.NoticeHandler {
	return func(pc *pgconn.PgConn, n *pgconn.Notice) {
		if fn, ok := r.sinks.Load(pc); ok {
			fn.(func(*pgconn.Notice))(n)
		}
	}
}

// Watch delivers the notices of conn to fn until the returned function is called.
func (r *NoticeRouter) Watch(conn *pgx.Conn, fn func(*pgconn.Notice)) (stop func()) {
	return r.watch(conn.PgConn(), fn)
}

func (r *NoticeRouter) watch(pc *pgconn.PgConn, fn func(*pgconn.Notice)) func() {
	r.sinks.Store(pc, fn)
	return func() { r.sinks.Delete(pc) }
}
