// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The closure on real instances (PostgreSQL 18 or 19, whichever the run uses): the kinds of POST /clone/step, and the engine with two groups on two instances.

func exec1(t *testing.T, c *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// appConn connects as the ordinary role "app" (not a superuser) to a database of an instance.
func appConn(ctx context.Context, in *pgtest.Instance, db string) (*pgx.Conn, error) {
	dsn, err := pgconninfo.Format(
		pgconninfo.Pair{Key: "host", Value: "127.0.0.1"},
		pgconninfo.Pair{Key: "port", Value: strconv.Itoa(in.Port)},
		pgconninfo.Pair{Key: "dbname", Value: db},
		pgconninfo.Pair{Key: "user", Value: "app"},
		pgconninfo.Pair{Key: "password", Value: "pw"},
		pgconninfo.Pair{Key: "sslmode", Value: "disable"},
	)
	if err != nil {
		return nil, err
	}
	return pgx.Connect(ctx, dsn)
}

func superConn(ctx context.Context, in *pgtest.Instance, db string) (*pgx.Conn, error) {
	dsn, err := pgconninfo.Format(
		pgconninfo.Pair{Key: "host", Value: "127.0.0.1"},
		pgconninfo.Pair{Key: "port", Value: strconv.Itoa(in.Port)},
		pgconninfo.Pair{Key: "dbname", Value: db},
		pgconninfo.Pair{Key: "user", Value: "su2"},
		pgconninfo.Pair{Key: "password", Value: "pw"},
		pgconninfo.Pair{Key: "sslmode", Value: "disable"},
	)
	if err != nil {
		return nil, err
	}
	return pgx.Connect(ctx, dsn)
}

func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// prepareShop makes the database shop with a limit and a comment of its own, the ordinary role app and the second superuser su2.
func prepareShop(t *testing.T, in *pgtest.Instance) {
	t.Helper()
	c := in.Connect(t, "postgres")
	exec1(t, c, `CREATE DATABASE shop`)
	exec1(t, c, `ALTER DATABASE shop CONNECTION LIMIT 20`)
	exec1(t, c, `COMMENT ON DATABASE shop IS 'my shop'`)
	exec1(t, c, `CREATE ROLE app LOGIN PASSWORD 'pw'`)
	exec1(t, c, `CREATE ROLE su2 LOGIN SUPERUSER PASSWORD 'pw'`)
}

func stepOn(o *Ops, id int, kind string, p clonesnap.StepParams) (clonesnap.StepResult, error) {
	return o.CloneStepLocal(context.Background(), clonesnap.StepRequest{Kind: kind, Instance: id, Database: "shop", Params: p})
}

// opsOn is an Ops whose steps reach the given instances by id.
func opsOn(o *Ops, ins map[int]*pgtest.Instance) *Ops {
	o.cloneConnOverride = func(ctx context.Context, id int, db string) (*pgx.Conn, error) {
		in, ok := ins[id]
		if !ok {
			return nil, ErrNotPrimary
		}
		return pgx.Connect(ctx, in.DSN(db))
	}
	return o
}

func TestIntegrationCloneStepKinds(t *testing.T) {
	o, in := pgOps(t)
	opsOn(o, map[int]*pgtest.Instance{11: in})
	prepareShop(t, in)
	ctx := context.Background()
	lim := func(n int) *int { return &n }
	const nonce = "0123456789ab"

	// Reads: the original limit and comment, no stamp, no sessions; the superuser that the closure cannot keep out is named.
	r, err := stepOn(o, 11, clonesnap.StepInspect, clonesnap.StepParams{})
	if err != nil || !r.Exists || !r.Primary || r.ConnLimit != 20 || r.Comment == nil || *r.Comment != "my shop" || r.Stamp != nil || r.Sessions != 0 || len(r.Superusers) != 1 || r.Superusers[0] != "su2" {
		t.Fatalf("inspect: %+v %v", r, err)
	}
	if r, err := o.CloneStepLocal(ctx, clonesnap.StepRequest{Kind: clonesnap.StepInspect, Instance: 11, Database: "nothere"}); err != nil || r.Exists {
		t.Fatalf("a database that is not there: %+v %v", r, err)
	}
	for _, bad := range []clonesnap.StepRequest{
		{Kind: "drop", Instance: 11, Database: "shop"}, {Kind: clonesnap.StepInspect, Instance: 11, Database: "postgres"}, {Kind: clonesnap.StepInspect, Instance: 11, Database: "Shop; drop"},
		{Kind: clonesnap.StepDoor, Instance: 11, Database: "shop"}, {Kind: clonesnap.StepOpen, Instance: 11, Database: "shop"},
	} {
		if _, err := o.CloneStepLocal(ctx, bad); !errors.Is(err, ErrCloneStep) {
			t.Errorf("%+v must be refused: %v", bad, err)
		}
	}
	if _, err := (&Ops{}).CloneStepLocal(ctx, clonesnap.StepRequest{Kind: clonesnap.StepInspect, Instance: 11, Database: "shop"}); !errors.Is(err, ErrNotPrimary) {
		t.Errorf("an instance this server does not run as a primary: %v", err)
	}

	// An application session and a session of the service role.
	app, err := appConn(ctx, in, "shop")
	if err != nil {
		t.Fatal(err)
	}
	svc := in.Connect(t, "shop")
	if r, _ := stepOn(o, 11, clonesnap.StepInspect, clonesnap.StepParams{}); r.Sessions != 1 || r.ServiceSessions != 1 {
		t.Fatalf("sessions: %+v", r)
	}

	// Phase A: a limit that changed since it was read is refused and nothing is stamped; the stamp of another closure is refused.
	if _, err := stepOn(o, 11, clonesnap.StepDoor, clonesnap.StepParams{Task: 7, Nonce: nonce, OrigLimit: lim(5)}); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("a wrong original limit: %v", err)
	}
	if r, _ := stepOn(o, 11, clonesnap.StepInspect, clonesnap.StepParams{}); r.ConnLimit != 20 || r.Stamp != nil {
		t.Fatalf("a refused door changed the database: %+v", r)
	}
	// A superuser session that is in its start-up when the door closes shows up after a round that found none: the loop looks again (two quiet rounds in a row).
	var su atomic.Pointer[pgx.Conn]
	var once sync.Once
	closureRoundHook = func(ctx context.Context, round int) {
		if round == 1 {
			once.Do(func() {
				c, err := superConn(ctx, in, "shop")
				if err != nil {
					t.Error(err)
					return
				}
				su.Store(c)
			})
		}
	}
	defer func() { closureRoundHook = nil }()
	r, err = stepOn(o, 11, clonesnap.StepDoor, clonesnap.StepParams{Task: 7, Nonce: nonce, OrigLimit: lim(20)})
	if err != nil {
		t.Fatalf("door: %v", err)
	}
	closureRoundHook = nil
	if r.ConnLimit != 0 || r.Stamp == nil || *r.Stamp != (clonesnap.Stamp{Task: 7, Nonce: nonce, OrigLimit: 20}) || r.Sessions != 0 || r.SessionsEnded < 2 || r.Rounds < 2 {
		t.Fatalf("door: %+v", r)
	}
	if c := su.Load(); c == nil || c.Ping(ctx) == nil {
		t.Fatal("the superuser session that showed up in round 1 must have been ended")
	}
	// The ordinary role was ended and is refused now (53300); the service role still gets in and its own session was left (the failover and the registration open the source).
	if err := app.Ping(ctx); err == nil {
		t.Fatal("the application session must have been ended")
	}
	if _, err := appConn(ctx, in, "shop"); pgCode(err) != "53300" {
		t.Fatalf("an ordinary role after the door: %v", err)
	}
	if err := svc.Ping(ctx); err != nil {
		t.Fatalf("the session of the service role was ended by the door: %v", err)
	}
	in.Connect(t, "shop")
	if r, _ := stepOn(o, 11, clonesnap.StepInspect, clonesnap.StepParams{}); r.ServiceSessions < 1 {
		t.Fatalf("the service session is not counted: %+v", r)
	}
	// The same call again goes on from its own stamp; another closure's call is refused.
	if _, err := stepOn(o, 11, clonesnap.StepDoor, clonesnap.StepParams{Task: 7, Nonce: nonce, OrigLimit: lim(20)}); err != nil {
		t.Fatalf("door again: %v", err)
	}
	if _, err := stepOn(o, 11, clonesnap.StepDoor, clonesnap.StepParams{Task: 8, Nonce: nonce, OrigLimit: lim(20)}); err == nil || !strings.Contains(err.Error(), "another closure") {
		t.Fatalf("the door of another closure: %v", err)
	}
	if r, err := stepOn(o, 11, clonesnap.StepStamps, clonesnap.StepParams{}); err != nil || len(r.Stamped) != 1 || r.Stamped[0].Name != "shop" || r.Stamped[0].Stamp.Task != 7 || r.Stamped[0].ConnLimit != 0 {
		t.Fatalf("stamps: %+v %v", r, err)
	}

	// Phase C: the end of every session, the service role's included.
	r, err = stepOn(o, 11, clonesnap.StepEnd, clonesnap.StepParams{})
	if err != nil || r.Sessions+r.ServiceSessions != 0 {
		t.Fatalf("end: %+v %v", r, err)
	}
	if err := svc.Ping(ctx); err == nil {
		t.Fatal("the end must end the session of the service role too")
	}

	// Phase B: a prepared transaction of a user is reported and never rolled back; one of the extension is the extension's to resolve (this database has none installed, so
	// it stays and is reported as the extension's own).
	pc, err := superConn(ctx, in, "shop")
	if err != nil {
		t.Fatal(err)
	}
	exec1(t, pc, `BEGIN`)
	exec1(t, pc, `CREATE TABLE held (x int)`)
	exec1(t, pc, `PREPARE TRANSACTION 'users_own'`)
	_ = pc.Close(ctx)
	pc, _ = superConn(ctx, in, "shop")
	exec1(t, pc, `BEGIN`)
	exec1(t, pc, `CREATE TABLE held2 (x int)`)
	exec1(t, pc, `PREPARE TRANSACTION 'kingres_3_77'`)
	_ = pc.Close(ctx)
	r, err = stepOn(o, 11, clonesnap.StepQuiet, clonesnap.StepParams{})
	if err != nil || len(r.Prepared) != 2 || r.Prepared[0].GID != "kingres_3_77" || !r.Prepared[0].Ours || r.Prepared[1].GID != "users_own" || r.Prepared[1].Ours {
		t.Fatalf("quiet: %+v %v", r, err)
	}
	if f := r.ForeignPrepared(); len(f) != 1 || f[0].GID != "users_own" {
		t.Fatalf("foreign: %+v", f)
	}
	var n int
	if err := in.Connect(t, "postgres").QueryRow(ctx, `SELECT count(*) FROM pg_prepared_xacts`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("a prepared transaction was rolled back or lost: %d %v", n, err)
	}
	if ok, why := r.Quiet(); ok || len(why) == 0 {
		t.Fatalf("a database with prepared transactions is not quiet: %v", why)
	}
	exec1(t, in.Connect(t, "shop"), `ROLLBACK PREPARED 'users_own'`)
	exec1(t, in.Connect(t, "shop"), `ROLLBACK PREPARED 'kingres_3_77'`)

	// Phase D: the wrong nonce is refused; the right one puts the limit and the comment back and reads them back; a second call changes nothing.
	if _, err := stepOn(o, 11, clonesnap.StepOpen, clonesnap.StepParams{Task: 7, Nonce: "ffffffffffff", OrigLimit: lim(20)}); err == nil || !strings.Contains(err.Error(), "another closure") {
		t.Fatalf("the opening of another closure: %v", err)
	}
	orig := "my shop"
	r, err = stepOn(o, 11, clonesnap.StepOpen, clonesnap.StepParams{Task: 7, Nonce: nonce, OrigLimit: lim(20), Comment: &orig})
	if err != nil || r.ConnLimit != 20 || r.Stamp != nil || r.Comment == nil || *r.Comment != "my shop" {
		t.Fatalf("open: %+v %v", r, err)
	}
	if _, err := stepOn(o, 11, clonesnap.StepOpen, clonesnap.StepParams{Task: 7, Nonce: nonce, OrigLimit: lim(20), Comment: &orig}); err != nil {
		t.Fatalf("open again: %v", err)
	}
	c, err := appConn(ctx, in, "shop")
	if err != nil {
		t.Fatalf("an ordinary role after the opening: %v", err)
	}
	_ = c.Close(ctx)
	// A limit of 0 that an administrator set by hand carries no stamp and is never touched (9.2).
	exec1(t, in.Connect(t, "postgres"), `ALTER DATABASE shop CONNECTION LIMIT 0`)
	r, err = stepOn(o, 11, clonesnap.StepOpen, clonesnap.StepParams{Task: 7, Nonce: nonce, OrigLimit: lim(20)})
	if err != nil || r.ConnLimit != 0 {
		t.Fatalf("an administrator's own limit: %+v %v", r, err)
	}
}

// ---------------------------------------------------------------- the engine on two groups

// closureCluster is two groups, each the primary on its own instance, behind one Ops (a server "a" that runs both) and a fake topology that a test can change.
type closureCluster struct {
	t     *testing.T
	o     *Ops
	in    map[int]*pgtest.Instance
	mu    sync.Mutex
	fp    clonesnap.Fingerprint
	after func(g closureGroup, kind string) // called after every step (a test changes the topology here)
	eng   *task.Engine
}

func (c *closureCluster) Topology(context.Context) (closureTopo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return closureTopo{FP: c.fp.Normalize()}, nil
}

func (c *closureCluster) Step(ctx context.Context, g closureGroup, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	if g.Server != "a" {
		return clonesnap.StepResult{}, fmt.Errorf("server %s: %w", g.Server, peerclient.ErrUnreachable)
	}
	req.Instance = g.Instance
	r, err := c.o.CloneStepLocal(ctx, req)
	if c.after != nil {
		c.after(g, req.Kind)
	}
	return r, err
}

func (c *closureCluster) setFP(f func(*clonesnap.Fingerprint)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f(&c.fp)
}

const testClosureKind = "test.closure"

// newClosureCluster starts two instances, makes the system database and the database shop on both, and builds the engine with the test closing task. copy runs on every
// group during phase C.
func newClosureCluster(t *testing.T, copy func(ctx context.Context, env *task.Env, g closureGroup) error) *closureCluster {
	t.Helper()
	o, in1 := pgOps(t)
	in2 := pgtest.Start(t, nil)
	c := &closureCluster{t: t, o: o, in: map[int]*pgtest.Instance{11: in1, 12: in2}}
	opsOn(o, c.in)
	o.Log = slog.New(slog.DiscardHandler)
	exec1(t, in1.Connect(t, "postgres"), "CREATE DATABASE "+sysdb.Database)
	if _, err := sysdb.Migrate(context.Background(), in1.Connect(t, sysdb.Database)); err != nil {
		t.Fatal(err)
	}
	prepareShop(t, in1)
	prepareShop(t, in2)
	c.fp = clonesnap.Fingerprint{Term: 4, MapVersion: 9, Servers: []string{"a"},
		Nodes:     []clonesnap.FPNode{{Group: 1, Host: "a", Port: int32(in1.Port), Role: "primary", Active: true}, {Group: 2, Host: "a", Port: int32(in2.Port), Role: "primary", Active: true}},
		Primaries: []clonesnap.FPPrimary{{Group: 1, Server: "a", Instance: 11}, {Group: 2, Server: "a", Instance: 12}}}
	o.closureNetOverride = c
	defs := []task.Definition{
		{Kind: testClosureKind, Steps: o.closureSteps(copy), OnFail: o.closureOnFail},
		o.reopenDefinition(),
	}
	eng, err := task.NewEngine(task.NewMemStore(), defs, task.Options{Holder: "h", Lease: time.Minute, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	o.SetEngine(eng)
	c.eng = eng
	return c
}

// run submits the test closing task for shop and runs it to its end.
func (c *closureCluster) run() task.Task {
	c.t.Helper()
	tk, err := c.eng.Submit(context.Background(), testClosureKind, task.Subject{Type: "database", ID: "shop"}, closureInput{Database: "shop", Nonce: "0123456789ab", Reason: clonesnap.ReasonClone}, "admin")
	if err != nil {
		c.t.Fatal(err)
	}
	_ = c.eng.RunNow(context.Background(), tk.ID, nil)
	got, err := c.eng.Get(context.Background(), tk.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	return got
}

// open says that shop is open on both instances as it was made: limit 20, its own comment, no stamp, no record.
func (c *closureCluster) requireOpen(why string) {
	c.t.Helper()
	for id, in := range c.in {
		var lim int
		var cm *string
		if err := in.Connect(c.t, "postgres").QueryRow(context.Background(), `SELECT datconnlimit, shobj_description(oid, 'pg_database') FROM pg_database WHERE datname = 'shop'`).Scan(&lim, &cm); err != nil {
			c.t.Fatal(err)
		}
		if lim != 20 || cm == nil || *cm != "my shop" {
			c.t.Fatalf("%s: instance %d is not open as it was: limit %d comment %v", why, id, lim, cm)
		}
	}
	rec, err := c.o.readClosure(context.Background(), "shop")
	if err != nil || rec != nil {
		c.t.Fatalf("%s: the record is still there: %+v %v", why, rec, err)
	}
}

func (c *closureCluster) inspect(id int) clonesnap.StepResult {
	c.t.Helper()
	r, err := c.o.CloneStepLocal(context.Background(), clonesnap.StepRequest{Kind: clonesnap.StepInspect, Instance: id, Database: "shop"})
	if err != nil {
		c.t.Fatal(err)
	}
	return r
}

func errCode(t task.Task) string {
	if t.Error == nil {
		return ""
	}
	return t.Error.Code
}

// The whole closure on two groups: while the copy runs, both groups refuse an ordinary role, have no session, the service role still gets in, and the record says stage
// copying; afterwards the limits and the comments are back and the record is gone (rules 2 and 3, sections 8 and 9).
func TestIntegrationClosureHappyPath(t *testing.T) {
	var during atomic.Int32
	var c *closureCluster
	c = newClosureCluster(t, func(ctx context.Context, env *task.Env, g closureGroup) error {
		in := c.in[g.Instance]
		r := c.inspect(g.Instance)
		if r.ConnLimit != 0 || r.Stamp == nil || r.Stamp.Task != env.Task.ID || r.Sessions+r.ServiceSessions != 0 || r.Workers != 0 {
			t.Errorf("group %d during the copy: %+v", g.Group, r)
		}
		if _, err := appConn(ctx, in, "shop"); pgCode(err) != "53300" {
			t.Errorf("group %d: an ordinary role during the copy: %v", g.Group, err)
		}
		svc, err := pgx.Connect(ctx, in.DSN("shop"))
		if err != nil {
			t.Errorf("group %d: the service role during the copy: %v", g.Group, err)
		} else {
			_ = svc.Close(ctx)
		}
		rec, err := c.o.readClosure(ctx, "shop")
		if err != nil || rec == nil || rec.Stage != clonesnap.StageCopying || len(rec.Groups) != 2 || rec.Task != env.Task.ID {
			t.Errorf("the record during the copy: %+v %v", rec, err)
		} else {
			for _, gr := range rec.Groups {
				if gr.OrigLimit != 20 || gr.OrigComment == nil || *gr.OrigComment != "my shop" || gr.State != clonesnap.GroupCopying {
					t.Errorf("the group record: %+v", gr)
				}
			}
		}
		during.Add(1)
		return nil
	})
	// An application session on each group before the closure is ended by it.
	var apps []*pgx.Conn
	for _, in := range c.in {
		a, err := appConn(context.Background(), in, "shop")
		if err != nil {
			t.Fatal(err)
		}
		apps = append(apps, a)
	}
	tk := c.run()
	if tk.State != task.Done || during.Load() != 2 {
		t.Fatalf("the task: %s %+v, copies %d", tk.State, tk.Error, during.Load())
	}
	for _, a := range apps {
		if a.Ping(context.Background()) == nil {
			t.Fatal("an application session survived the closure")
		}
	}
	c.requireOpen("after the closure")
	for _, in := range c.in {
		a, err := appConn(context.Background(), in, "shop")
		if err != nil {
			t.Fatalf("an ordinary role after the closure: %v", err)
		}
		_ = a.Close(context.Background())
	}
}

// A copy that fails reopens the source on every group by the OnFail hook, and a topology that changed between two phases stops the task with layout_changed and reopens it
// (8.3: the task never carries on across a change).
func TestIntegrationClosureFailuresReopen(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	c := newClosureCluster(t, func(context.Context, *task.Env, closureGroup) error {
		if fail.Load() {
			return errors.New("the copy statement failed")
		}
		return nil
	})
	tk := c.run()
	if tk.State != task.Failed || errCode(tk) != "step_failed" {
		t.Fatalf("a failed copy: %s %+v", tk.State, tk.Error)
	}
	c.requireOpen("after a failed copy")

	// A failover between the door and the quiet: instance 12 is now the primary of group 1 as far as the catalog says.
	fail.Store(false)
	var moved atomic.Bool
	c.after = func(g closureGroup, kind string) {
		if kind == clonesnap.StepDoor && moved.CompareAndSwap(false, true) {
			c.setFP(func(f *clonesnap.Fingerprint) { f.Term++ })
		}
	}
	tk = c.run()
	if tk.State != task.Failed || errCode(tk) != string(problem.LayoutChanged) || !strings.Contains(tk.Error.Message, "catalog term") {
		t.Fatalf("a topology that changed: %s %+v", tk.State, tk.Error)
	}
	// The primary of group 1 is on another instance now: the reopening finds it from the topology, not from the record.
	c.after = nil
	c.setFP(func(f *clonesnap.Fingerprint) { f.Term-- })
	moved.Store(false)
	c.after = func(g closureGroup, kind string) {
		if kind == clonesnap.StepQuiet && moved.CompareAndSwap(false, true) {
			c.setFP(func(f *clonesnap.Fingerprint) { f.Primaries[0].Server = "b" })
		}
	}
	tk = c.run()
	if tk.State != task.Failed || errCode(tk) != string(problem.LayoutChanged) {
		t.Fatalf("a primary that moved: %s %+v", tk.State, tk.Error)
	}
	// Group 1's primary is on a server this test cannot reach, so its reopening fails and the record stays for the startup scan and reopenDatabase.
	if rec, _ := c.o.readClosure(context.Background(), "shop"); rec == nil {
		t.Fatal("the record of a group that could not be reopened was removed")
	}
	c.after = nil
	c.setFP(func(f *clonesnap.Fingerprint) { f.Primaries[0].Server = "a" })
	if err := c.o.reopenDatabase(context.Background(), "shop"); err != nil {
		t.Fatalf("reopenDatabase: %v", err)
	}
	c.requireOpen("after the reopening")
}

// Rule 3: a prepared transaction that is not the extension's stops the task, is named (gid, owner, age) and is never rolled back; the source is reopened.
func TestIntegrationClosureInDoubtTransaction(t *testing.T) {
	c := newClosureCluster(t, func(context.Context, *task.Env, closureGroup) error {
		t.Error("the copy must not start with a prepared transaction in doubt")
		return nil
	})
	pc, err := superConn(context.Background(), c.in[12], "shop")
	if err != nil {
		t.Fatal(err)
	}
	exec1(t, pc, `BEGIN`)
	exec1(t, pc, `CREATE TABLE held (x int)`)
	exec1(t, pc, `PREPARE TRANSACTION 'users_own_2pc'`)
	_ = pc.Close(context.Background())
	tk := c.run()
	if tk.State != task.Failed || errCode(tk) != string(problem.InDoubtTransactions) || !strings.Contains(tk.Error.Message, "users_own_2pc") || !strings.Contains(tk.Error.Message, "group 2") {
		t.Fatalf("a prepared transaction in doubt: %s %+v", tk.State, tk.Error)
	}
	c.requireOpen("after an in-doubt transaction")
	var n int
	if err := c.in[12].Connect(t, "postgres").QueryRow(context.Background(), `SELECT count(*) FROM pg_prepared_xacts WHERE gid = 'users_own_2pc'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the prepared transaction of the user was rolled back: %d %v", n, err)
	}
}

// The gate of phase C: sessions that keep coming for a while (a superuser, which the limit does not keep out) are ended in every round, and the copy starts only when one
// round finds both groups quiet; the copy then sees no session.
func TestIntegrationClosureWaitsForQuiet(t *testing.T) {
	var c *closureCluster
	var copies atomic.Int32
	c = newClosureCluster(t, func(ctx context.Context, env *task.Env, g closureGroup) error {
		copies.Add(1)
		if r := c.inspect(g.Instance); r.Sessions+r.ServiceSessions+r.Workers != 0 {
			t.Errorf("group %d: a session at the start of the copy: %+v", g.Group, r)
		}
		return nil
	})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for id, in := range c.in {
		wg.Add(1)
		go func(id int, in *pgtest.Instance) {
			defer wg.Done()
			deadline := time.Now().Add(900 * time.Millisecond)
			for time.Now().Before(deadline) {
				select {
				case <-stop:
					return
				default:
				}
				if conn, err := superConn(context.Background(), in, "shop"); err == nil {
					time.Sleep(50 * time.Millisecond)
					_ = conn.Close(context.Background())
				}
			}
		}(id, in)
	}
	tk := c.run()
	close(stop)
	wg.Wait()
	if tk.State != task.Done || copies.Load() != 2 {
		t.Fatalf("the task: %s %+v, copies %d", tk.State, tk.Error, copies.Load())
	}
	c.requireOpen("after the wait for quiet")
}

// The watch of 8.4: a failover that starts during the copy, and the end of the time, cancel the copy statement, reopen the source and fail the task with the reason.
func TestIntegrationClosureWatch(t *testing.T) {
	closureWatchEvery = 50 * time.Millisecond
	defer func() { closureWatchEvery = time.Second }()
	var c *closureCluster
	var mode atomic.Int32 // 1: a failover starts; 2: the deadline passes
	var cancelled atomic.Int32
	c = newClosureCluster(t, func(ctx context.Context, env *task.Env, g closureGroup) error {
		sys := c.in[11].Connect(t, sysdb.Database)
		switch mode.Load() {
		case 1:
			if g.Group == 1 {
				exec1(t, sys, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by) VALUES ('server.failover', 'running', 'server', 'a', 'test')`)
			}
		case 2:
			if g.Group == 1 {
				exec1(t, sys, `UPDATE kingres_cp.db_closure SET deadline_at = now() - interval '1 second' WHERE database_name = 'shop'`)
			}
		}
		select {
		case <-ctx.Done():
			cancelled.Add(1)
			return ctx.Err()
		case <-time.After(10 * time.Second):
			return errors.New("the watch did not cancel the copy")
		}
	})
	mode.Store(1)
	tk := c.run()
	if tk.State != task.Failed || errCode(tk) != string(problem.LayoutChanged) || !strings.Contains(tk.Error.Message, "failover") || cancelled.Load() != 2 {
		t.Fatalf("a failover during the copy: %s %+v, cancelled %d", tk.State, tk.Error, cancelled.Load())
	}
	c.requireOpen("after a failover during the copy")
	exec1(t, c.in[11].Connect(t, sysdb.Database), `DELETE FROM kingres_cp.task WHERE kind = 'server.failover'`)
	cancelled.Store(0)
	mode.Store(2)
	tk = c.run()
	if tk.State != task.Failed || errCode(tk) != string(problem.ClosureDeadline) || cancelled.Load() != 2 {
		t.Fatalf("the end of the time: %s %+v, cancelled %d", tk.State, tk.Error, cancelled.Load())
	}
	c.requireOpen("after the deadline")
}

// A database that is closed already is refused (a record, or a stamp without one), and two closures that start together cannot both write the record.
func TestIntegrationClosureRefusesAClosedDatabase(t *testing.T) {
	c := newClosureCluster(t, func(context.Context, *task.Env, closureGroup) error { return nil })
	ctx := context.Background()
	mk := func(id int64, nonce string) *closureEngine {
		return &closureEngine{o: c.o, net: c, db: "shop", task: id, nonce: nonce, reason: clonesnap.ReasonClone}
	}
	if _, err := mk(5, "aaaaaaaaaaaa").Begin(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	// The same task again goes on from its record; another task is refused.
	if _, err := mk(5, "aaaaaaaaaaaa").Begin(ctx, time.Hour); err != nil {
		t.Fatalf("the same task again: %v", err)
	}
	_, err := mk(6, "bbbbbbbbbbbb").Begin(ctx, time.Hour)
	var ce *closureError
	if !errors.As(err, &ce) || ce.code != problem.DatabaseClosed {
		t.Fatalf("another task: %v", err)
	}
	if err := c.o.reopenDatabase(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	c.requireOpen("after reopening a record")
	// A stamp on one group with no record refuses a new closure and names the task.
	lim := 20
	if _, err := c.o.CloneStepLocal(ctx, clonesnap.StepRequest{Kind: clonesnap.StepDoor, Instance: 12, Database: "shop", Params: clonesnap.StepParams{Task: 9, Nonce: "cccccccccccc", OrigLimit: &lim}}); err != nil {
		t.Fatal(err)
	}
	_, err = mk(10, "dddddddddddd").Begin(ctx, time.Hour)
	if !errors.As(err, &ce) || ce.code != problem.DatabaseClosed || !strings.Contains(ce.msg, "task 9") {
		t.Fatalf("a stamp without a record: %v", err)
	}
	// Two at once: one record.
	if err := c.o.reopenDatabase(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	// The original comment is lost only in this case (the stamp holds the limit and not the comment): the test puts it back.
	if r := c.inspect(12); r.ConnLimit != 20 || r.Stamp != nil || r.Comment != nil {
		t.Fatalf("after reopening a stamp: %+v", r)
	}
	exec1(t, c.in[12].Connect(t, "postgres"), `COMMENT ON DATABASE shop IS 'my shop'`)
	c.requireOpen("after reopening a stamp")
	var wg sync.WaitGroup
	var won atomic.Int32
	for i := int64(20); i < 24; i++ {
		wg.Add(1)
		go func(i int64) {
			defer wg.Done()
			if _, err := mk(i, fmt.Sprintf("%012d", i)).Begin(ctx, time.Hour); err == nil {
				won.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d closures wrote a record for one database", won.Load())
	}
}

// reopenDatabase (9.3) and the startup scan (9.1): a task that is alive is named and refused (409 closure_task_running); a closed database with no record is reopened from
// the stamps (the original limit goes back, the comment is cleared); an open database is 404; the scan reopens what a finished task left and lists a stamp that has no record.
func TestIntegrationReopenAndScan(t *testing.T) {
	c := newClosureCluster(t, func(context.Context, *task.Env, closureGroup) error { return nil })
	ctx := context.Background()
	// An open database is not closed.
	if _, err := c.o.ReopenDatabase(ctx, "shop", "admin"); problemCode(err) != problem.NotFound {
		t.Fatalf("an open database: %v", err)
	}
	// A closure of a task that is alive.
	tk, err := c.eng.Submit(ctx, testClosureKind, task.Subject{Type: "database", ID: "shop"}, closureInput{Database: "shop", Nonce: "0123456789ab", Reason: clonesnap.ReasonClone}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	e := &closureEngine{o: c.o, net: c, db: "shop", task: tk.ID, nonce: "0123456789ab", reason: clonesnap.ReasonClone}
	if _, err := e.Begin(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := e.Door(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.o.ReopenDatabase(ctx, "shop", "admin"); problemCode(err) != problem.ClosureTaskRunning || !strings.Contains(err.Error(), fmt.Sprint(tk.ID)) {
		t.Fatalf("a closure whose task is alive: %v", err)
	}
	if scan, err := c.o.ScanClosures(ctx); err != nil || len(scan.Reopened) != 0 || len(scan.Stale) != 0 {
		t.Fatalf("the scan must leave a closure whose task is alive: %+v %v", scan, err)
	}
	// The task ends (a cancel of a task that has not run) and the scan reopens the database by the task database.reopen.
	if err := c.eng.Cancel(ctx, tk.ID); err != nil {
		t.Fatal(err)
	}
	scan, err := c.o.ScanClosures(ctx)
	if err != nil || len(scan.Reopened) != 1 || scan.Reopened[0] != "shop" {
		t.Fatalf("the scan: %+v %v", scan, err)
	}
	c.o.Wait()
	c.requireOpen("after the scan")

	// The record is lost (the last rows of the system database after an asynchronous failover): the stamps remain.
	e2 := &closureEngine{o: c.o, net: c, db: "shop", task: 31, nonce: "eeeeeeeeeeee", reason: clonesnap.ReasonSnapshot}
	if _, err := e2.Begin(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := e2.Door(ctx); err != nil {
		t.Fatal(err)
	}
	exec1(t, c.in[11].Connect(t, sysdb.Database), `DELETE FROM kingres_cp.db_closure WHERE database_name = 'shop'`)
	scan, err = c.o.ScanClosures(ctx)
	if err != nil || len(scan.Stale) != 1 || scan.Stale[0] != "shop" || len(scan.Reopened) != 0 {
		t.Fatalf("a stamp with no record: %+v %v", scan, err)
	}
	if _, err := c.o.ReopenDatabase(ctx, "shop", "admin"); err != nil {
		t.Fatal(err)
	}
	c.o.Wait()
	for id := range c.in {
		r := c.inspect(id)
		if r.ConnLimit != 20 || r.Stamp != nil || r.Comment != nil {
			t.Fatalf("instance %d after the reopening by the stamp (the original comment is lost only in this case): %+v", id, r)
		}
	}
	if scan, err := c.o.ScanClosures(ctx); err != nil || len(scan.Stale)+len(scan.Reopened) != 0 {
		t.Fatalf("nothing is left for the scan: %+v %v", scan, err)
	}
}
