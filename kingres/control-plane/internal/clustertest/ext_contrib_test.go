// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// The contrib modules that the owner approved on 2026-11-28 are in the registry, so a sharded database accepts them, on every server, from psql and from the REST
// task, and the import of an archive that uses them installs them. Before they were listed, every one of them was refused (KE001) in a database that has the sharding
// extension, and the import of such an archive would have failed at the step "Install the extensions".

// A service session is not a forwarded one, so the extension's hook applies to it as it does to a person with psql.
func ctxErr(n *clustertest.Node, db, sql string) string {
	c := n.ServicePG(db)
	defer func() { _ = c.Close(context.Background()) }()
	if _, err := c.Exec(context.Background(), sql); err != nil {
		return err.Error()
	}
	return ""
}

func TestListedContribExtensionsOnAShardedDatabase(t *testing.T) {
	c := clustertest.FormWith(t, 3, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "ctb", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	everywhere := func(name string) string {
		var got []string
		for _, n := range c.Nodes {
			got = append(got, psScalar(t, n, "ctb", `SELECT coalesce((SELECT extversion FROM pg_extension WHERE extname = '`+name+`'), '-')`))
		}
		return strings.Join(got, " ")
	}
	// a plain CREATE EXTENSION of a listed module is made on every server
	if e := ctxErr(leader, "ctb", `CREATE EXTENSION pg_trgm`); e != "" {
		t.Fatalf("CREATE EXTENSION pg_trgm: %s", e)
	}
	if got := everywhere("pg_trgm"); got != "1.6 1.6 1.6" {
		t.Errorf("pg_trgm on the servers: %s", got)
	}
	// a second one, and a follower refuses the statement as it refuses every statement that changes the cluster (the map group primary makes them)
	follower := c.Nodes[1]
	if follower == leader {
		follower = c.Nodes[0]
	}
	if e := ctxErr(follower, "ctb", `CREATE EXTENSION hstore`); !strings.Contains(e, "map group primary") {
		t.Errorf("CREATE EXTENSION hstore through a follower: %q", e)
	}
	if e := ctxErr(leader, "ctb", `CREATE EXTENSION hstore`); e != "" {
		t.Fatalf("CREATE EXTENSION hstore: %s", e)
	}
	if got := everywhere("hstore"); got != "1.8 1.8 1.8" {
		t.Errorf("hstore on the servers: %s", got)
	}
	// the REST task, for a module of the same list
	body := leader.Expect(202, "POST", "/databases/ctb/extensions", map[string]any{"name": "pgcrypto"})
	if res := leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute); res["state"] != "done" {
		t.Fatalf("installDatabaseExtension pgcrypto: %v", res["error"])
	}
	if got := everywhere("pgcrypto"); got != "1.4 1.4 1.4" {
		t.Errorf("pgcrypto on the servers: %s", got)
	}
	// a distributed table with a trigram index, on every group, and a statement that uses it
	for _, s := range []string{
		`CREATE TABLE docs (id bigint PRIMARY KEY, body text)`,
		`SELECT kingres.create_distributed_table('docs', 'id')`,
		`CREATE INDEX docs_trgm ON docs USING gin (body gin_trgm_ops)`,
		`INSERT INTO docs SELECT g, 'text number ' || g FROM generate_series(1, 120) g`,
	} {
		psExec(t, leader, "ctb", s)
	}
	if got := psScalar(t, c.Nodes[2], "ctb", `SELECT count(*) > 0 FROM docs WHERE body % 'text number 7'`); got != "true" {
		t.Errorf("a trigram search: %s", got)
	}
	// what is not listed or is refused is still refused
	for _, tc := range []struct{ name, want string }{{"tcn", "KE001"}, {"pageinspect", "KE001"}, {"dblink", "KE002"}, {"postgres_fdw", "KE002"}} {
		if e := ctxErr(leader, "ctb", `CREATE EXTENSION `+tc.name); !strings.Contains(e, tc.want) {
			t.Errorf("CREATE EXTENSION %s: %q, want %s", tc.name, e, tc.want)
		}
	}
	if got := everywhere("tcn") + " " + everywhere("dblink"); got != "- - - - - -" {
		t.Errorf("a refused or unlisted module was made: %s", got)
	}
	// and it can be dropped again on every server
	psExec(t, leader, "ctb", `DROP TABLE docs`)
	if e := ctxErr(leader, "ctb", `DROP EXTENSION pg_trgm`); e != "" {
		t.Fatalf("DROP EXTENSION pg_trgm: %s", e)
	}
	if got := everywhere("pg_trgm"); got != "- - -" {
		t.Errorf("pg_trgm after the drop: %s", got)
	}
}

func TestDatabaseImportWithListedContribExtensions(t *testing.T) {
	c := clustertest.FormTLS(t, 3, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "cts", "sharding": map[string]any{"enabled": true, "bucketCount": 12, "mode": "both"}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	for _, n := range c.Nodes {
		n.Login(clustertest.AdminUser, clustertest.AdminPass)
	}
	leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"dataTransfer": map[string]any{"enabled": true, "maxConcurrent": 4}})
	for _, s := range []string{`CREATE EXTENSION pg_trgm`, `CREATE EXTENSION pgcrypto`, `CREATE EXTENSION citext`} {
		psExec(t, leader, "cts", s)
	}
	// the tables are the administrator's, made through the API, so that the export (run as the requesting role) can read them
	for _, s := range []string{
		`CREATE TABLE public.docs (id bigint PRIMARY KEY, body text, who citext)`,
		`CREATE INDEX docs_trgm ON public.docs USING gin (body gin_trgm_ops)`,
		`INSERT INTO public.docs SELECT g, 'text number ' || g, 'User' || g FROM generate_series(1, 90) g`} {
		leader.Expect(200, "POST", "/query", map[string]any{"database": "cts", "sql": s})
	}
	st, out := leader.Do("POST", "/databases/cts/export", map[string]any{}, nil)
	if st != 202 {
		t.Fatalf("export: %d %v\n%s", st, out, leader.LogTail(4000))
	}
	res := leader.WaitTask(clustertest.TaskID(out), 6*time.Minute)
	if res["state"] != "done" {
		t.Fatalf("export task: %v", res["error"])
	}
	id := strings.TrimPrefix(res["detail"].(string), "transfer ")
	_, _, body, err := leader.DoBody("GET", "/data-exports/"+id+"/content", nil, nil)
	if err != nil || len(body) == 0 {
		t.Fatalf("download: %v", err)
	}
	up := leader.Expect(201, "POST", "/data-uploads", map[string]any{"purpose": "databaseArchive", "sizeBytes": len(body)})
	uid := up["uploadId"].(string)
	const mb = 1 << 20
	for off := 0; off < len(body); off += mb {
		end := off + mb
		if end > len(body) {
			end = len(body)
		}
		if st, _ := xfChunk(t, leader, uid, off, body[off:end]); st != 204 {
			t.Fatalf("chunk at %d: %d", off, st)
		}
	}
	st, out = leader.Do("POST", "/database-imports", map[string]any{"uploadId": uid, "database": "cts_copy"}, nil)
	if st != 202 {
		t.Fatalf("import: %d %v", st, out)
	}
	done := leader.WaitTask(clustertest.TaskID(out), 10*time.Minute)
	if done["state"] != "done" {
		t.Fatalf("import task: %v\n%s", done["error"], leader.LogTail(6000))
	}
	// the step that installs the extensions ran, and the copy has the extensions on every server, the rows, and a working trigram index
	for _, n := range c.Nodes {
		for _, ext := range []string{"pg_trgm", "pgcrypto", "citext"} {
			if got := psScalar(t, n, "cts_copy", `SELECT count(*) FROM pg_extension WHERE extname = '`+ext+`'`); got != "1" {
				t.Errorf("node %d: %s in the imported database: %s", n.Index, ext, got)
			}
		}
	}
	if got := psScalar(t, leader, "cts_copy", `SELECT count(*) FROM docs`); got != "90" {
		t.Errorf("rows of the import: %s", got)
	}
	if got := psScalar(t, leader, "cts_copy", `SELECT count(*) > 0 FROM docs WHERE body % 'text number 7'`); got != "true" {
		t.Errorf("a trigram search in the import: %s", got)
	}
	if got := psScalar(t, leader, "cts_copy", `SELECT count(*) FROM docs WHERE who = 'user5'`); got != "1" {
		t.Errorf("a citext comparison in the import: %s", got)
	}
}
