// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// The bundled third-party extensions (pgvector, pgaudit; pg_cron is withheld from 0.2.0) through kingresd with the REAL files: the package check against the SHA-256 of the registry, the
// install as a task on three servers, a distributed table with a vector column, the preload of pgaudit with the restart order, and the required setting of pgaudit.
// It needs an installation that has the files of a release build (the extension tree of an image, put into the installation with
// kingres/packaging/extensions/stage-prebuilt.sh); the files of a developer build do not have the digests of the registry. KINGRES_TEST_REAL_EXTENSIONS=1 says so.

func blockerCodes(plan map[string]any) string {
	var out []string
	for _, b := range anyList(plan["blockers"]) {
		out = append(out, fmt.Sprint(b.(map[string]any)["code"]))
	}
	return strings.Join(out, ",")
}

func TestBundledExtensionsWithTheRealFiles(t *testing.T) {
	if os.Getenv("KINGRES_TEST_REAL_EXTENSIONS") == "" {
		t.Skip("REAL-EXTENSION TESTS SKIPPED: the installation of this run has no files of the bundled extensions of a release build (KINGRES_TEST_REAL_EXTENSIONS=1 is not set); the release gate runs this test with it")
	}
	t.Log("REAL-EXTENSION TESTS RUN: the bundled extensions with the files of a release build (KINGRES_TEST_REAL_EXTENSIONS=1)")
	c := clustertest.FormWith(t, 3, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "bx", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	waitStandbys(t, c, 1) // a change of the preload list is refused (409) while a standby is being copied
	everywhere := func(name string) string {
		var got []string
		for _, n := range c.Nodes {
			got = append(got, psScalar(t, n, "bx", `SELECT coalesce((SELECT extversion FROM pg_extension WHERE extname = '`+name+`'), '-')`))
		}
		return strings.Join(got, " ")
	}
	// the catalogue sees the real files with the digests of the registry on every server
	cat := leader.Expect(200, "GET", "/databases/bx/extensions/catalogue", nil)
	var vec map[string]any
	for _, it := range anyList(cat["items"]) {
		if m := it.(map[string]any); m["name"] == "vector" {
			vec = m
		}
	}
	if vec == nil || vec["digestState"] != "match" {
		t.Fatalf("the catalogue entry of vector: %v", vec)
	}
	// vector: install as a task, on every server, and use it
	body := leader.Expect(202, "POST", "/databases/bx/extensions", map[string]any{"name": "vector"})
	if res := leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute); res["state"] != "done" {
		t.Fatalf("installDatabaseExtension vector: %v\n%s", res["error"], leader.LogTail(3000))
	}
	if got := everywhere("vector"); got != "0.8.7 0.8.7 0.8.7" {
		t.Fatalf("vector on the servers: %s", got)
	}
	for _, s := range []string{
		`CREATE TABLE items (id int PRIMARY KEY, e vector(3))`,
		`SELECT kingres.create_distributed_table('items', 'id')`,
		`INSERT INTO items SELECT g, ('[' || g % 7 || ',' || g % 11 || ',' || g % 13 || ']')::vector FROM generate_series(1, 120) g`,
		`CREATE INDEX items_hnsw ON items USING hnsw (e vector_l2_ops)`,
	} {
		psExec(t, leader, "bx", s)
	}
	for _, n := range c.Nodes {
		if got := psScalar(t, n, "bx", `SELECT count(*) FROM (SELECT id FROM items ORDER BY e <-> '[3,4,5]', id LIMIT 10) s`); got != "10" {
			t.Errorf("node %d: nearest rows: %s", n.Index, got)
		}
	}
	if got := psScalar(t, leader, "bx", `SELECT string_agg(id::text, ',' ORDER BY d, id) FROM (SELECT id, e <-> '[3,4,5]' AS d FROM items ORDER BY e <-> '[3,4,5]', id LIMIT 5) s`); got == "" {
		t.Error("no nearest rows")
	}
	if e := ctxErr(leader, "bx", `DROP EXTENSION vector`); !strings.Contains(e, "KE008") && !strings.Contains(e, "used by") && !strings.Contains(e, "depend on it") {
		t.Errorf("DROP EXTENSION vector while a table uses it: %q", e)
	}
	psExec(t, leader, "bx", `DROP TABLE items`)

	// pgaudit: not loaded -> the plan says so; after the preload change (restart order checked by the other test) the required setting is the blocker
	plan := leader.Expect(200, "POST", "/databases/bx/extensions/pgaudit/switch-plan", map[string]any{"state": "on"})
	if plan["allowed"] != false || !strings.Contains(blockerCodes(plan), "libraryNotPreloaded") {
		t.Fatalf("plan of pgaudit before the preload: %v", plan)
	}
	if task := putPreload(t, leader, []string{"pgaudit"}, true); task["state"] != "done" {
		t.Fatalf("adding pgaudit: %v %v\n%s", task["state"], task["error"], leader.LogTail(3000))
	}
	plan = leader.Expect(200, "POST", "/databases/bx/extensions/pgaudit/switch-plan", map[string]any{"state": "on"})
	if plan["allowed"] != false || !strings.Contains(blockerCodes(plan), "requirementMissing") || strings.Contains(blockerCodes(plan), "libraryNotPreloaded") ||
		strings.Contains(blockerCodes(plan), "filesDiffer") || strings.Contains(blockerCodes(plan), "filesMissing") {
		t.Fatalf("plan of pgaudit with the library loaded and pgaudit.log = none: %v", plan)
	}
	if task := putPreload(t, leader, nil, true); task["state"] != "done" {
		t.Fatalf("removing pgaudit: %v %v", task["state"], task["error"])
	}
}
