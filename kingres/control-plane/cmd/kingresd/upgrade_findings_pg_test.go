// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// A partition that an older release made with other bounds on some servers is told in the log and does not stop an upgrade; every other finding does.
func TestAPartitionBoundFindingDoesNotStopAnUpgrade(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	ctx := context.Background()
	c := pgtest.Start(t, nil).Connect(t, "postgres")
	for _, sql := range []string{
		`CREATE EXTENSION kingres_shard SCHEMA pg_catalog`,
		`ALTER FUNCTION kingres.check_cluster(interval) RENAME TO check_cluster_before`,
		`CREATE FUNCTION kingres.check_cluster() RETURNS TABLE(check_name text, node_id int, object text, detail text) LANGUAGE sql AS
		 $$ VALUES ('dist_partition_bound', 2, 'p_a', 'other bounds'), ('node_unreachable', 3, NULL, 'no answer') $$`,
	} {
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var log bytes.Buffer
	lines, err := checkClusterLines(ctx, c, "app", slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "node_unreachable") {
		t.Errorf("findings that stop the upgrade: %q", lines)
	}
	if !strings.Contains(log.String(), "p_a") || !strings.Contains(log.String(), "database=app") {
		t.Errorf("the partition is not in the log: %s", log.String())
	}
}
