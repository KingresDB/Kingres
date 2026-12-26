// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// releasingPeers is the world's peers whose standbys-gone calls do what the agent of this server does with them: they take the lost standby out of
// synchronous_standby_names of the primary that runs here, and back in.
type releasingPeers struct {
	fpeers
	h *lostHarness
}

func (p releasingPeers) DeclareGone(ctx context.Context, server, gone string, ttl time.Duration) (bool, error) {
	if server == p.w.self && gone == "s1" {
		p.h.names("")
	}
	made, err := p.fpeers.DeclareGone(ctx, server, gone, ttl)
	return made && !p.h.already, err
}

func (p releasingPeers) ClearGone(ctx context.Context, server, gone string) error {
	if p.h.clearErr != nil {
		return p.h.clearErr
	}
	p.h.names(lostNames)
	return p.fpeers.ClearGone(ctx, server, gone)
}

// hookStore is the store of the task engine with a failure that a test injects into the record of a task.
type hookStore struct {
	task.Store
	create func(ctx context.Context, t task.Task, next task.Store) (task.Task, error)
}

func (s hookStore) Create(ctx context.Context, t task.Task) (task.Task, error) {
	if s.create != nil {
		return s.create(ctx, t, s.Store)
	}
	return s.Store.Create(ctx, t)
}

const lostNames = "ANY 1 (kingres_standby_1)"

// lostHarness is the failover service of the world over a real system database whose only synchronous standby is gone: every commit waits until
// this server declares the standbys of "s1" gone.
type lostHarness struct {
	s        *Service
	w        *world
	names    func(string)
	already  bool // a declaration was in force: the call makes none
	clearErr error
	create   func(ctx context.Context, t task.Task, next task.Store) (task.Task, error)
}

// lostStandby makes the harness; seed are statements run before the standby is lost (with the exclusion triggers off).
func lostStandby(t *testing.T, w *world, seed ...string) *lostHarness {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	admin := in.Connect(t, "postgres")
	if _, err := admin.Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	seeding := append([]string{"ALTER TABLE kingres_cp.task DISABLE TRIGGER USER"}, seed...)
	for _, q := range append(seeding, "ALTER TABLE kingres_cp.task ENABLE TRIGGER USER") {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	h := &lostHarness{w: w}
	var mu sync.Mutex
	h.names = func(names string) {
		mu.Lock()
		defer mu.Unlock()
		for _, q := range []string{"ALTER SYSTEM SET synchronous_standby_names = '" + names + "'", "SELECT pg_reload_conf()"} {
			if _, err := admin.Exec(context.Background(), q); err != nil {
				t.Error(err)
			}
		}
		// The reload is asynchronous: wait for a new session to see it.
		for range 100 {
			c, err := pgx.Connect(context.Background(), in.DSN("postgres"))
			if err != nil {
				t.Error(err)
				return
			}
			var got string
			err = c.QueryRow(context.Background(), "SELECT current_setting('synchronous_standby_names')").Scan(&got)
			_ = c.Close(context.Background())
			if err == nil && got == names {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Error("the setting did not change to " + names)
	}
	r := w.runner()
	r.Peers = releasingPeers{fpeers{w}, h}
	store := hookStore{Store: task.NewPGStore(conn), create: func(ctx context.Context, tk task.Task, next task.Store) (task.Task, error) {
		if h.create != nil {
			return h.create(ctx, tk, next)
		}
		return next.Create(ctx, tk)
	}}
	eng, err := task.NewEngine(store, []task.Definition{r.Definition(nil)}, task.Options{Holder: "A", Lease: 30 * time.Second, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	// The run of the task is not part of these tests.
	h.s = &Service{Conns: pgConns{in}, Runner: r, Engine: func() *task.Engine { return eng }, Background: func(func()) {}}
	h.names(lostNames)
	// Before the instance stops, its commits must not wait.
	t.Cleanup(func() { h.names("") })
	return h
}

// start runs f with a bound and fails when it waited for the lost standby.
func (h *lostHarness) start(t *testing.T, f func(ctx context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	began := time.Now()
	err := f(ctx)
	if took := time.Since(began); took > 10*time.Second || ctx.Err() != nil {
		t.Fatalf("it waited for the lost standby: %v after %s (%v)", err, took, h.w.log)
	}
	return err
}

func (h *lostHarness) automatic(ctx context.Context) error {
	_, err := h.s.StartAutomatic(ctx, "s1")
	return err
}

func (h *lostHarness) request(req Request) func(context.Context) error {
	return func(ctx context.Context) error {
		_, _, err := h.s.Start(ctx, "tester", "s1", req)
		return err
	}
}

var hard = Request{Mode: ModeHard, AllowDataLoss: true, ActorIsAdmin: true}

func (h *lostHarness) declared() bool  { return h.w.index("gone s2 s1") >= 0 }
func (h *lostHarness) takenBack() bool { return h.w.index("back s2 s1") >= 0 }

func taskRow(kind, state, subjectType, subject string) string {
	return "INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, progress, created_at, updated_at, created_by) VALUES ('" +
		kind + "', '" + state + "', '" + subjectType + "', '" + subject + "', '{}', '{}', now(), now(), 'seed')"
}

// The task of a failover of a vanished server is recorded in a system database that may wait for a synchronous standby on that very server; the step
// that stops the waiting (F0b) is a step of that task. The standbys are declared gone on this server before the task is recorded or resumed.
func TestFailoverOfALostServerDoesNotWaitForItsStandbyOfTheSystemDatabase(t *testing.T) {
	paused := taskRow(KindFailover, "paused", SubjectType, "s1")
	for _, c := range []struct {
		name  string
		seed  []string
		start func(h *lostHarness) func(context.Context) error
	}{
		{"automatic", nil, func(h *lostHarness) func(context.Context) error { return h.automatic }},
		{"request", nil, func(h *lostHarness) func(context.Context) error { return h.request(hard) }},
		{"resume", []string{paused}, func(h *lostHarness) func(context.Context) error { return h.request(hard) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := lostStandby(t, newWorld(), c.seed...)
			if err := h.start(t, c.start(h)); err != nil {
				t.Fatalf("%v (%v)", err, h.w.log)
			}
			if !h.declared() || h.takenBack() {
				t.Fatalf("declared gone and kept: %v", h.w.log)
			}
		})
	}
}

// A failover that the database refuses changes no list: the exclusions are read, in a transaction that is rolled back, before the release.
func TestARefusedFailoverReleasesNothing(t *testing.T) {
	rebalance := taskRow("rebalance", "running", "cluster", "cluster")
	paused := taskRow(KindFailover, "paused", SubjectType, "s1")
	for _, c := range []struct {
		name  string
		seed  []string
		start func(h *lostHarness) func(context.Context) error
		code  problem.Code
		want  error
	}{
		{"a rebalance runs, request", []string{rebalance}, func(h *lostHarness) func(context.Context) error { return h.request(hard) }, "", nil},
		{"a rebalance runs, automatic", []string{rebalance}, func(h *lostHarness) func(context.Context) error { return h.automatic }, "", nil},
		{"a rebalance runs, resume", []string{paused, rebalance}, func(h *lostHarness) func(context.Context) error { return h.request(hard) }, "", nil},
		{"a task of a database", []string{taskRow("database.create", "running", "database", "d1")},
			func(h *lostHarness) func(context.Context) error { return h.request(hard) }, "", nil},
		{"the subject is busy", []string{taskRow("test.other", "running", SubjectType, "s1")},
			func(h *lostHarness) func(context.Context) error { return h.request(hard) }, problem.FailoverInProgress, nil},
		{"the subject is busy, automatic", []string{taskRow("test.other", "running", SubjectType, "s1")},
			func(h *lostHarness) func(context.Context) error { return h.automatic }, "", task.ErrSubjectBusy},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := lostStandby(t, newWorld(), c.seed...)
			err := h.start(t, c.start(h))
			var p *problem.Problem
			switch {
			case err == nil:
				t.Fatal("it was not refused")
			case c.want != nil && !errors.Is(err, c.want):
				t.Fatalf("%v", err)
			case c.code != "" && (!errors.As(err, &p) || p.Code != c.code):
				t.Fatalf("%v", err)
			}
			if h.declared() {
				t.Fatalf("released for a refused failover (%v): %v", err, h.w.log)
			}
		})
	}
}

// A record that fails after the release takes back what this call declared, unless a failover is unfinished, and only its own declaration.
func TestAFailedRecordTakesBackTheRelease(t *testing.T) {
	dbErr := errors.New("the connection is lost")
	fail := func(context.Context, task.Task, task.Store) (task.Task, error) { return task.Task{}, dbErr }
	committed := func(ctx context.Context, tk task.Task, next task.Store) (task.Task, error) {
		if _, err := next.Create(ctx, tk); err != nil {
			return task.Task{}, err
		}
		return task.Task{}, dbErr // the answer of the commit is lost
	}
	for _, c := range []struct {
		name     string
		create   func(context.Context, task.Task, task.Store) (task.Task, error)
		already  bool
		clearErr error
		back     bool
	}{
		{"a database error", fail, false, nil, true},
		{"the task was recorded although an error came back", committed, false, nil, false},
		{"a declaration was in force before", fail, true, nil, false},
		{"the take back fails", fail, false, errors.New("no answer"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := lostStandby(t, newWorld())
			h.create, h.already, h.clearErr = c.create, c.already, c.clearErr
			if err := h.start(t, h.automatic); !errors.Is(err, dbErr) {
				t.Fatalf("%v", err)
			}
			if !h.declared() || h.takenBack() != c.back {
				t.Fatalf("declared %v, taken back %v, want %v: %v", h.declared(), h.takenBack(), c.back, h.w.log)
			}
		})
	}
}

// Two calls at once: the one that loses does not take back the declaration that the recorded task relies on.
func TestTwoStartsAtOnceKeepTheRelease(t *testing.T) {
	h := lostStandby(t, newWorld())
	errs := make(chan error, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for range 2 {
		go func() { errs <- h.automatic(ctx) }()
	}
	a, b := <-errs, <-errs
	if (a == nil) == (b == nil) {
		t.Fatalf("exactly one starts: %v / %v", a, b)
	}
	if ctx.Err() != nil || h.takenBack() {
		t.Fatalf("%v %v", ctx.Err(), h.w.log)
	}
}

// A dry run and a request that needs a decision record nothing and release nothing.
func TestNoReleaseWithoutARecord(t *testing.T) {
	w := newWorld()
	w.facts = GroupFacts{PrimaryPlanned: 1} // the group ran without its synchronous standby: possible loss
	h := lostStandby(t, w)
	dry := hard
	dry.DryRun = true
	if err := h.start(t, h.request(dry)); err != nil {
		t.Fatal(err)
	}
	var p *problem.Problem
	if err := h.start(t, h.request(Request{Mode: ModeHard})); !errors.As(err, &p) || p.Code != problem.FailoverNeedsDecision {
		t.Fatalf("%v", err)
	}
	if h.declared() {
		t.Fatalf("released: %v", w.log)
	}
}

// Nothing is released for a server that is live, for this server, or for a failover that the checks refuse.
func TestReleaseStandbysOnlyForALostServer(t *testing.T) {
	ctx := context.Background()
	w := newWorld()
	s := &Service{Runner: w.runner()}
	w.live["s1"] = "live"
	s.ReleaseStandbys(ctx, "s1")
	s.ReleaseStandbys(ctx, "s2")
	if w.index("gone ") >= 0 {
		t.Fatalf("released for a live server or for this server: %v", w.log)
	}

	w = newWorld()
	w.standbys = nil // no standby can take over: the checks refuse
	h := lostStandby(t, w)
	if err := h.start(t, h.automatic); err == nil {
		t.Fatal("the failover of a group with no standby started")
	}
	if h.declared() {
		t.Fatalf("released for a failover that was refused: %v", w.log)
	}
}

// With a rebalance that runs, the standbys are released before it is asked to stop (a write); without one they are left to the task.
func TestStopRebalanceFirstReleasesBeforeTheStop(t *testing.T) {
	for _, running := range []bool{true, false} {
		w := newWorld()
		s := &Service{Runner: w.runner()}
		yes, err := s.StopRebalanceFirst(context.Background(), "s1", func(context.Context) (bool, error) { return running, nil },
			func(context.Context) (bool, error) { w.rec("stop"); return true, nil })
		var got []string
		for _, l := range w.log {
			if l == "stop" || strings.HasPrefix(l, "gone ") {
				got = append(got, l)
			}
		}
		want := []string{"stop"}
		if running {
			want = []string{"gone s2 s1", "stop"}
		}
		if !yes || err != nil || !slices.Equal(got, want) {
			t.Fatalf("running %v: %v %v %v", running, yes, err, got)
		}
	}
}

// The alerts of an evaluation are written after the start, which releases the standbys that their writes may wait for.
func TestAutoWritesItsAlertsAfterTheStart(t *testing.T) {
	f := &orderFake{autoFake: &autoFake{v: autoView(), stopOK: true}}
	f.v.Servers[0].Groups = append(f.v.Servers[0].Groups, 7) // a group with no ready standby
	d, err := (&Auto{P: f}).Step(context.Background())
	if err != nil || d.Start != "s1" || len(d.Blocked) != 1 {
		t.Fatalf("%+v %v", d, err)
	}
	if len(f.order) < 2 || f.order[0] != "start" || !slices.Contains(f.order, "alert failoverBlocked") {
		t.Fatalf("%v", f.order)
	}
}

type orderFake struct {
	*autoFake
	order []string
}

func (f *orderFake) Start(ctx context.Context, s string) error {
	f.order = append(f.order, "start")
	return f.autoFake.Start(ctx, s)
}

func (f *orderFake) Alert(ctx context.Context, kind, sev, subject, message string, raise bool) {
	f.order = append(f.order, "alert "+kind)
	f.autoFake.Alert(ctx, kind, sev, subject, message, raise)
}

func (f *orderFake) Settle(context.Context, bool) { f.order = append(f.order, "settle") }
