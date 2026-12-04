// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The decisions of the stop of the automatic prewarm, against a fake of the operating system and a fake session: no PostgreSQL and no signal is
// involved, so every refusal of step 2 of the design can be provoked, and the test says what was signalled. The same action against a real instance
// is in autoprewarm_pg_test.go.

type fakeRows struct {
	rows [][]any
	i    int
}

func (r *fakeRows) Close()                                       {}
func (r *fakeRows) Err() error                                   { return nil }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRows) Values() ([]any, error)                       { return nil, nil }
func (r *fakeRows) RawValues() [][]byte                          { return nil }
func (r *fakeRows) Conn() *pgx.Conn                              { return nil }
func (r *fakeRows) TypeMap() *pgtype.Map                         { return nil }
func (r *fakeRows) Next() bool                                   { r.i++; return r.i <= len(r.rows) }
func (r *fakeRows) Scan(dest ...any) error {
	row := r.rows[r.i-1]
	for i, d := range dest {
		switch p := d.(type) {
		case *string:
			*p = row[i].(string)
		case *bool:
			*p = row[i].(bool)
		case *int32:
			*p = int32(row[i].(int))
		}
	}
	return nil
}

type fakeRow struct{ vals []any }

func (r fakeRow) Scan(dest ...any) error {
	for i, d := range dest {
		switch p := d.(type) {
		case *int:
			*p = r.vals[i].(int)
		case **string:
			if s, ok := r.vals[i].(string); ok {
				*p = &s
			}
		}
	}
	return nil
}

// fakeDB is the session: the settings of the library and how many workers there are.
type fakeDB struct {
	preload    string
	workers    []int // the number of workers seen at each successive reading; the last one repeats
	reads      int
	terminate  int  // how many workers the terminate statement ends
	stays      bool // the workers are still there after the statement
	terminated bool
}

func (d *fakeDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "pg_terminate_backend"):
		d.terminated = true
		var rows [][]any
		for i := 0; i < d.terminate; i++ {
			rows = append(rows, []any{100 + i, true})
		}
		return &fakeRows{rows: rows}, nil
	case strings.Contains(sql, "pg_settings"):
		return &fakeRows{rows: [][]any{{"shared_preload_libraries", d.preload, false}, {"max_worker_processes", "16", false}, {"pg_prewarm.autoprewarm", "on", false}, {"pg_prewarm.autoprewarm_interval", "300", false}}}, nil
	}
	return nil, errors.New("unexpected statement " + sql)
}

func (d *fakeDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "pg_stat_activity") {
		n := d.workers[len(d.workers)-1]
		if d.reads < len(d.workers) {
			n = d.workers[d.reads]
		}
		d.reads++
		if d.terminated && !d.stays {
			n = 0
		}
		return fakeRow{vals: []any{n, 0, "warm"}}
	}
	return fakeRow{vals: nil}
}

func (d *fakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d *fakeDB) Close(context.Context) error { return nil }

type fakeInst struct {
	db      *fakeDB
	openErr error
}

func (f *fakeInst) List() []InstanceRef { return []InstanceRef{{ID: 1, Port: 1, Role: "primary"}} }
func (f *fakeInst) Open(context.Context, InstanceRef, string, SessionKind, time.Duration, time.Duration) (Conn, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	return f.db, nil
}

// fakeProcs is the operating system: a postmaster, its children, and what a handle says.
type fakeProcs struct {
	pmErr     error
	kids      []Proc
	infoOf    map[int]Proc // what the handle reads; absent: the process as listed
	infoErr   error
	signalled []int
	pinned    map[int]*fakePin
	lingers   bool // the leader does not end after the signal
}

type fakePin struct {
	p    *fakeProcs
	pid  int
	gone bool
}

func (f *fakeProcs) Postmaster(string) (int, error) { return 10, f.pmErr }
func (f *fakeProcs) Children(int) ([]Proc, error)   { return f.kids, nil }
func (f *fakeProcs) UID() int                       { return 1000 }
func (f *fakeProcs) Pin(pid int) (Pinned, error) {
	if f.pinned == nil {
		f.pinned = map[int]*fakePin{}
	}
	pp := &fakePin{p: f, pid: pid}
	f.pinned[pid] = pp
	return pp, nil
}
func (p *fakePin) Info() (Proc, error) {
	if p.p.infoErr != nil {
		return Proc{}, p.p.infoErr
	}
	if x, ok := p.p.infoOf[p.pid]; ok {
		return x, nil
	}
	for _, k := range p.p.kids {
		if k.PID == p.pid {
			return k, nil
		}
	}
	return Proc{}, errors.New("gone")
}
func (p *fakePin) Terminate() error {
	if p.p.lingers {
		p.p.signalled = append(p.p.signalled, p.pid)
		return nil
	}

	p.p.signalled = append(p.p.signalled, p.pid)
	p.gone = true
	return nil
}
func (p *fakePin) Gone() bool { return p.gone }
func (p *fakePin) Close()     {}

var leader = Proc{PID: 20, PPID: 10, Title: "postgres: autoprewarm leader", UID: 1000}

func newStopServer(db *fakeDB, procs *fakeProcs) *Server {
	return &Server{Instances: &fakeInst{db: db}, DataDir: func(int) (string, error) { return "/data", nil }, Procs: procs, Sleep: func(time.Duration) {}, BusyWait: 10 * time.Millisecond}
}

func stopOneLine(t *testing.T, s *Server) wire.AutoPrewarmStopLine {
	t.Helper()
	r := s.StopAutoPrewarm(context.Background(), wire.AutoPrewarmStopRequest{WaitSeconds: 1})
	if len(r.Instances) != 1 {
		t.Fatalf("lines %+v", r.Instances)
	}
	return r.Instances[0]
}

// The happy path: a worker is seen, the leader is found and pinned, it is signalled, the worker is ended by type, and the action waits until none is left.
func TestStopSignalsTheLeaderOnceAndEndsTheWorker(t *testing.T) {
	db := &fakeDB{preload: "kingres_shard,pg_prewarm", workers: []int{1}, terminate: 1}
	ps := &fakeProcs{kids: []Proc{{PID: 30, PPID: 10, Title: "postgres: checkpointer", UID: 1000}, leader}}
	l := stopOneLine(t, newStopServer(db, ps))
	if l.Outcome != StopStopped || l.WorkersEnded != 1 || !l.LeaderSignaled || len(ps.signalled) != 1 || ps.signalled[0] != 20 || !db.terminated {
		t.Fatalf("line %+v, signalled %v", l, ps.signalled)
	}
}

// A cluster_name puts its name between the two parts of the title.
func TestTheLeaderIsRecognisedWithAClusterName(t *testing.T) {
	for title, want := range map[string]bool{
		"postgres: autoprewarm leader":                    true,
		"postgres: main: autoprewarm leader":              true,
		"postgres: autoprewarm worker":                    false,
		"postgres: main: autoprewarm worker":              false,
		"postgres: autoprewarm leader extra":              false,
		"autoprewarm leader":                              false,
		"postgres: kingres: bgworker: autoprewarm leader": true,
	} {
		if leaderTitle(title) != want {
			t.Errorf("%q: %v", title, !want)
		}
	}
}

// Step 1: no worker twice (the moment between two workers is covered by the second look) is noLoadRunning, and nothing is signalled; a worker that
// shows only at the second look is a load.
func TestNoLoadRunningSignalsNothingAndTheSecondLookCatchesTheGapBetweenWorkers(t *testing.T) {
	ps := &fakeProcs{kids: []Proc{leader}}
	l := stopOneLine(t, newStopServer(&fakeDB{preload: "pg_prewarm", workers: []int{0}}, ps))
	if l.Outcome != StopNoLoadRunning || len(ps.signalled) != 0 || l.LeaderSignaled {
		t.Fatalf("line %+v signalled %v", l, ps.signalled)
	}
	ps = &fakeProcs{kids: []Proc{leader}}
	db := &fakeDB{preload: "pg_prewarm", workers: []int{0, 1}, terminate: 1}
	if l := stopOneLine(t, newStopServer(db, ps)); l.Outcome != StopStopped || len(ps.signalled) != 1 {
		t.Fatalf("a worker that appears at the second look: %+v", l)
	}
}

func TestAnInstanceWithoutTheLibraryIsNotLoadedAndNothingIsSignalled(t *testing.T) {
	ps := &fakeProcs{kids: []Proc{leader}}
	l := stopOneLine(t, newStopServer(&fakeDB{preload: "kingres_shard", workers: []int{1}}, ps))
	if l.Outcome != StopNotLoaded || len(ps.signalled) != 0 {
		t.Fatalf("line %+v", l)
	}
}

// Every unexpected finding of step 2 ends the action with failed and its reason, and nothing is signalled.
func TestEveryRefusalOfTheLeaderCheckSignalsNothing(t *testing.T) {
	cases := map[string]struct {
		ps   *fakeProcs
		want string
	}{
		"no postmaster":      {&fakeProcs{pmErr: errors.New("no postmaster.pid"), kids: []Proc{leader}}, "postmaster"},
		"no leader":          {&fakeProcs{kids: []Proc{{PID: 30, PPID: 10, Title: "postgres: autoprewarm worker", UID: 1000}}}, "no autoprewarm leader"},
		"two candidates":     {&fakeProcs{kids: []Proc{leader, {PID: 21, PPID: 10, Title: "postgres: main: autoprewarm leader", UID: 1000}}}, "more than one"},
		"another owner":      {&fakeProcs{kids: []Proc{{PID: 20, PPID: 10, Title: "postgres: autoprewarm leader", UID: 0}}}, "no autoprewarm leader"},
		"the title changed":  {&fakeProcs{kids: []Proc{leader}, infoOf: map[int]Proc{20: {PID: 20, PPID: 10, Title: "postgres: walwriter", UID: 1000}}}, "changed"},
		"the parent changed": {&fakeProcs{kids: []Proc{leader}, infoOf: map[int]Proc{20: {PID: 20, PPID: 99, Title: leader.Title, UID: 1000}}}, "changed"},
		"the owner changed":  {&fakeProcs{kids: []Proc{leader}, infoOf: map[int]Proc{20: {PID: 20, PPID: 10, Title: leader.Title, UID: 0}}}, "changed"},
		"the handle is gone": {&fakeProcs{kids: []Proc{leader}, infoErr: errors.New("gone")}, "changed"},
	}
	for name, c := range cases {
		db := &fakeDB{preload: "pg_prewarm", workers: []int{1}, terminate: 1}
		l := stopOneLine(t, newStopServer(db, c.ps))
		if l.Outcome != StopFailed || !strings.Contains(l.Reason, c.want) || len(c.ps.signalled) != 0 || l.LeaderSignaled || db.terminated {
			t.Errorf("%s: line %+v, signalled %v, worker ended %v", name, l, c.ps.signalled, db.terminated)
		}
	}
	// No data directory known: nothing to look at.
	s := newStopServer(&fakeDB{preload: "pg_prewarm", workers: []int{1}}, &fakeProcs{kids: []Proc{leader}})
	s.DataDir = nil
	if l := stopOneLine(t, s); l.Outcome != StopFailed {
		t.Errorf("without a data directory: %+v", l)
	}
}

// A load that is still there after the wait is failed, and nothing else is tried; an instance that cannot be reached is unreachable.
func TestALoadThatStaysIsFailedAndAnUnreachableInstanceSaysSo(t *testing.T) {
	// The terminate statement ends no worker and the worker count stays one.
	db := &fakeDB{preload: "pg_prewarm", workers: []int{1}, terminate: 0, stays: true}
	db.terminated = false
	ps := &fakeProcs{kids: []Proc{leader}}
	s := newStopServer(db, ps)
	calls := 0
	s.Sleep = func(time.Duration) { calls++ }
	// A deadline that is already over makes the loop answer at its first check.
	r := s.stopOne(context.Background(), InstanceRef{ID: 1}, -time.Second)
	if r.Outcome != StopFailed || !strings.Contains(r.Reason, "still there") || len(ps.signalled) != 1 {
		t.Fatalf("line %+v signalled %v", r, ps.signalled)
	}
	s = newStopServer(db, ps)
	s.Instances = &fakeInst{openErr: errors.New("refused")}
	if l := stopOneLine(t, s); l.Outcome != StopUnreachable {
		t.Errorf("unreachable: %+v", l)
	}
}

// T-A8: the stop has a session of its own. The two sessions of the semaphore (a chunk and a reading) are both taken, and the stop still opens its
// session; two stops of one instance at the same time do not both run.
func TestTheStopIsNeverBusyBecauseTheTwoSessionsAreTaken(t *testing.T) {
	s := newStopServer(&fakeDB{preload: "pg_prewarm", workers: []int{0}}, &fakeProcs{kids: []Proc{leader}})
	r1, err := s.sess(1).Acquire(context.Background(), Chunk, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r1()
	r2, err := s.sess(1).Acquire(context.Background(), Read, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r2()
	if l := stopOneLine(t, s); l.Outcome != StopNoLoadRunning {
		t.Fatalf("the stop with both sessions taken: %+v", l)
	}
	if n, stop := s.sess(1).Held(); n != 2 || stop {
		t.Errorf("held %d, stop %v: the stop did not release its own session", n, stop)
	}
	// A second stop while the first holds the session of the stop is refused, not queued behind it for ever.
	rel, err := s.sess(1).Acquire(context.Background(), Stop, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	if l := stopOneLine(t, s); l.Outcome != StopFailed || !strings.Contains(l.Reason, "another stop") {
		t.Errorf("a second stop: %+v", l)
	}
}

// Only the named instances are asked; a name that is not an instance of the server gives no line.
func TestOnlyTheNamedInstancesAreStopped(t *testing.T) {
	s := newStopServer(&fakeDB{preload: "pg_prewarm", workers: []int{0}}, &fakeProcs{kids: []Proc{leader}})
	if r := s.StopAutoPrewarm(context.Background(), wire.AutoPrewarmStopRequest{InstanceIDs: []int{7}}); len(r.Instances) != 0 {
		t.Errorf("lines for an instance that is not here: %+v", r.Instances)
	}
	if r := s.StopAutoPrewarm(context.Background(), wire.AutoPrewarmStopRequest{InstanceIDs: []int{1}}); len(r.Instances) != 1 {
		t.Errorf("lines %+v", r.Instances)
	}
}

// The action is finished only when the worker and the leader are both gone: a leader that is still there after the wait is failed.
func TestALeaderThatStaysAfterTheSignalIsFailed(t *testing.T) {
	db := &fakeDB{preload: "pg_prewarm", workers: []int{1}, terminate: 1}
	ps := &fakeProcs{kids: []Proc{leader}, lingers: true}
	r := newStopServer(db, ps).stopOne(context.Background(), InstanceRef{ID: 1}, -time.Second)
	if r.Outcome != StopFailed || !strings.Contains(r.Reason, "still there") || !r.LeaderSignaled {
		t.Fatalf("line %+v", r)
	}
}
