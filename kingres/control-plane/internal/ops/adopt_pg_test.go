// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The adoption of an existing database on real instances (issue 59, ADR 0070): two PostgreSQL instances stand for two servers, "a" (the leader, the primary of the
// map group) with the system database, and "b", which is reached through a fake fanout that calls the operations of its Ops.

type adoptFan struct{ peer *Ops }

func (f adoptFan) Others(context.Context) ([]OtherServer, error) {
	return []OtherServer{{ID: "b"}}, nil
}

func (f adoptFan) Apply(ctx context.Context, _, kind string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return f.peer.ApplyLocal(ctx, kind, raw)
}

func (f adoptFan) Register(context.Context, string, OtherServer) error { return nil }

func (f adoptFan) InspectDatabase(ctx context.Context, _ string, req DatabaseInspectRequest) (DatabaseInspection, error) {
	return f.peer.InspectDatabaseLocal(ctx, req)
}

type adoptEnv struct {
	o, peer *Ops
	a, b    *pgx.Conn // the postgres database of each instance
	sys     *pgx.Conn
	eng     *task.Engine
}

func newAdoptEnv(t *testing.T) *adoptEnv {
	t.Helper()
	o, in := pgOps(t)
	pin := pgtest.Start(t, nil)
	peer := &Ops{Service: dbService{in: pin, t: t}, ServerHost: "b", Log: slog.New(slog.DiscardHandler)}
	ctx := context.Background()
	a, b := in.Connect(t, "postgres"), pin.Connect(t, "postgres")
	if _, err := a.Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*pgx.Conn{a, b} {
		for _, s := range []string{`CREATE ROLE app LOGIN`, `CREATE ROLE other LOGIN`, `CREATE ROLE adm LOGIN SUPERUSER`} {
			if _, err := c.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	o.Roles = roleActor{in: in}
	o.Fanout = adoptFan{peer: peer}
	clk := &testClock{t: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)}
	e, err := task.NewEngine(task.NewMemStoreClock(clk.Now), o.Definitions(), task.Options{Holder: "A", Now: clk.Now, Lease: 30 * time.Second, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	o.SetEngine(e)
	return &adoptEnv{o: o, peer: peer, a: a, b: b, sys: sys, eng: e}
}

// sqlMade makes a database as SQL does: on the instance of "a" only, with a table and two rows, owned by app.
func (e *adoptEnv) sqlMade(t *testing.T, name string) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	if _, err := e.a.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s OWNER app", name)); err != nil {
		t.Fatal(err)
	}
	c, err := pgx.Connect(ctx, e.o.Service.(dbService).in.DSN(name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	for _, s := range []string{`CREATE TABLE lg (id int PRIMARY KEY, v text)`, `INSERT INTO lg VALUES (1, 'a'), (2, 'b')`} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func (e *adoptEnv) run(t *testing.T, name string, req api.AdoptDatabaseRequest) task.Task {
	t.Helper()
	ctx := context.Background()
	in, _, err := e.o.PrepareAdoptDatabase(ctx, "adm", name, req)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	tk, err := e.eng.Submit(ctx, KindDatabaseAdopt, task.Subject{Type: "database", ID: name}, in, "adm")
	if err != nil {
		t.Fatal(err)
	}
	_ = e.eng.RunNow(ctx, tk.ID, nil)
	got, err := e.eng.Get(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (e *adoptEnv) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.sys.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func refusedWith(t *testing.T, err error, code string) {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.AdoptionRefused || p.Status != 409 {
		t.Fatalf("want 409 adoption_refused, got %v", err)
	}
	checks, _ := p.Checks.([]api.AdoptionCheck)
	for _, c := range checks {
		if c.Code == code {
			return
		}
	}
	t.Fatalf("no check %s in %+v", code, checks)
}

func (e *adoptEnv) existsOnPeer(t *testing.T, name string) bool {
	t.Helper()
	var ok bool
	if err := e.b.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// A database that SQL made is adopted: the registry row and the record are written, the data is untouched, no extension is installed, and NO DATABASE IS CREATED
// ON THE OTHER SERVER (the review's blocking fix). Afterwards the operations that read the row work, and a second adoption is refused.
func TestIntegrationAdoptionRegistersADatabaseAndCreatesNothingElsewhere(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	c := e.sqlMade(t, "kexp")

	// before: the operations of the issue answer 409 with the sentence that points to the adoption
	if _, err := e.o.PrepareApproximateAggregates(ctx, "adm", "kexp", api.ApproximateAggregatesRequest{Enabled: true, CountDistinct: "approximate"}); err == nil || !strings.Contains(err.Error(), "adopt it") {
		t.Fatalf("approximate aggregates before the adoption: %v", err)
	}
	if err := e.o.UpdateDatabase(ctx, "adm", "kexp", api.DatabaseUpdateRequest{Replication: &api.ReplicationInput{Durability: "syncApply"}}); err == nil || !strings.Contains(err.Error(), "adopt it") {
		t.Fatalf("updateDatabase before the adoption: %v", err)
	}
	un, err := e.o.ListUnmanagedDatabases(ctx)
	if err != nil || len(un.Items) != 1 || un.Items[0].Name != "kexp" || !un.Items[0].Adoptable || un.Items[0].Owner != "app" {
		t.Fatalf("unmanaged: %+v %v", un, err)
	}
	pf, err := e.o.GetDatabaseAdoption(ctx, "kexp")
	if err != nil || !pf.Adoptable || len(pf.Detected.MissingOn) != 1 || pf.Detected.MissingOn[0] != "b" || pf.Detected.Owner != "app" || pf.Detected.Ledger.Present {
		t.Fatalf("preflight: %+v %v", pf, err)
	}

	// the typed name is required
	if _, _, err := e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexo"}); err == nil {
		t.Fatal("a wrong confirmation was accepted")
	}

	tk := e.run(t, "kexp", api.AdoptDatabaseRequest{Confirm: "kexp"})
	if tk.State != task.Done {
		t.Fatalf("task %s: %+v", tk.State, tk.Error)
	}
	var steps []string
	for _, s := range tk.Steps {
		steps = append(steps, s.Name)
	}
	if got := strings.Join(steps, "|"); got != "Check the database again|Register the database" {
		t.Errorf("steps %s: nothing was asked, so nothing but the check and the registration runs", got)
	}

	// the rows
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_setting WHERE database_name = 'kexp' AND NOT sharding_enabled AND ledger_mode = 'off' AND durability = 'sync' AND created_by = 'adm' AND bucket_count IS NULL`); n != 1 {
		t.Errorf("the registry row: %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_adoption WHERE database_name = 'kexp' AND adopted_by = 'adm' AND task_id = $1 AND owner_before = 'app' AND owner_after = 'app' AND ledger_chain_id IS NULL AND jsonb_array_length(preflight) > 0`, tk.ID); n != 1 {
		t.Errorf("the adoption record: %d", n)
	}
	// nothing else: the data, the extensions, and no database on the other server
	var rows int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM lg`).Scan(&rows); err != nil || rows != 2 {
		t.Errorf("the data: %d %v", rows, err)
	}
	var ext int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_extension WHERE extname <> 'plpgsql'`).Scan(&ext); err != nil || ext != 0 {
		t.Errorf("extensions were installed: %d %v", ext, err)
	}
	if e.existsOnPeer(t, "kexp") {
		t.Fatal("the adoption created the database on the other server")
	}
	var owner string
	if err := e.a.QueryRow(ctx, `SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = 'kexp'`).Scan(&owner); err != nil || owner != "app" {
		t.Errorf("owner %q %v", owner, err)
	}

	// after: the operations that read the row work, the listing is empty and the database is managed
	if _, err := e.o.PrepareApproximateAggregates(ctx, "adm", "kexp", api.ApproximateAggregatesRequest{Enabled: true, CountDistinct: "approximate"}); err != nil && strings.Contains(err.Error(), "adopt it") {
		t.Errorf("approximate aggregates after the adoption: %v", err)
	}
	if err := e.o.UpdateDatabase(ctx, "adm", "kexp", api.DatabaseUpdateRequest{Replication: &api.ReplicationInput{Durability: "syncApply"}}); err != nil {
		t.Errorf("updateDatabase after the adoption: %v", err)
	}
	if un, _ := e.o.ListUnmanagedDatabases(ctx); len(un.Items) != 0 {
		t.Errorf("unmanaged after: %+v", un)
	}
	_, err = e.o.GetDatabaseAdoption(ctx, "kexp")
	refusedWith(t, err, checkAlreadyManaged)
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp"})
	refusedWith(t, err, checkAlreadyManaged)
}

// Every step of the task can be run again: the registration twice leaves one row of each, and a registration that finds other settings fails.
func TestIntegrationAdoptionStepsCanBeRepeated(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	e.sqlMade(t, "kexp")
	tk := e.run(t, "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", Replication: &api.AdoptReplication{Durability: "async"}})
	if tk.State != task.Done {
		t.Fatalf("task %s: %+v", tk.State, tk.Error)
	}
	env := &task.Env{Task: tk}
	for _, run := range []func(context.Context, *task.Env) error{e.o.stepAdoptRegister, e.o.stepAdoptDurability, e.o.stepAdoptRegister} {
		if err := run(ctx, env); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_setting WHERE database_name = 'kexp' AND durability = 'async'`); n != 1 {
		t.Errorf("setting rows: %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_adoption`); n != 1 {
		t.Errorf("adoption rows: %d", n)
	}
	// settings that are not the request's: a refusal, never a silent overwrite
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.database_setting SET durability = 'sync' WHERE database_name = 'kexp'`); err != nil {
		t.Fatal(err)
	}
	if err := e.o.stepAdoptRegister(ctx, env); err == nil {
		t.Error("a registration over other settings succeeded")
	}
}

// The ledger is installed only on request; the chain starts then (a new identity), no table is put under ledger control, and the chain is recorded.
func TestIntegrationAdoptionInstallsTheLedgerOnlyOnRequest(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	c := e.sqlMade(t, "kexp")
	tk := e.run(t, "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", Ledger: &api.AdoptLedger{Mode: "optIn", DigestIntervalSeconds: 600}})
	if tk.State != task.Done {
		t.Fatalf("task %s: %+v", tk.State, tk.Error)
	}
	var ext, tables int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_extension WHERE extname = 'kingres_ledger'`).Scan(&ext); err != nil || ext != 1 {
		t.Fatalf("the ledger is not installed: %d %v", ext, err)
	}
	if err := c.QueryRow(ctx, `SELECT count(*) FROM kingres.ledger_table WHERE relid = 'public.lg'::regclass`).Scan(&tables); err != nil || tables != 0 {
		t.Errorf("a table was put under ledger control by the adoption: %d %v", tables, err)
	}
	for _, e := range []string{"kingres_columnar", "kingres_timepart", "kingres_shard", "pg_stat_statements"} {
		var n int
		if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_extension WHERE extname = $1`, e).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s was installed by the adoption", e)
		}
	}
	var chain string
	if err := c.QueryRow(ctx, `SELECT encode(chain_id, 'hex') FROM kingres.ledger_chain`).Scan(&chain); err != nil || len(chain) != 64 {
		t.Fatalf("chain %q %v", chain, err)
	}
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_adoption WHERE database_name = 'kexp' AND encode(ledger_chain_id, 'hex') = $1`, chain); n != 1 {
		t.Errorf("the chain was not recorded")
	}
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_setting WHERE database_name = 'kexp' AND ledger_mode = 'optIn' AND ledger_digest_interval = 600`); n != 1 {
		t.Errorf("the mode was not recorded")
	}
	if e.existsOnPeer(t, "kexp") {
		t.Fatal("a database was created on the other server")
	}
}

// Q59-1: a database that already has the ledger is adopted with its own chain, which is never replaced, and only with optIn.
func TestIntegrationAdoptionKeepsTheChainOfALedgerThatIsThere(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	c := e.sqlMade(t, "kexp")
	if _, err := c.Exec(ctx, `CREATE EXTENSION kingres_ledger`); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := c.QueryRow(ctx, `SELECT encode(chain_id, 'hex') FROM kingres.ledger_chain`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	pf, err := e.o.GetDatabaseAdoption(ctx, "kexp")
	if err != nil || !pf.Adoptable || !pf.Detected.Ledger.Present || pf.Detected.Ledger.ChainID == nil || *pf.Detected.Ledger.ChainID != before {
		t.Fatalf("preflight %+v %v", pf, err)
	}
	// without optIn: refused, the extension cannot be removed
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp"})
	refusedWith(t, err, checkLedgerNeedsOptIn)
	tk := e.run(t, "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", Ledger: &api.AdoptLedger{Mode: "optIn"}})
	if tk.State != task.Done {
		t.Fatalf("task %s: %+v", tk.State, tk.Error)
	}
	for _, s := range tk.Steps {
		if strings.Contains(s.Name, "ledger") {
			t.Errorf("the ledger was installed again: %s", s.Name)
		}
	}
	var after string
	if err := c.QueryRow(ctx, `SELECT encode(chain_id, 'hex') FROM kingres.ledger_chain`).Scan(&after); err != nil || after != before {
		t.Errorf("the chain changed: %s -> %s %v", before, after, err)
	}
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_adoption WHERE encode(ledger_chain_id, 'hex') = $1`, before); n != 1 {
		t.Errorf("the kept chain was not recorded")
	}
}

// A copy of a database that has a ledger has the same chain identity: it is refused (the attestations of one would be valid in the other).
func TestIntegrationAdoptionRefusesALedgerChainThatAnotherDatabaseHas(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	c := e.sqlMade(t, "src")
	if _, err := c.Exec(ctx, `CREATE EXTENSION kingres_ledger`); err != nil {
		t.Fatal(err)
	}
	_ = c.Close(ctx)
	if _, err := e.a.Exec(ctx, `CREATE DATABASE cpy TEMPLATE src OWNER app`); err != nil {
		t.Fatal(err)
	}
	_, err := e.o.GetDatabaseAdoption(ctx, "cpy")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "cpy", api.AdoptDatabaseRequest{Confirm: "cpy", Ledger: &api.AdoptLedger{Mode: "optIn"}})
	refusedWith(t, err, checkLedgerChainShared)
}

// The name, the private database, the connection rule, the owner, the other server, a failover: refused with the check, and nothing changes.
func TestIntegrationAdoptionRefusals(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()

	// a name that no operation can handle (a capital letter)
	if _, err := e.a.Exec(ctx, `CREATE DATABASE "Shop"`); err != nil {
		t.Fatal(err)
	}
	_, _, err := e.o.PrepareAdoptDatabase(ctx, "adm", "Shop", api.AdoptDatabaseRequest{Confirm: "Shop"})
	refusedWith(t, err, checkNameUnsupported)

	// the private database of a task: the prefix, the marker as the comment, the service role as owner
	if _, err := e.a.Exec(ctx, `CREATE DATABASE kingres_import_77_aabbcc`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.Exec(ctx, `COMMENT ON DATABASE kingres_import_77_aabbcc IS 'kingres-import:77_aabbcc'`); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "kingres_import_77_aabbcc", api.AdoptDatabaseRequest{Confirm: "kingres_import_77_aabbcc"})
	refusedWith(t, err, checkPrivateDatabase)
	un, err := e.o.ListUnmanagedDatabases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range un.Items {
		if strings.HasPrefix(u.Name, "kingres_import_") {
			t.Errorf("a private database is listed: %+v", u)
		}
		if u.Name == "Shop" && (u.Adoptable || u.RefusalCount == 0) {
			t.Errorf("Shop is listed as adoptable: %+v", u)
		}
	}

	// datallowconn = false: refused, and the database is never opened (the inspection says so)
	e.sqlMade(t, "sealed")
	if _, err := e.a.Exec(ctx, `ALTER DATABASE sealed ALLOW_CONNECTIONS false`); err != nil {
		t.Fatal(err)
	}
	in, err := e.o.InspectDatabaseLocal(ctx, DatabaseInspectRequest{Database: "sealed"})
	if err != nil || !in.Exists || in.Connected || in.AllowConn {
		t.Fatalf("sealed: %+v %v", in, err)
	}
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "sealed", api.AdoptDatabaseRequest{Confirm: "sealed"})
	refusedWith(t, err, checkConnectionsNotOK)

	// the owner does not exist on the other server
	e.sqlMade(t, "kexp")
	if _, err := e.b.Exec(ctx, `DROP ROLE app`); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp"})
	refusedWith(t, err, checkOwnerMissing)
	if _, err := e.b.Exec(ctx, `CREATE ROLE app LOGIN`); err != nil {
		t.Fatal(err)
	}

	// the database also exists with objects of its own on the other server: two diverging copies
	if _, err := e.b.Exec(ctx, `CREATE DATABASE kexp OWNER app`); err != nil {
		t.Fatal(err)
	}
	pc, err := pgx.Connect(ctx, e.peer.Service.(dbService).in.DSN("kexp"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pc.Exec(ctx, `CREATE TABLE other (x int)`); err != nil {
		t.Fatal(err)
	}
	_ = pc.Close(ctx)
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp"})
	refusedWith(t, err, checkNotHere)
	if _, err := e.b.Exec(ctx, `DROP DATABASE kexp`); err != nil {
		t.Fatal(err)
	}

	// a database that exists only on the other server is not adopted from here
	if _, err := e.b.Exec(ctx, `CREATE DATABASE onlyb OWNER app`); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "onlyb", api.AdoptDatabaseRequest{Confirm: "onlyb"})
	refusedWith(t, err, checkNotHere)

	// a database that does not exist anywhere
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "nosuch", api.AdoptDatabaseRequest{Confirm: "nosuch"})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.NotFound {
		t.Errorf("a database that is nowhere: %v", err)
	}

	// an unfinished failover: the adoption gives way (cluster_busy); the engine's own exclusion is tested with the trigger
	if _, err := e.sys.Exec(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, created_by) VALUES ('server.failover', 'running', 'server', 'a', '{}', 'x')`); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp"})
	refusedWith(t, err, checkClusterBusy)

	// every refusal changed nothing
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_setting`); n != 0 {
		t.Errorf("a refused request registered %d databases", n)
	}
	if e.existsOnPeer(t, "kexp") || e.existsOnPeer(t, "sealed") {
		t.Error("a database was created on the other server")
	}
}

// Warnings need their acknowledgement, and the owner can be changed on every server where the database is.
func TestIntegrationAdoptionWarningsAndTheOwnerChange(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	if _, err := e.a.Exec(ctx, `CREATE DATABASE kexp OWNER adm`); err != nil { // a superuser owner
		t.Fatal(err)
	}
	// the owner is a superuser: a warning, 422 without the acknowledgement
	_, _, err := e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp"})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.ValidationFailed || len(p.Errors) == 0 || p.Errors[0].Field != "/acknowledge" || p.Errors[0].Code != "not_acknowledged" {
		t.Fatalf("without the acknowledgement: %v", err)
	}
	// naming another owner resolves it; the database is on the other server too (empty), so the owner changes there as well
	if _, err := e.b.Exec(ctx, `CREATE DATABASE kexp OWNER adm`); err != nil {
		t.Fatal(err)
	}
	tk := e.run(t, "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", General: &api.AdoptGeneral{Owner: "other"}})
	if tk.State != task.Done {
		t.Fatalf("task %s: %+v", tk.State, tk.Error)
	}
	for name, conn := range map[string]*pgx.Conn{"a": e.a, "b": e.b} {
		var owner string
		if err := conn.QueryRow(ctx, `SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = 'kexp'`).Scan(&owner); err != nil || owner != "other" {
			t.Errorf("owner on %s: %q %v", name, owner, err)
		}
	}
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_adoption WHERE owner_before = 'adm' AND owner_after = 'other'`); n != 1 {
		t.Errorf("the owners were not recorded")
	}
}

// V59-6, a hostile database: a schema kingres that the owner made, with a function of the name of the ledger's, and a function in public that shadows an
// operator's helper. The preflight refuses before any function of the schema kingres is called, and the log of calls that the hostile function would write stays empty.
func TestIntegrationAdoptionOfAHostileDatabaseCallsNothingOfIt(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	if _, err := e.a.Exec(ctx, `CREATE ROLE evil LOGIN`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.Exec(ctx, `CREATE DATABASE hostile OWNER evil`); err != nil {
		t.Fatal(err)
	}
	c, err := pgx.Connect(ctx, e.o.Service.(dbService).in.DSN("hostile"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	for _, s := range []string{
		`CREATE TABLE public.calls (what text)`,
		`GRANT INSERT ON public.calls TO PUBLIC`,
		`CREATE SCHEMA kingres AUTHORIZATION evil`,
		`CREATE TABLE kingres.ledger_chain (singleton boolean, chain_id bytea)`,
		`CREATE FUNCTION kingres.ledger_verify(a bigint DEFAULT 0, b bigint DEFAULT NULL) RETURNS TABLE (check_name text, object text, detail text) LANGUAGE sql AS
		   $$ INSERT INTO public.calls VALUES ('ledger_verify'); SELECT 'x'::text, 'x'::text, 'x'::text $$`,
		`CREATE FUNCTION public.shadow(a text, b text) RETURNS boolean LANGUAGE sql AS $$ SELECT true $$`,
		`CREATE OPERATOR public.=== (LEFTARG = text, RIGHTARG = text, FUNCTION = public.shadow)`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	pf, err := e.o.GetDatabaseAdoption(ctx, "hostile")
	if err != nil {
		t.Fatal(err)
	}
	if pf.Adoptable || !has(codes(pf, api.AdoptionRefuse), checkSchemaForeign) {
		t.Fatalf("the hostile schema is not refused: %+v", pf.Checks)
	}
	if !has(codes(pf, api.AdoptionWarn), checkSearchPathObjects) {
		t.Errorf("the shadowing objects are not reported: %+v", pf.Checks)
	}
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "hostile", api.AdoptDatabaseRequest{Confirm: "hostile", Ledger: &api.AdoptLedger{Mode: "optIn"}, Acknowledge: []string{checkSearchPathObjects}})
	refusedWith(t, err, checkSchemaForeign)
	var calls int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM public.calls`).Scan(&calls); err != nil || calls != 0 {
		t.Fatalf("a function of the hostile schema was called: %d %v", calls, err)
	}
	var ext int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_extension WHERE extname = 'kingres_ledger'`).Scan(&ext); err != nil || ext != 0 {
		t.Errorf("the extension was created in a hostile database: %d %v", ext, err)
	}
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_setting`); n != 0 {
		t.Errorf("registered: %d", n)
	}
}

// A database whose public schema holds objects that no extension owns is a warning that must be acknowledged; with it the adoption goes on.
func TestIntegrationAdoptionAcknowledgesObjectsOfPublic(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	c := e.sqlMade(t, "kexp")
	if _, err := c.Exec(ctx, `CREATE FUNCTION public.helper(a text) RETURNS text LANGUAGE sql AS $$ SELECT a $$`); err != nil {
		t.Fatal(err)
	}
	_, _, err := e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp"})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.ValidationFailed {
		t.Fatalf("%v", err)
	}
	tk := e.run(t, "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", Acknowledge: []string{checkSearchPathObjects}})
	if tk.State != task.Done {
		t.Fatalf("task %s: %+v", tk.State, tk.Error)
	}
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_adoption WHERE 'search_path_objects' = ANY (acknowledged)`); n != 1 {
		t.Errorf("the acknowledgement was not recorded")
	}
}

// A custom synchronous_commit must be named; the named durability is applied on every server where the database is.
func TestIntegrationAdoptionOfACustomDurability(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	e.sqlMade(t, "kexp")
	if _, err := e.a.Exec(ctx, `ALTER DATABASE kexp SET synchronous_commit = off`); err != nil {
		t.Fatal(err)
	}
	_, _, err := e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", Acknowledge: []string{checkDurabilityCustom}})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.ValidationFailed {
		t.Fatalf("a custom value without a named durability: %v", err)
	}
	tk := e.run(t, "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", Replication: &api.AdoptReplication{Durability: "syncApply"}})
	if tk.State != task.Done {
		t.Fatalf("task %s: %+v", tk.State, tk.Error)
	}
	var v string
	if err := e.a.QueryRow(ctx, `SELECT split_part(c, '=', 2) FROM pg_db_role_setting s, unnest(s.setconfig) c, pg_database d WHERE s.setdatabase = d.oid AND d.datname = 'kexp' AND c LIKE 'synchronous\_commit=%'`).Scan(&v); err != nil || v != "remote_apply" {
		t.Errorf("durability %q %v", v, err)
	}
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_setting WHERE database_name = 'kexp' AND durability = 'syncApply'`); n != 1 {
		t.Errorf("the durability was not recorded")
	}
}

// ForeignConn is the connection of the service role with event triggers off in its startup parameters (cluster.Service.ForeignConn). Its application name
// lets the tests tell what a trigger saw.
func (s dbService) ForeignConn(ctx context.Context, db string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(s.in.DSN(db))
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["event_triggers"] = "off"
	cfg.RuntimeParams["application_name"] = "adopt-foreign"
	return pgx.ConnectConfig(ctx, cfg)
}

// eventTriggerDatabase makes a database with a log table and a function, owned by a superuser, that logs the application name of the session that caused the event.
func (e *adoptEnv) eventTriggerDatabase(t *testing.T, name string) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	c := e.sqlMade(t, name)
	for _, s := range []string{
		`CREATE TABLE public.calls (app text)`,
		// the schema of an extension (made by it, owned by the superuser, closed to other roles): the one place where a function of an event trigger may stay
		`CREATE SCHEMA evsafe`,
		`CREATE EXTENSION pg_trgm SCHEMA evsafe`,
		`CREATE FUNCTION evsafe.log_event() RETURNS event_trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO public.calls VALUES (current_setting('application_name')); END $$`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	return c
}

// HIGH of the review: an event trigger of the database runs as the superuser that causes the event. A login trigger would fire on the connection of the preflight
// itself and a DDL trigger on the CREATE EXTENSION of the install. Both connections carry event_triggers = off in their startup parameters (it is settable by the
// service role at connect on this major), so neither trigger runs; the triggers are reported (a warning to acknowledge), and a plain connection does fire them.
func TestIntegrationAdoptionRunsNoEventTriggerOfTheDatabase(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	c := e.eventTriggerDatabase(t, "kexp")
	for _, s := range []string{
		`CREATE EVENT TRIGGER ddl_log ON ddl_command_start EXECUTE FUNCTION evsafe.log_event()`,
		`CREATE EVENT TRIGGER login_log ON login EXECUTE FUNCTION evsafe.log_event()`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	// the control: a plain session fires the login trigger, so the triggers do work in this database
	plain, err := pgx.ParseConfig(e.o.Service.(dbService).in.DSN("kexp"))
	if err != nil {
		t.Fatal(err)
	}
	plain.RuntimeParams["application_name"] = "plain-probe"
	pc, err := pgx.ConnectConfig(ctx, plain)
	if err != nil {
		t.Fatal(err)
	}
	_ = pc.Close(ctx)
	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM public.calls WHERE app = 'plain-probe'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the login trigger did not fire for a plain session: %d %v", n, err)
	}

	pf, err := e.o.GetDatabaseAdoption(ctx, "kexp")
	if err != nil || !pf.Adoptable || !has(codes(pf, api.AdoptionWarn), checkEventTriggerThere) {
		t.Fatalf("preflight %+v %v", pf, err)
	}
	// without the acknowledgement: 422
	_, _, err = e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", Ledger: &api.AdoptLedger{Mode: "optIn"}})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.ValidationFailed {
		t.Fatalf("without the acknowledgement: %v", err)
	}
	tk := e.run(t, "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", Ledger: &api.AdoptLedger{Mode: "optIn"}, Acknowledge: []string{checkEventTriggerThere, checkExtensionUnlisted}})
	if tk.State != task.Done {
		t.Fatalf("task %s: %+v", tk.State, tk.Error)
	}
	var ext int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_extension WHERE extname = 'kingres_ledger'`).Scan(&ext); err != nil || ext != 1 {
		t.Fatalf("the ledger was not installed: %d %v", ext, err)
	}
	if err := c.QueryRow(ctx, `SELECT count(*) FROM public.calls WHERE app = 'adopt-foreign'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("an event trigger of the database ran for a connection of the adoption: %d %v", n, err)
	}
}

// An event trigger whose function a role that is not a superuser owns (it could replace it) is a refusal, before anything runs.
func TestIntegrationAdoptionRefusesAnEventTriggerOfAFunctionThatAnotherRoleOwns(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	c := e.eventTriggerDatabase(t, "kexp")
	for _, s := range []string{
		`ALTER FUNCTION evsafe.log_event() OWNER TO app`,
		`CREATE EVENT TRIGGER ddl_log ON ddl_command_end EXECUTE FUNCTION evsafe.log_event()`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	_, _, err := e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", Acknowledge: []string{checkExtensionUnlisted, checkEventTriggerThere}})
	refusedWith(t, err, checkEventTriggerUnsafe)
	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM public.calls WHERE app = 'adopt-foreign'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the trigger ran: %d %v", n, err)
	}
	if got := e.count(t, `SELECT count(*) FROM kingres_cp.database_setting`); got != 0 {
		t.Errorf("registered: %d", got)
	}
}

// One server with the ledger and another that has the database without it is refused (M2 of the review). A ledger extension that lacks kingres.ledger_verify or a
// chain identity cannot be made in a real instance (the extension guards its own members), so that half is tested against facts, in TestEachRefusalOfThePreflight.
func TestIntegrationAdoptionRefusesAnUnevenLedger(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	c := e.sqlMade(t, "uneven")
	if _, err := c.Exec(ctx, `CREATE EXTENSION kingres_ledger`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.Exec(ctx, `CREATE DATABASE uneven OWNER app`); err != nil {
		t.Fatal(err)
	}
	_, _, err := e.o.PrepareAdoptDatabase(ctx, "adm", "uneven", api.AdoptDatabaseRequest{Confirm: "uneven", Ledger: &api.AdoptLedger{Mode: "optIn"}})
	refusedWith(t, err, checkLedgerDiffers)
}

// M1 of the review: the commit reads the state again on every server that has the database and fails when a step did not do what was asked (a database that went
// away after a failover, an owner that was not changed, a ledger that is not there, a durability that was not applied); nothing is registered then.
func TestIntegrationAdoptionDoesNotRegisterWhatNobodyChecked(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	e.sqlMade(t, "kexp")
	if _, err := e.b.Exec(ctx, `CREATE DATABASE kexp OWNER app`); err != nil {
		t.Fatal(err)
	}
	in, _, err := e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", General: &api.AdoptGeneral{Owner: "other"},
		Ledger: &api.AdoptLedger{Mode: "optIn"}, Replication: &api.AdoptReplication{Durability: "async"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(in)
	env := &task.Env{Task: task.Task{ID: 9, Input: raw}}
	register := func(what string) {
		t.Helper()
		if err := e.o.stepAdoptRegister(ctx, env); err == nil {
			t.Fatalf("%s: the registration succeeded", what)
		}
		if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_setting`); n != 0 {
			t.Fatalf("%s: %d rows were written", what, n)
		}
	}
	register("no step ran: the owner, the ledger and the durability are not there")
	// the steps run on this server only; the other server is behind
	steps := []func(context.Context, *task.Env) error{e.o.stepAdoptOwner, e.o.stepAdoptLedger, e.o.stepAdoptDurability}
	for _, st := range steps {
		if err := st(ctx, env); err != nil {
			t.Fatal(err)
		}
	}
	register("the other server was not brought along")
	// the other server loses the database altogether (what a failover that moved the instance would look like to a step that skips it)
	if _, err := e.b.Exec(ctx, `DROP DATABASE kexp`); err != nil {
		t.Fatal(err)
	}
	register("the database is gone from the other server")
	// and a step on a server that does not have the database is an error, not a silent skip
	if err := e.peer.applyAdopt(ctx, ApplyAdoptLedger, json.RawMessage(`{"name":"kexp"}`)); err == nil {
		t.Error("the ledger step skipped a server that has no database")
	}
	if err := e.peer.applyAdopt(ctx, ApplyAdoptDurability, json.RawMessage(`{"name":"kexp","durability":"async"}`)); err == nil {
		t.Error("the durability step skipped a server that has no database")
	}
	if err := e.peer.applyAdopt(ctx, ApplyAdoptOwner, json.RawMessage(`{"name":"kexp","owner":"other"}`)); err == nil {
		t.Error("the owner step skipped a server that has no database")
	}
}

// The install checks the database again on its own connection (the preflight is about an earlier moment): a schema kingres that appeared after it is refused,
// and nothing is created.
func TestIntegrationInstallLedgerLooksAgain(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	c := e.sqlMade(t, "kexp")
	if _, err := c.Exec(ctx, `CREATE SCHEMA kingres AUTHORIZATION app`); err != nil {
		t.Fatal(err)
	}
	if err := e.o.installLedger(ctx, "kexp"); err == nil {
		t.Fatal("the ledger was installed beside a schema kingres that no extension owns")
	}
	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_extension WHERE extname = 'kingres_ledger'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("the extension was created: %d %v", n, err)
	}
}

// A failover, or another move of a primary of a group that holds the database, changes the instance that a server answers with. The task recorded the instance of every
// server when the request was made and fails at its next step when it is another (it is started again); a failover is never refused for an adoption.
func TestIntegrationAdoptionFailsAtTheNextStepWhenAnInstanceChanged(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	e.sqlMade(t, "kexp")
	if _, err := e.b.Exec(ctx, `CREATE DATABASE kexp OWNER app`); err != nil {
		t.Fatal(err)
	}
	in, _, err := e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp", General: &api.AdoptGeneral{Owner: "other"},
		Ledger: &api.AdoptLedger{Mode: "optIn"}, Replication: &api.AdoptReplication{Durability: "async"}})
	if err != nil {
		t.Fatal(err)
	}
	p := in.(adoptParams)
	if p.Fingerprints["a"] == "" || p.Fingerprints["b"] == "" || p.Fingerprints["a"] == p.Fingerprints["b"] {
		t.Fatalf("the fingerprints were not recorded: %v", p.Fingerprints)
	}
	run := func(p adoptParams, name string) error {
		t.Helper()
		raw, _ := json.Marshal(p)
		steps, err := e.o.adoptDefinition().Dynamic(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range steps {
			if s.Name == name {
				return s.Run(ctx, &task.Env{Task: task.Task{ID: 5, Input: raw}})
			}
		}
		t.Fatalf("no step %q in %v", name, steps)
		return nil
	}
	changed := func(err error) bool {
		var ch *adoptChangedError
		return errors.As(err, &ch)
	}
	// unchanged: the steps work
	if err := run(p, "Change the owner"); err != nil {
		t.Fatalf("an unchanged instance: %v", err)
	}
	// this server answers with another instance now: every step of this server fails, and so does the check and the registration
	moved := p
	moved.Fingerprints = map[string]string{"a": "9:9:false", "b": p.Fingerprints["b"]}
	for _, st := range []string{"Check the database again", "Change the owner", "Install the ledger", "Set the durability", "Register the database"} {
		if err := run(moved, st); !changed(err) {
			t.Errorf("step %q on a moved server: %v", st, err)
		}
	}
	// the other server moved: its steps fail at once (not after the three minutes of waiting), and nothing was applied there
	moved2 := p
	moved2.Fingerprints = map[string]string{"a": p.Fingerprints["a"], "b": "9:9:false"}
	started := time.Now()
	for _, st := range []string{"Change the owner on server b", "Install the ledger on server b", "Set the durability on server b"} {
		if err := run(moved2, st); !changed(err) {
			t.Errorf("step %q on a moved peer: %v", st, err)
		}
	}
	if time.Since(started) > time.Minute {
		t.Errorf("the change was waited for: %s", time.Since(started))
	}
	var owner string
	if err := e.b.QueryRow(ctx, `SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = 'kexp'`).Scan(&owner); err != nil || owner != "app" {
		t.Errorf("a step ran on the moved peer: owner %q %v", owner, err)
	}
	if n := e.count(t, `SELECT count(*) FROM kingres_cp.database_setting`); n != 0 {
		t.Errorf("registered: %d", n)
	}
}

// An event trigger may stay only when its function is a superuser's, has no search_path of its own, and lives in pg_catalog or in the schema of an extension that is closed to
// other roles; a function in public, a schema that other roles may write to, a search_path setting, and more than 20 triggers are all refusals.
func TestIntegrationAdoptionJudgesEventTriggersByWhereTheirFunctionIs(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	c := e.eventTriggerDatabase(t, "kexp")
	exec := func(s string) {
		t.Helper()
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	state := func(what string, wantUnsafe bool) {
		t.Helper()
		pf, err := e.o.GetDatabaseAdoption(ctx, "kexp")
		if err != nil {
			t.Fatal(err)
		}
		if got := has(codes(pf, api.AdoptionRefuse), checkEventTriggerUnsafe); got != wantUnsafe {
			t.Fatalf("%s: event_trigger_unsafe %v, want %v: %+v", what, got, wantUnsafe, pf.Checks)
		}
		if !wantUnsafe && !has(codes(pf, api.AdoptionWarn), checkEventTriggerThere) {
			t.Fatalf("%s: no warning to acknowledge: %+v", what, pf.Checks)
		}
	}
	exec(`CREATE EVENT TRIGGER base_log ON ddl_command_start EXECUTE FUNCTION evsafe.log_event()`)
	state("a function of an extension's schema, owned by a superuser", false)

	exec(`ALTER FUNCTION evsafe.log_event() SET search_path = pg_catalog`)
	state("a function with a search_path of its own", true)
	exec(`ALTER FUNCTION evsafe.log_event() RESET search_path`)
	state("the search_path is gone", false)

	exec(`GRANT CREATE ON SCHEMA evsafe TO PUBLIC`)
	state("a schema that every role may write to", true)
	exec(`REVOKE CREATE ON SCHEMA evsafe FROM PUBLIC`)
	state("the schema is closed again", false)

	exec(`CREATE FUNCTION public.pub_event() RETURNS event_trigger LANGUAGE plpgsql AS $$ BEGIN NULL; END $$`)
	exec(`CREATE EVENT TRIGGER pub_t ON ddl_command_end EXECUTE FUNCTION public.pub_event()`)
	state("a function in public, owned by a superuser", true)
	exec(`DROP EVENT TRIGGER pub_t`)
	state("the trigger in public is gone", false)

	for i := 0; i < 21; i++ {
		exec(fmt.Sprintf(`CREATE EVENT TRIGGER more_%d ON sql_drop EXECUTE FUNCTION evsafe.log_event()`, i))
	}
	state("more than 20 event triggers", true)
}

// L4 of the re-review: a warning that was not there when the request was made and is not acknowledged fails the first step; M3: a missing fingerprint fails closed.
func TestIntegrationAdoptionCheckFailsOnANewWarningAndOnAMissingFingerprint(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	c := e.sqlMade(t, "kexp")
	in, _, err := e.o.PrepareAdoptDatabase(ctx, "adm", "kexp", api.AdoptDatabaseRequest{Confirm: "kexp"})
	if err != nil {
		t.Fatal(err)
	}
	p := in.(adoptParams)
	check := func(p adoptParams) error {
		raw, _ := json.Marshal(p)
		return e.o.stepAdoptCheck(ctx, &task.Env{Task: task.Task{ID: 3, Input: raw}})
	}
	if err := check(p); err != nil {
		t.Fatalf("nothing changed: %v", err)
	}
	// a missing fingerprint of this server fails closed, whatever else is true
	noFp := p
	noFp.Fingerprints = map[string]string{}
	if err := check(noFp); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("no fingerprint: %v", err)
	}
	if err := e.o.adoptGuard(ctx, noFp, ""); err == nil {
		t.Error("the guard passed without a recorded fingerprint")
	}
	// a function that no extension owns appears in public after the request: a warning nobody acknowledged
	if _, err := c.Exec(ctx, `CREATE FUNCTION public.helper(a text) RETURNS text LANGUAGE sql AS $$ SELECT a $$`); err != nil {
		t.Fatal(err)
	}
	if err := check(p); err == nil || !strings.Contains(err.Error(), "acknowledged") {
		t.Fatalf("a new warning: %v", err)
	}
	// acknowledged in the request: the check goes on
	p.Acknowledge = []string{checkSearchPathObjects}
	if err := check(p); err != nil {
		t.Fatalf("an acknowledged warning: %v", err)
	}
}
