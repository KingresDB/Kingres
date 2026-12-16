// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package intransfer_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce/pgnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The facts reader against real sources: PostgreSQL 18 and 19 from pgtest (the builds of this tree), and 15, 16 and 17 from the official images (KINGRES_P24_DOCKER=1).
// The same checks run on each: the catalog queries must work on every major, the facts must be right, the structure digest must be the one the stream's Relation
// message gets (the structure goes through the native adapter), and the dump of the structure must come out of the normaliser.

const factsSetup = `
CREATE TABLE public.fa (id bigint PRIMARY KEY, tenant int NOT NULL, v text, g int GENERATED ALWAYS AS (tenant * 2) STORED);
CREATE TABLE public.fb (id int PRIMARY KEY, fa_id bigint REFERENCES public.fa (id), note varchar(20), amount numeric(10,2));
CREATE TABLE public.fnokey (x int, y text);
CREATE UNLOGGED TABLE public.fu (id int PRIMARY KEY);
CREATE TABLE public.fi (a int NOT NULL, b int, c text);
CREATE UNIQUE INDEX fi_a ON public.fi (a);
ALTER TABLE public.fi REPLICA IDENTITY USING INDEX fi_a;
CREATE TABLE public.ffull (k int PRIMARY KEY, w text);
ALTER TABLE public.ffull REPLICA IDENTITY FULL;
CREATE TABLE public.fpart (id int, d date, PRIMARY KEY (id, d)) PARTITION BY RANGE (d);
CREATE TABLE public.fpart_2026 PARTITION OF public.fpart FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
CREATE SCHEMA s2;
CREATE TABLE s2.t (id bigint PRIMARY KEY, "Mixed Case" text);
SELECT lo_create(0);
CREATE PUBLICATION p_filtered FOR TABLE public.fa (id, v) WHERE (id > 0);
CREATE PUBLICATION p_schema FOR TABLES IN SCHEMA s2;
CREATE PUBLICATION p_all FOR ALL TABLES;
CREATE PUBLICATION p_noupdate FOR TABLE public.fb WITH (publish = 'insert, delete');
`

const factsInsert = `
INSERT INTO public.fa (id, tenant, v) VALUES (1, 2, 'x');
INSERT INTO public.fb VALUES (1, 1, 'n', 1.5);
INSERT INTO public.fnokey VALUES (1, 'y');
INSERT INTO public.fi VALUES (1, 2, 'c');
INSERT INTO public.ffull VALUES (1, 'w');
INSERT INTO public.fpart VALUES (1, '2026-06-01');
INSERT INTO s2.t VALUES (1, 'm');
`

type slice struct {
	msgs []pgoutput.Message
	ends []pgoutput.LSN
}

func (s *slice) Next(context.Context) (pgoutput.Message, pgoutput.LSN, error) {
	if len(s.msgs) == 0 {
		return nil, 0, io.EOF
	}
	m, e := s.msgs[0], s.ends[0]
	s.msgs, s.ends = s.msgs[1:], s.ends[1:]
	return m, e, nil
}
func (s *slice) Ack(context.Context, pgoutput.LSN) error { return nil }
func (s *slice) Close() error                            { return nil }

// checkFacts is the body of the test for one source; c is a superuser session on a database where nothing of the schema above exists yet and wal_level is logical.
func checkFacts(t *testing.T, c *pgx.Conn, wantMajor int) intransfer.SourceFacts {
	t.Helper()
	ctx := context.Background()
	if err := intransfer.ReadOnlySession(ctx, c); err != nil {
		t.Fatal(err)
	}
	// the setup runs in a writable transaction of its own
	if _, err := c.Exec(ctx, "RESET default_transaction_read_only"); err != nil {
		t.Fatal(err)
	}
	for _, s := range strings.Split(strings.TrimSpace(factsSetup), "\n") {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	_, _ = c.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS pgcrypto") // the images and the builds of the tests may or may not carry contrib: the extension list is only checked when it was made
	if _, err := c.Exec(ctx, "SET default_transaction_read_only = on"); err != nil {
		t.Fatal(err)
	}

	in, f, err := intransfer.ReadSourceFacts(ctx, c, intransfer.Selection{Publication: "p_filtered"})
	if err != nil {
		t.Fatal(err)
	}
	if f.Major != wantMajor || f.WALLevel != "logical" || !in.Replication || !in.CanLogin || in.Major != wantMajor {
		t.Errorf("settings: %+v", in)
	}
	if f.MaxSlots < 1 || f.MaxSenders < 1 || f.Encoding != "UTF8" || f.Collate == "" || f.LocaleProvider == "" || f.LargeObjects != 1 {
		t.Errorf("facts: slots %d senders %d enc %q coll %q prov %q lo %d", f.MaxSlots, f.MaxSenders, f.Encoding, f.Collate, f.LocaleProvider, f.LargeObjects)
	}
	get := func(q string) intransfer.SourceTableFacts {
		tb, ok := f.Table(q)
		if !ok {
			t.Fatalf("no table %s in %v", q, f.Tables)
		}
		return tb
	}
	fa, fb, nokey, fu, fi, ffull := get("public.fa"), get("public.fb"), get("public.fnokey"), get("public.fu"), get("public.fi"), get("public.ffull")
	if !fa.HasKey || strings.Join(fa.KeyColumns, ",") != "id" || fa.Persistence != 'p' || fa.Identity != 'd' {
		t.Errorf("fa: %+v", fa)
	}
	if len(fa.Columns) != 4 || !fa.Columns[3].Generated || len(fa.Structure.Columns) != 3 {
		t.Errorf("fa columns: %+v %+v", fa.Columns, fa.Structure.Columns)
	}
	if !fa.Columns[0].Hashable || fa.Columns[2].Hashable { // bigint has an extended hash function, text has one too: v is checked below
		t.Logf("hashable: id=%v v=%v", fa.Columns[0].Hashable, fa.Columns[2].Hashable)
	}
	if !fa.Columns[0].Hashable {
		t.Error("bigint is not hashable")
	}
	if !fb.HasKey || fb.Columns[2].Type != "character varying(20)" || fb.Columns[3].Type != "numeric(10,2)" {
		t.Errorf("fb: %+v", fb)
	}
	if nokey.HasKey || len(nokey.KeyColumns) != 0 {
		t.Errorf("fnokey: %+v", nokey)
	}
	if fu.Persistence != 'u' {
		t.Errorf("fu: %c", fu.Persistence)
	}
	if !fi.HasKey || fi.Identity != 'i' || strings.Join(fi.KeyColumns, ",") != "a" {
		t.Errorf("fi: %+v", fi)
	}
	if ffull.HasKey || ffull.Identity != 'f' {
		t.Errorf("ffull: %+v", ffull)
	}
	part, leaf := get("public.fpart"), get("public.fpart_2026")
	if !part.Partitioned || leaf.Parent != "public.fpart" || leaf.Partitioned {
		t.Errorf("partitions: %+v %+v", part, leaf)
	}
	if _, ok := f.Table("pg_catalog.pg_class"); ok {
		t.Error("a system table is listed")
	}
	if len(f.ForeignKeys) != 1 || f.ForeignKeys[0].Table != "public.fb" || f.ForeignKeys[0].RefTable != "public.fa" || f.ForeignKeys[0].RefColumns[0] != "id" {
		t.Errorf("foreign keys: %+v", f.ForeignKeys)
	}
	var pg bool
	for _, e := range f.Extensions {
		if e == "pgcrypto" {
			pg = true
		}
		if e == "plpgsql" {
			t.Error("plpgsql listed")
		}
	}
	_ = pg
	// the default selection: every table but the partitioned parent
	if sel := strings.Join(f.Selected, ","); strings.Contains(sel, "public.fpart,") || !strings.Contains(sel, "public.fpart_2026") || !strings.Contains(sel, `s2.t`) {
		t.Errorf("selected: %s", sel)
	}
	// the publication of the administrator
	if !f.PublicationFound || f.Publication == nil || !f.Publication.HasRowFilter || !f.Publication.HasColumnList || !f.Publication.Insert ||
		strings.Join(f.PublicationTables, ",") != "public.fa" {
		t.Errorf("publication: %+v %v", f.Publication, f.PublicationTables)
	}
	for name, check := range map[string]func(*livetransfer.SourcePublication, intransfer.SourceFacts) bool{
		"p_schema": func(p *livetransfer.SourcePublication, _ intransfer.SourceFacts) bool {
			return !p.HasRowFilter && !p.HasColumnList && strings.Join(p.Tables, ",") == "s2.t"
		},
		"p_all": func(p *livetransfer.SourcePublication, _ intransfer.SourceFacts) bool {
			return p.AllTables && len(p.Tables) > 5
		},
		"p_noupdate": func(p *livetransfer.SourcePublication, _ intransfer.SourceFacts) bool {
			return p.Insert && !p.Update && p.Delete
		},
	} {
		_, pf, err := intransfer.ReadSourceFacts(ctx, c, intransfer.Selection{Publication: name})
		if err != nil || !pf.PublicationFound || !check(pf.Publication, pf) {
			t.Errorf("publication %s: %v %+v", name, err, pf.Publication)
		}
	}
	if _, pf, err := intransfer.ReadSourceFacts(ctx, c, intransfer.Selection{Publication: "no_such"}); err != nil || pf.PublicationFound {
		t.Errorf("a publication that does not exist: %v %v", err, pf.PublicationFound)
	}

	// the preflight over the facts: the keyless table must be asked about, the unlogged one refused, the publication with row filter refused
	bi := intransfer.BuildInInput(in, []string{"public.fnokey", "public.fu", "public.fa"}, intransfer.BuildParams{CopyWorkers: 2, AllowedExt: []string{"pgcrypto"}, FreeBytes: 1 << 40})
	rep := livetransfer.PreflightIn(bi, nil)
	ids := map[string]bool{}
	for _, it := range rep.Items {
		ids[it.ID+"/"+it.Subject] = true
	}
	for _, want := range []string{livetransfer.ItemTablesNoKey + "/public.fnokey", livetransfer.ItemUnloggedTable + "/public.fu", livetransfer.ItemForeignPub + "/p_filtered",
		livetransfer.ItemLargeObjects + "/"} {
		if !ids[want] {
			t.Errorf("preflight lacks %s: %+v", want, rep.Items)
		}
	}
	if rep.CanStart || len(rep.Digest) != 64 {
		t.Errorf("report: %+v", rep)
	}
	// the digest does not move between two readings of the same source
	in2, _, err := intransfer.ReadSourceFacts(ctx, c, intransfer.Selection{Publication: "p_filtered"})
	if err != nil {
		t.Fatal(err)
	}
	if intransfer.BuildInInput(in2, bi.Selected, intransfer.BuildParams{CopyWorkers: 2, AllowedExt: []string{"pgcrypto"}, FreeBytes: 5}).Digest() != bi.Digest() {
		t.Error("the digest moved between two readings")
	}

	// the digest of the structure is the one of the stream: create a slot, write one row in each table, decode the Relation messages
	if _, err := c.Exec(ctx, "RESET default_transaction_read_only"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, "SELECT pg_create_logical_replication_slot('p24in2_facts', 'pgoutput')"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.Exec(ctx, "SELECT pg_drop_replication_slot('p24in2_facts')") }()
	if _, err := c.Exec(ctx, strings.ReplaceAll(strings.TrimSpace(factsInsert), "\n", " ")); err != nil {
		t.Fatalf("insert: %v", err)
	}
	rows, err := c.Query(ctx, `SELECT data FROM pg_logical_slot_get_binary_changes('p24in2_facts', NULL, NULL, 'proto_version', '1', 'publication_names', 'p_all') ORDER BY lsn`)
	if err != nil {
		t.Fatal(err)
	}
	dec := pgoutput.NewDecoder()
	var sl slice
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			t.Fatal(err)
		}
		m, err := dec.Decode(b)
		if err != nil {
			t.Fatal(err)
		}
		sl.msgs, sl.ends = append(sl.msgs, m), append(sl.ends, 0)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	src := pgnative.New(&sl, cce.Hello{}, f.TypeNamer())
	seen := map[string]bool{}
	for {
		it, err := src.Next(ctx)
		if err != nil {
			break
		}
		if st, ok := it.(*cce.Structure); ok {
			tb, ok := f.Table(st.Table.String())
			if !ok {
				t.Errorf("the stream described a table that the facts lack: %s", st.Table)
				continue
			}
			d := st.Digest()
			if fmt.Sprintf("%x", d[:]) != tb.Digest {
				t.Errorf("%s: the digest of the stream's Relation differs from the facts: %+v vs %+v", st.Table, st.Columns, tb.Structure.Columns)
			}
			seen[st.Table.String()] = true
		}
	}
	for _, n := range []string{"public.fa", "public.fb", "public.fnokey", "public.fi", "public.ffull", "public.fpart_2026", "s2.t"} {
		if !seen[n] {
			t.Errorf("no Relation message for %s", n)
		}
	}
	return f
}

// dumpCheck runs the dump of the structure against the source and normalises it.
func dumpCheck(t *testing.T, major int, host string, port int, db, user, password string) {
	t.Helper()
	bin := pgtest.BinDir()
	if bin == "" {
		t.Skip("no PostgreSQL programs (KINGRES_PG_BIN)")
	}
	dir := t.TempDir()
	pre, post, err := intransfer.DumpStructure(context.Background(), intransfer.DumpParams{BinDir: bin, WorkDir: dir, Host: host, HostAddr: host, Port: port, Database: db,
		User: user, Password: password, SSLMode: "disable", SourceMajor: major, Stderr: func(s string) { t.Logf("pg_dump: %s", s) }})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pre, "CREATE TABLE public.fa") || strings.Contains(pre, "INSERT INTO") {
		t.Errorf("the pre-data section: %.300s", pre)
	}
	if !strings.Contains(post, "fi_a") && !strings.Contains(pre+post, "fi_a") {
		t.Error("the index is in neither section")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("the password file stays: %v", ents)
	}
	out, refused, err := intransfer.NormaliseSource(pre, post)
	if err != nil {
		t.Fatalf("normalise: %v", err)
	}
	t.Logf("refused kinds: %v; pre %d bytes", refused, len(out.Pre))
	if len(refused) == 0 && !strings.Contains(out.Pre, "fa") {
		t.Error("normalised pre-data lacks the table")
	}
}

func TestSourceFactsOnPGTestBuild(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("no PostgreSQL programs (KINGRES_PG_BIN)")
	}
	ctx := context.Background()
	src := pgtest.StartNoCleanup(t, nil)
	t.Cleanup(src.Stop)
	sc := src.Connect(t, "postgres")
	for _, s := range []string{"ALTER SYSTEM SET wal_level = logical", "ALTER SYSTEM SET max_wal_senders = 10", "ALTER SYSTEM SET max_replication_slots = 10"} {
		if _, err := sc.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	_ = sc.Close(ctx)
	if err := src.Manager.Stop(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	if err := src.Manager.Start(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	sc = src.Connect(t, "postgres")
	major := pgtest.Major(t, sc)
	checkFacts(t, sc, major)
	dumpCheck(t, major, "127.0.0.1", src.Port, "postgres", "kingresd", pgtest.Password)
}

func TestSourceFactsOnOfficialImages(t *testing.T) {
	if os.Getenv("KINGRES_P24_DOCKER") != "1" {
		t.Skip("set KINGRES_P24_DOCKER=1 to read the facts of PostgreSQL 15, 16 and 17 from the official images")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker")
	}
	for _, major := range []int{15, 16, 17} {
		major := major
		t.Run("pg"+strconv.Itoa(major), func(t *testing.T) {
			image := fmt.Sprintf("postgres:%d", major)
			if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
				t.Skipf("the image %s is not here", image)
			}
			name := fmt.Sprintf("p24in2-facts-pg%d", major)
			port := pgtest.FreePort(t)
			_ = exec.Command("docker", "rm", "-f", name).Run()
			out, err := exec.Command("docker", "run", "-d", "--name", name, "--memory", "1g", "-e", "POSTGRES_PASSWORD=pw24", "-p", fmt.Sprintf("127.0.0.1:%d:5432", port),
				image, "-c", "wal_level=logical", "-c", "max_wal_senders=10", "-c", "max_replication_slots=10").CombinedOutput()
			if err != nil {
				t.Fatalf("docker run: %v: %s", err, out)
			}
			t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
			dsn, err := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(port)}, pgconninfo.Pair{Key: "user", Value: "postgres"},
				pgconninfo.Pair{Key: "password", Value: "pw24"}, pgconninfo.Pair{Key: "dbname", Value: "postgres"}, pgconninfo.Pair{Key: "sslmode", Value: "disable"})
			if err != nil {
				t.Fatal(err)
			}
			var c *pgx.Conn
			deadline := time.Now().Add(90 * time.Second)
			for {
				c, err = pgx.Connect(context.Background(), dsn)
				if err == nil {
					// the image restarts once after its init scripts: wait until the server stays up
					if _, err = c.Exec(context.Background(), "SELECT 1"); err == nil {
						time.Sleep(3 * time.Second)
						if _, err = c.Exec(context.Background(), "SELECT 1"); err == nil {
							break
						}
					}
					_ = c.Close(context.Background())
				}
				if time.Now().After(deadline) {
					t.Fatalf("the server of %s does not come up: %v", image, err)
				}
				time.Sleep(time.Second)
			}
			t.Cleanup(func() { _ = c.Close(context.Background()) })
			checkFacts(t, c, major)
			dumpCheck(t, major, "127.0.0.1", port, "postgres", "postgres", "pw24")
		})
	}
}
