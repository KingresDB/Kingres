// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The node of a group that a restore into a reinstalled server makes the instance directory of: the port is the catalogue's, and the directory is the first one of the server for
// the oldest node on its host and the directory of the group for any other node (a promoted standby keeps its directory).
func TestPrimaryNodeSaysWhereTheInstanceLives(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	for _, q := range []string{
		`CREATE SCHEMA kingres`,
		`CREATE TABLE kingres.node (node_id int PRIMARY KEY, group_id int NOT NULL, host text NOT NULL, port int NOT NULL, role text NOT NULL, is_active bool NOT NULL DEFAULT true)`,
		// s1 runs the primary of group 0 (its first node) and of group 3 (a standby that was promoted); s2 runs the primary of group 1 (its first node), a standby of 3, and
		// a node that was removed
		`INSERT INTO kingres.node VALUES (1, 0, 's1', 5432, 'primary', true), (2, 1, 's2', 5432, 'primary', true), (3, 3, 's2', 6000, 'standby', true), (4, 3, 's1', 6001, 'primary', true),
		 (5, 2, 's2', 6002, 'primary', false)`,
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	topo := backupTopology{sys: func(ctx context.Context, f func(c *pgx.Conn) error) error { return f(c) }}
	for group, want := range map[int][2]int{0: {1, 5432}, 1: {1, 5432}, 3: {103, 6001}} {
		n, err := topo.PrimaryNode(ctx, group)
		if err != nil || n.ID != want[0] || n.Port != want[1] {
			t.Errorf("group %d: %+v %v, want directory %d port %d", group, n, err, want[0], want[1])
		}
	}
	if _, err := topo.PrimaryNode(ctx, 2); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a group whose only node was removed: %v", err)
	}
}
