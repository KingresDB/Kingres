// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcruntime"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// fakeCdc is the runtime of the tasks with a report of the servers a test sets; it counts the tasks it is asked to make.
type fakeCdc struct {
	servers    []api.CdcServer
	serversErr error
	started    int
	host       error
}

func (f *fakeCdc) Start(context.Context, string, int64, cdcstore.Actor, map[string]any) (task.Task, error) {
	f.started++
	return task.Task{}, nil
}
func (f *fakeCdc) Servers(context.Context) ([]api.CdcServer, error) { return f.servers, f.serversErr }
func (f *fakeCdc) TestSource(context.Context, cdcstore.Source) (api.CdcSourceTest, error) {
	return api.CdcSourceTest{}, nil
}
func (f *fakeCdc) RequireCapability(context.Context, string) error         { return nil }
func (f *fakeCdc) RequireHost(context.Context, string, bool) error         { return f.host }
func (f *fakeCdc) CheckStart(context.Context, int64, map[string]any) error { return nil }
func (f *fakeCdc) KeyRefusals(context.Context, int64, map[string]bool) []cdcnative.TableRefusal {
	return nil
}

// reports sets the report of the servers: one server per digest given for a driver of kind mysql ("" : the server reports no driver).
func (f *fakeCdc) reports(t *testing.T, digests ...string) {
	t.Helper()
	f.servers = nil
	for i, d := range digests {
		sv := map[string]any{"serverId": fmt.Sprintf("s%d", i+1), "drivers": []any{}}
		if d != "" {
			sv["drivers"] = []any{map[string]any{"kind": "mysql", "file": "mysql.jar", "version": "9", "digest": d}}
		}
		b, _ := json.Marshal(sv)
		var v api.CdcServer
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		f.servers = append(f.servers, v)
	}
}

type driverEnv struct {
	*env
	rec   cdcstore.Records
	db    *pgx.Conn
	cdc   *fakeCdc
	admin string
	id    int64
}

// newDriverEnv builds the handlers over the records of a database of its own (the system database of a private instance) with a mirror of a mysql source in the given state.
func newDriverEnv(t *testing.T, state string) *driverEnv {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL test")
	}
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	db := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	rec := cdcstore.Records{Run: func(ctx context.Context, f func(pgx.Tx) error) error {
		tx, err := db.Begin(ctx)
		if err != nil {
			return err
		}
		if err := f(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}}
	who := cdcstore.Actor{Name: "root", OID: 1}
	src, err := rec.CreateSource(ctx, cdcstore.SourceInput{Name: "src1", Kind: "mysql", Host: "db.example", Port: 3306, Database: "app", User: "mirror", SSLMode: "verify-full", SecretID: "slot-1"}, who)
	if err != nil {
		t.Fatal(err)
	}
	m, err := rec.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m1", SourceID: src.ID, Database: "target"}, who)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE kingres_cp.cdc_mirror SET state = $2 WHERE mirror_id = $1`, m.ID, state); err != nil {
		t.Fatal(err)
	}
	cdc := &fakeCdc{}
	e := newEnv(t, func(d *Deps) { d.Cdc = cdc; d.CdcRecords = rec })
	e.initialize()
	setTransfer(e, true)
	return &driverEnv{env: e, rec: rec, db: db, cdc: cdc, admin: e.token(auth.RoleAdmin), id: m.ID}
}

func (e *driverEnv) post(op string, body string) (int, string) {
	e.t.Helper()
	w := e.do(req{method: "POST", path: fmt.Sprintf("/api/v1/cdc/mirrors/%d/%s", e.id, op), bearer: e.admin, tls: true, body: body})
	return w.Code, w.Body.String()
}

func (e *driverEnv) recorded() string {
	e.t.Helper()
	d, _, err := e.rec.DriverRecord(context.Background(), e.id, "mysql")
	if err != nil {
		e.t.Fatal(err)
	}
	return d
}

func (e *driverEnv) journal(code string) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(context.Background(), `SELECT count(*) FROM kingres_cp.cdc_mirror_event WHERE mirror_id = $1 AND code = $2`, e.id, code).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// A start and a resume go through the check: the first records the digest, a changed one is refused with 409 driver_changed and no task is made, a report that cannot be read or that
// names no driver of a mirror with a record is refused with 503 and Retry-After, and the acknowledgement lets the new digest through and replaces the record with a journal entry.
func TestStartAndResumeOfAMirrorWithAChangedDriver(t *testing.T) {
	for _, c := range []struct{ op, state, body string }{
		{"start", "ready", `{"preflightDigest":"x"}`},
		{"resume", "paused", ``},
	} {
		t.Run(c.op, func(t *testing.T) {
			e := newDriverEnv(t, c.state)
			passed := func(st int, body string) bool { // the check let the request go on: what follows (the actor needs the ops of a server) is not the subject here
				return !(st == 409 && strings.Contains(body, "driver_changed")) && !(st == 503 && strings.Contains(body, "service_unavailable"))
			}
			// the first request records the one digest of the servers
			e.cdc.reports(t, "d1", "d1")
			if st, b := e.post(c.op, c.body); !passed(st, b) {
				t.Fatalf("first %s: %d %s", c.op, st, b)
			}
			if got := e.recorded(); got != "d1" {
				t.Fatalf("recorded %q, want d1", got)
			}
			// a server with another driver: refused, nothing recorded, no task
			e.cdc.reports(t, "d1", "d2")
			st, b := e.post(c.op, c.body)
			if st != 409 || !strings.Contains(b, `"code":"driver_changed"`) {
				t.Fatalf("a changed driver: %d %s", st, b)
			}
			if e.cdc.started != 0 || e.recorded() != "d1" {
				t.Errorf("a refused %s left tasks %d or changed the record to %q", c.op, e.cdc.started, e.recorded())
			}
			// the report cannot be read, or names no driver: a record that cannot be checked refuses (503, retry), it never lets the request through
			e.cdc.serversErr = errors.New("the runner is not there")
			w := e.do(req{method: "POST", path: fmt.Sprintf("/api/v1/cdc/mirrors/%d/%s", e.id, c.op), bearer: e.admin, tls: true, body: c.body})
			if w.Code != 503 || !strings.Contains(w.Body.String(), `"code":"service_unavailable"`) || w.Header().Get("Retry-After") == "" {
				t.Errorf("an unreadable report: %d %s retry-after %q", w.Code, w.Body.String(), w.Header().Get("Retry-After"))
			}
			e.cdc.serversErr = nil
			e.cdc.reports(t, "", "")
			if st, b := e.post(c.op, c.body); st != 503 || !strings.Contains(b, `"code":"service_unavailable"`) {
				t.Errorf("a report with no driver: %d %s", st, b)
			}
			if e.cdc.started != 0 {
				t.Errorf("a refused %s made %d tasks", c.op, e.cdc.started)
			}
			// the acknowledgement of the new digest lets it through, and when every server holds it, it becomes the record, journaled with the digest it replaced
			e.cdc.reports(t, "d2", "d2")
			if st, b := e.post(c.op, c.body); st != 409 {
				t.Fatalf("before the acknowledgement: %d %s", st, b)
			}
			if st, b := e.post("drivers/confirm", `{"kind":"mysql","digest":"d2"}`); st/100 != 2 {
				t.Fatalf("the acknowledgement: %d %s", st, b)
			}
			if st, b := e.post(c.op, c.body); !passed(st, b) {
				t.Fatalf("after the acknowledgement: %d %s", st, b)
			}
			if e.recorded() != "d2" || e.journal("driver_changed") != 1 {
				t.Errorf("record %q, journal entries %d", e.recorded(), e.journal("driver_changed"))
			}
		})
	}
}

// A mirror with no recorded driver (one made before the check) and a report that cannot be read has nothing to compare: the request goes on (driver_missing is the task's).
func TestAMirrorWithNoRecordedDriverIsNotHeldByAnUnreadableReport(t *testing.T) {
	e := newDriverEnv(t, "ready")
	e.cdc.serversErr = errors.New("the runner is not there")
	st, b := e.post("start", `{"preflightDigest":"x"}`)
	if st == 409 && strings.Contains(b, "driver_changed") || st == 503 && strings.Contains(b, "service_unavailable") {
		t.Errorf("%d %s", st, b)
	}
	if e.recorded() != "" {
		t.Errorf("recorded %q", e.recorded())
	}
}

// The guide and the contract say a mirror is refused on a cluster formed by the Kubernetes chart (422 not_available_in_container); only the outgoing live transfer did so. The start
// is refused before the package and the driver are asked, no task is made, and the test of a source is refused too.
func TestStartOfAMirrorAndTestOfASourceAreRefusedInAContainerCluster(t *testing.T) {
	e := newDriverEnv(t, "ready")
	e.cdc.host = problem.New(problem.NotAvailableInContainer, "Change data capture is not available on a cluster formed by the Kubernetes chart or operator.")
	st, b := e.post("start", `{"preflightDigest":"x"}`)
	if st != 422 || !strings.Contains(b, `"code":"not_available_in_container"`) {
		t.Fatalf("start: %d %s", st, b)
	}
	if e.cdc.started != 0 {
		t.Errorf("a refused start made %d tasks", e.cdc.started)
	}
	w := e.do(req{method: "POST", path: "/api/v1/cdc/sources/1/test", bearer: e.admin, tls: true})
	if w.Code != 422 || !strings.Contains(w.Body.String(), `"code":"not_available_in_container"`) {
		t.Fatalf("source test: %d %s", w.Code, w.Body.String())
	}
}

// The test of a source of a Debezium kind answered 503 runner_unavailable on every build (nothing set TestSourceFn). With the runtime of kingresd's wiring the answer is the list of
// checks, one per server for the package, the driver and the runner, and it is recorded on the source. The session against the source needs a live runner and is a stub here.
func TestTestOfADebeziumSourceAnswersTheChecks(t *testing.T) {
	e := newDriverEnv(t, "ready")
	probed := false
	rt := &cdcruntime.Runtime{TestSourceFn: cdcruntime.DebeziumTest{
		Servers: func(context.Context) ([]api.CdcServer, error) {
			v, s := "0.5.3+pg18-1", "/run/kingres-cdc/runner.sock"
			return []api.CdcServer{{ServerID: "s1", PackageVersion: &v, Socket: &s, Drivers: nil}}, nil
		},
		Probe: func(context.Context, cdcstore.Source) error { probed = true; return nil },
	}.Test}
	e.srv.deps.Cdc = rt
	w := e.do(req{method: "POST", path: "/api/v1/cdc/sources/1/test", bearer: e.admin, tls: true})
	// the source is a mysql one and the server reports no mysql driver: the answer is 200 with the failing check named, and the source was not touched
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"code":"driver"`) || !strings.Contains(w.Body.String(), `"serverId":"s1"`) || probed {
		t.Fatalf("%d %s probed %v", w.Code, w.Body.String(), probed)
	}
}
