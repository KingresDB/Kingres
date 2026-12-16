// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestNoticeRouterDeliversOnlyToTheWatchedConnection is the routing rule: a notice of a connection
// nobody watches is dropped, and a stopped watch gets nothing more.
func TestNoticeRouterDeliversOnlyToTheWatchedConnection(t *testing.T) {
	var r NoticeRouter
	a, b := &pgconn.PgConn{}, &pgconn.PgConn{}
	var got []string
	stop := r.watch(a, func(n *pgconn.Notice) { got = append(got, n.Message) })
	h := r.Handler()
	h(a, &pgconn.Notice{Message: "one"})
	h(b, &pgconn.Notice{Message: "other connection"})
	stop()
	h(a, &pgconn.Notice{Message: "after stop"})
	if len(got) != 1 || got[0] != "one" {
		t.Fatalf("got %v, want [one]", got)
	}
}
