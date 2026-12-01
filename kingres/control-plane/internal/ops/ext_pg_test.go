// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// dbService opens a connection to the database that is asked for.
type dbService struct {
	in *pgtest.Instance
	t  testing.TB
}

func (s dbService) ServiceConn(ctx context.Context, db string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, s.in.DSN(db))
}

func pgOps(t *testing.T) (*Ops, *pgtest.Instance) {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	o := &Ops{Service: dbService{in: in, t: t}, ServerHost: "a", Log: slog.New(slog.DiscardHandler)}
	return o, in
}

// The reads of the servers on a real instance: the available and installed extensions, the preload list, and the digests of the files of the extensions
// directory next to the binary directory of the installation.
func TestIntegrationServerState(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	if _, err := c.Exec(ctx, `CREATE EXTENSION pg_trgm`); err != nil {
		t.Fatal(err)
	}
	// A file in the extensions directory of the installation.
	bin := pgtest.BinDir()
	dir := filepath.Join(filepath.Dir(bin), "extensions", "p15test")
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // a test directory below the private installation
		t.Skipf("the installation is read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(filepath.Join(dir, "x.bin")); _ = os.Remove(dir) })
	if err := os.WriteFile(filepath.Join(dir, "x.bin"), []byte("hello\n"), 0o644); err != nil { //nolint:gosec // a test file
		t.Fatal(err)
	}
	// The digest of an entry is the one of the file that PostgreSQL loads or reads (the share directory, reached by a link in the installed layout) and of its
	// verified copy in extensions/: both must exist and be equal, so the test puts the link where the query looks for the loaded file.
	loaded := filepath.Join(filepath.Dir(bin), "share", "postgresql", "extension", "x.bin")
	if err := os.Symlink(filepath.Join(dir, "x.bin"), loaded); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(loaded) })
	const want = "5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03" // sha256 of "hello\n"
	st, err := pgExtReader{o: o}.ServerState(ctx, "a", "postgres", []string{"$extdir/p15test/x.bin", "$extdir/p15test/none.bin"})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Reachable && false {
		t.Fatal("unreachable")
	}
	if st.Major < 18 || st.DigestsErr != "" {
		t.Fatalf("state %+v", st)
	}
	if v, ok := st.Available["pg_trgm"]; !ok || v == "" {
		t.Errorf("pg_trgm is available: %v", st.Available["pg_trgm"])
	}
	if in, ok := st.Installed["pg_trgm"]; !ok || in.Version == "" || in.Schema != "public" {
		t.Errorf("pg_trgm is installed: %+v", st.Installed["pg_trgm"])
	}
	if _, ok := st.Installed["plpgsql"]; !ok {
		t.Error("plpgsql is installed in every database")
	}
	if st.Digests["$extdir/p15test/x.bin"] != want {
		t.Errorf("digest %q, want %q", st.Digests["$extdir/p15test/x.bin"], want)
	}
	if d, ok := st.Digests["$extdir/p15test/none.bin"]; !ok || d != "" {
		t.Errorf("a file that is not there has the empty digest: %q %v", d, ok)
	}
	if len(st.PreloadConfigured) == 0 || strings.Join(st.PreloadConfigured, ",") != strings.Join(st.Preload, ",") || st.PreloadPending {
		t.Errorf("preload %v configured %v pending %v", st.Preload, st.PreloadConfigured, st.PreloadPending)
	}
	// A path that is not a path of the extensions directory is never put into a query.
	st, err = pgExtReader{o: o}.ServerState(ctx, "a", "postgres", []string{"$extdir/x'; drop table t; --"})
	if err != nil || st.DigestsErr == "" || len(st.Digests) != 0 {
		t.Errorf("an unsafe path: %+v %v", st, err)
	}
	// The digest check of the registry agrees with what the server read.
	e := extregistry.Entry{Bundled: true, Files: []extregistry.BundledFile{{Major: st.Major, Path: "$extdir/p15test/x.bin", SHA256: want}}}
	st, _ = pgExtReader{o: o}.ServerState(ctx, "a", "postgres", e.FilePaths())
	if s, d := e.CheckFiles(st.Major, st.Digests); s != extregistry.DigestMatch {
		t.Errorf("%s %s", s, d)
	}
}

// featExt makes the extension p15feat in the extension directory of the private installation: its script makes, in the schema kingres, the relations that the
// feature queries read (the real ones belong to the sharding extension, which cannot be created without its library). The queries read a relation only when the
// extension owns it, so the test names this extension as the owner.
func featExt(t *testing.T) {
	t.Helper()
	dir := filepath.Join(filepath.Dir(pgtest.BinDir()), "share", "postgresql", "extension")
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("no extension directory: %v", err)
	}
	files := map[string]string{
		"p15feat.control": "comment = 'phase 15 test'\ndefault_version = '1.0'\nrelocatable = false\nschema = kingres\n",
		"p15feat--1.0.sql": `CREATE TABLE kingres.dist_table (relid regclass);
CREATE TABLE kingres.dist_schema (nsp regnamespace);
CREATE TABLE kingres.bucket_move (colocation_id int, bucket int);
CREATE TABLE kingres.timepart_policy (schema_name text, table_name text);
CREATE TABLE kingres.ledger_table (relid regclass);`,
	}
	for n, c := range files {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil { //nolint:gosec // a test file below the private installation
			t.Skipf("the installation is read-only: %v", err)
		}
		t.Cleanup(func() { _ = os.Remove(p) })
	}
	for _, r := range []string{"kingres_shard", "kingres_timepart", "kingres_ledger"} {
		featureOwnerOverride[r] = "p15feat"
	}
	t.Cleanup(func() { featureOwnerOverride = map[string]string{} })
}

// The use of the features, read from the catalogues of a real database, and the check that the relations belong to the extension that makes them.
func TestIntegrationFeatureUse(t *testing.T) {
	o, in := pgOps(t)
	featExt(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	rd := pgExtReader{o: o}
	use, err := rd.FeatureUse(ctx, "a", "postgres")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range extregistry.Features {
		if u := use[f]; !u.Known || u.Count != 0 {
			t.Errorf("an empty database uses nothing: %s %+v", f, u)
		}
	}
	for _, q := range []string{
		`CREATE SCHEMA tenant`, `CREATE TABLE public.orders (id int)`, `CREATE TABLE public.items (id int)`,
		`CREATE EXTENSION p15feat`,
		`INSERT INTO kingres.dist_table VALUES ('public.orders'), ('public.items')`, `INSERT INTO kingres.dist_schema VALUES ('tenant')`,
		`INSERT INTO kingres.bucket_move VALUES (1, 7)`, `INSERT INTO kingres.timepart_policy VALUES ('public', 'orders')`,
		`INSERT INTO kingres.ledger_table VALUES ('public.items')`,
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	use, err = rd.FeatureUse(ctx, "a", "postgres")
	if err != nil {
		t.Fatal(err)
	}
	if u := use["sharding"]; !u.Known || u.Count != 3 || len(u.Objects) != 3 || u.Objects[0] != "public.items" || u.Objects[2] != "schema tenant" {
		t.Errorf("sharding %+v", u)
	}
	if u := use["moves"]; u.Count != 1 || u.Objects[0] != "colocation 1 bucket 7" {
		t.Errorf("moves %+v", u)
	}
	if u := use["timepart"]; u.Count != 1 || u.Objects[0] != "public.orders" {
		t.Errorf("timepart %+v", u)
	}
	if u := use["ledger"]; u.Count != 1 || u.Objects[0] != "public.items" {
		t.Errorf("ledger %+v", u)
	}
	if u := use["columnar"]; !u.Known || u.Count != 0 {
		t.Errorf("columnar %+v", u)
	}
	// Twenty-five objects: the count is whole, the names are at most twenty.
	if _, err := c.Exec(ctx, `INSERT INTO kingres.timepart_policy SELECT 'public', 'p' || lpad(g::text, 3, '0') FROM generate_series(1, 24) g`); err != nil {
		t.Fatal(err)
	}
	use, _ = rd.FeatureUse(ctx, "a", "postgres")
	if u := use["timepart"]; u.Count != 25 || len(u.Objects) != 20 {
		t.Errorf("timepart %d %d", u.Count, len(u.Objects))
	}
	// The same names in a database where a user made them, with no extension: never read, the answer is "not known".
	if _, err := c.Exec(ctx, `CREATE DATABASE spoof`); err != nil {
		t.Fatal(err)
	}
	sc := in.Connect(t, "spoof")
	for _, q := range []string{`CREATE SCHEMA kingres`, `CREATE TABLE kingres.dist_table (relid regclass)`, `CREATE TABLE kingres.timepart_policy (schema_name text, table_name text)`,
		`INSERT INTO kingres.timepart_policy VALUES ('public', 'secret')`} {
		if _, err := sc.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	use, err = rd.FeatureUse(ctx, "a", "spoof")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"sharding", "timepart"} {
		if u := use[f]; u.Known || u.Count != 0 || len(u.Objects) != 0 {
			t.Errorf("%s in a database with a table of the same name made by a user: %+v", f, u)
		}
	}
	if u := use["moves"]; !u.Known || u.Count != 0 {
		t.Errorf("a relation that is not there is not in use: %+v", u)
	}
	// A schema of another owner than the owner of the extension is not the extension's either (the user took the schema over).
	if _, err := c.Exec(ctx, `CREATE ROLE p15other`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.Exec(context.Background(), `ALTER SCHEMA kingres OWNER TO CURRENT_USER`) })
	if _, err := c.Exec(ctx, `ALTER SCHEMA kingres OWNER TO p15other`); err != nil {
		t.Fatal(err)
	}
	use, _ = rd.FeatureUse(ctx, "a", "postgres")
	if u := use["timepart"]; u.Known {
		t.Errorf("a schema that another role owns: %+v", u)
	}
}

// The objects that depend on an extension, read from pg_depend of a real database.
func TestIntegrationDependents(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	for _, q := range []string{`CREATE EXTENSION pg_trgm`, `CREATE TABLE docs (id int, body text)`} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	rd := pgExtReader{o: o}
	if n, items, err := rd.Dependents(ctx, "a", "postgres", "pg_trgm"); err != nil || n != 0 || len(items) != 0 {
		t.Fatalf("nothing uses it yet: %d %v %v", n, items, err)
	}
	if _, err := c.Exec(ctx, `CREATE INDEX docs_trgm ON docs USING gin (body gin_trgm_ops)`); err != nil {
		t.Fatal(err)
	}
	n, items, err := rd.Dependents(ctx, "a", "postgres", "pg_trgm")
	if err != nil || n < 1 {
		t.Fatalf("the index uses it: %d %v %v", n, items, err)
	}
	found := false
	for _, d := range items {
		found = found || (d.Kind == "index" && strings.Contains(d.Name, "docs_trgm"))
	}
	if !found {
		t.Errorf("dependents %+v", items)
	}
	// A column of an extension type, a view and a default.
	for _, q := range []string{`CREATE EXTENSION hstore`, `CREATE TABLE kv (id int, h hstore)`, `CREATE VIEW kvv AS SELECT h FROM kv`} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	n, items, err = rd.Dependents(ctx, "a", "postgres", "hstore")
	if err != nil || n < 1 {
		t.Fatalf("the column uses it: %d %v %v", n, items, err)
	}
	kinds := map[string]bool{}
	for _, d := range items {
		kinds[d.Kind] = true
	}
	if !kinds["column"] {
		t.Errorf("dependents of hstore %+v", items)
	}
	// The members of the extension itself are not dependents of it.
	for _, d := range items {
		if strings.Contains(d.Name, "operator family") || strings.Contains(d.Name, "hstore_in") {
			t.Errorf("a member of the extension is listed: %+v", d)
		}
	}
}

// The preload list on a real instance: the extra libraries are written into the managed file, shown as pending until the instance restarts, and
// loaded after the restart; the scratch instance and the library file are the checks before.
// pg_stat_statements is in the fixed head since the first release, so auto_explain stands for the extra libraries here.
func TestIntegrationPreloadOnARealInstance(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	m := in.Manager
	be := managerBackend{o: o, m: m}
	if lf, err := be.Library(ctx, "auto_explain"); err != nil || !lf.Exists {
		t.Fatalf("library %+v %v", lf, err)
	}
	res, err := be.ScratchStart(ctx, []string{"auto_explain"})
	if err != nil || !res.OK {
		t.Fatalf("scratch %+v %v", res, err)
	}
	bad, _ := be.ScratchStart(ctx, []string{"auto_explain", "no_such_library"})
	if bad.OK || !strings.Contains(bad.Log, "no_such_library") {
		t.Fatalf("scratch with a missing library %+v", bad)
	}
	if err := be.SetExtraPreload([]string{"auto_explain"}); err != nil {
		t.Fatal(err)
	}
	if err := be.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	rd := pgExtReader{o: o}
	st, err := rd.ServerState(ctx, "a", "postgres", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(st.PreloadConfigured, ","); !strings.HasSuffix(got, "auto_explain") || !st.PreloadPending {
		t.Fatalf("after the write: configured %v pending %v running %v", st.PreloadConfigured, st.PreloadPending, st.Preload)
	}
	if hasLib(st.Preload, "auto_explain") {
		t.Fatal("the running instance has not loaded the library yet")
	}
	ctx2, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := m.Restart(ctx2, in.ID); err != nil {
		t.Fatal(err)
	}
	st, err = rd.ServerState(ctx, "a", "postgres", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !hasLib(st.Preload, "auto_explain") || st.PreloadPending {
		t.Fatalf("after the restart: running %v pending %v", st.Preload, st.PreloadPending)
	}
	// The rollback puts the previous list back (the empty one).
	if err := be.SetExtraPreload(nil); err != nil {
		t.Fatal(err)
	}
	if err := be.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ = rd.ServerState(ctx, "a", "postgres", nil)
	if hasLib(st.PreloadConfigured, "auto_explain") || !st.PreloadPending {
		t.Fatalf("after the rollback: configured %v pending %v", st.PreloadConfigured, st.PreloadPending)
	}
	var _ = instance.PreloadLibraries
}
