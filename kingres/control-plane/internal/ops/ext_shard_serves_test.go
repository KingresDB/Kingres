// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"os"
	"regexp"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The versions that the failover leaves alone are the ones that the library of kingres_shard lists.
func TestShardLibraryServesWhatTheLibraryLists(t *testing.T) {
	src, err := os.ReadFile("../../../../contrib/kingres_shard/src/placement_check.c")
	if err != nil {
		t.Fatal(err)
	}
	hdr, err := os.ReadFile("../../../../contrib/kingres_shard/src/kingres_shard.h")
	if err != nil {
		t.Fatal(err)
	}
	own := regexp.MustCompile(`#define KINGRES_SHARD_EXT_VERSION "([0-9.]+)"`).FindSubmatch(hdr)
	list := regexp.MustCompile(`listed\[\] = \{KINGRES_SHARD_EXT_VERSION((?:, "[0-9.]+")*), NULL\}`).FindSubmatch(src)
	if own == nil || list == nil {
		t.Fatal("the version or the list of the library was not found")
	}
	served := map[string]bool{}
	for _, m := range regexp.MustCompile(`"([0-9.]+)"`).FindAllSubmatch(list[1], -1) {
		served[string(m[1])] = true
	}
	for _, v := range []string{"0.12", "0.13", "0.14", "0.15", "0.16", "0.17"} {
		if got := shardLibraryServes(string(own[1]), v); got != served[v] {
			t.Errorf("library %s, extension %s: %v here, %v in the library", own[1], v, got, served[v])
		}
	}
}

// A failover in the middle of an upgrade leaves the extension of the promoted instance at the version that the library works with.
func TestIntegrationAFailoverLeavesAShardVersionThatTheLibraryServes(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	ctx := context.Background()
	c := pgtest.Start(t, nil).Connect(t, "postgres")
	if _, err := c.Exec(ctx, `CREATE EXTENSION kingres_shard VERSION '0.15' SCHEMA pg_catalog`); err != nil {
		t.Fatal(err)
	}
	from, to, err := UpdateExtensionOnConn(ctx, c, ExtShard)
	if err != nil || from != "" || to != "" {
		t.Errorf("update: %q -> %q, %v", from, to, err)
	}
	var v string
	if err := c.QueryRow(ctx, `SELECT extversion FROM pg_catalog.pg_extension WHERE extname = 'kingres_shard'`).Scan(&v); err != nil || v != "0.15" {
		t.Errorf("the extension is at %q (%v), want 0.15", v, err)
	}
}
