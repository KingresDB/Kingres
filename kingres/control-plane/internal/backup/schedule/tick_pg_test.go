// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package schedule_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

type call struct {
	what       string
	kind       string
	repo       int64
	scheduleID int64
	fallback   bool
	actor      string
}

type fakeStarter struct {
	mu    sync.Mutex
	calls []call
	err   error
	next  int64
}

func (f *fakeStarter) record(c call) (task.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return task.Task{}, f.err
	}
	f.calls = append(f.calls, c)
	f.next++
	return task.Task{ID: 100 + f.next}, nil
}

func (f *fakeStarter) StartRun(_ context.Context, kind string, repo, sid int64, fb bool, actor string) (task.Task, error) {
	return f.record(call{"run", kind, repo, sid, fb, actor})
}

func (f *fakeStarter) StartExpire(_ context.Context, repo int64, actor string) (task.Task, error) {
	return f.record(call{what: "expire", repo: repo, actor: actor})
}

func (f *fakeStarter) StartRestorePoint(_ context.Context, sid int64, actor string) (task.Task, error) {
	return f.record(call{what: "restorepoint", scheduleID: sid, actor: actor})
}

func (f *fakeStarter) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

type env struct {
	sys    *pgx.Conn
	st     *fakeStarter
	tk     *schedule.Ticker
	now    time.Time
	repoID int64
}

var base = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func newEnv(t *testing.T) *env {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	e := &env{sys: in.Connect(t, sysdb.Database), st: &fakeStarter{}, now: base}
	if _, err := sysdb.Migrate(ctx, e.sys); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SetEnabled(ctx, e.sys, true); err != nil {
		t.Fatal(err)
	}
	r, err := catalog.CreateRepository(ctx, e.sys, "main", "directory", []byte(`{"path":"/x"}`), []byte(`{"mode":"none"}`), "id-1", "test")
	if err != nil {
		t.Fatal(err)
	}
	e.repoID = r.ID
	e.tk = &schedule.Ticker{
		Sys:     func(ctx context.Context, f func(c *pgx.Conn) error) error { return f(e.sys) },
		Starter: e.st,
		Now:     func() time.Time { return e.now },
	}
	return e
}

func (e *env) add(t *testing.T, name, kind, cron string, next *time.Time) catalog.Schedule {
	t.Helper()
	s, err := catalog.CreateSchedule(context.Background(), e.sys, catalog.Schedule{Name: name, Enabled: true, Cron: cron, Timezone: "UTC", Kind: kind, NextRunAt: next}, "test")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *env) get(t *testing.T, id int64) catalog.Schedule {
	t.Helper()
	s, err := catalog.GetSchedule(context.Background(), e.sys, id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func tp(t time.Time) *time.Time { return &t }

func TestADueRunStartsOnceAndTheNextTimeIsCountedFromNow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.add(t, "nightly", "incremental", "0 2 * * *", tp(base.Add(-time.Minute)))
	out, err := e.tk.Once(ctx)
	if err != nil || len(out) != 1 || !out[0].Started {
		t.Fatalf("%v %+v", err, out)
	}
	if e.st.count() != 1 {
		t.Fatalf("calls: %+v", e.st.calls)
	}
	c := e.st.calls[0]
	if c.what != "run" || c.kind != "incremental" || c.repo != e.repoID || c.scheduleID != s.ID || c.actor != schedule.Actor {
		t.Fatalf("the call: %+v", c)
	}
	got := e.get(t, s.ID)
	if want := time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC); got.NextRunAt == nil || !got.NextRunAt.Equal(want) {
		t.Fatalf("next run %v, want %v", got.NextRunAt, want)
	}
	if got.LastRunAt == nil || got.LastRunID == nil || *got.LastRunID != out[0].TaskID || got.LastSkip != "" {
		t.Fatalf("the record: %+v", got)
	}
	// a second tick at the same moment starts nothing: the due time was used
	if out, _ = e.tk.Once(ctx); len(out) != 0 || e.st.count() != 1 {
		t.Fatalf("a second tick: %+v calls %d", out, e.st.count())
	}
}

func TestAScheduleThatIsNotDueStartsNothing(t *testing.T) {
	e := newEnv(t)
	e.add(t, "later", "full", "0 2 * * *", tp(base.Add(time.Minute)))
	if out, err := e.tk.Once(context.Background()); err != nil || len(out) != 0 || e.st.count() != 0 {
		t.Fatalf("%v %+v %d", err, out, e.st.count())
	}
}

func TestAMissedHourIsOneRunNotSixty(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	// a restore point every five minutes, missed by an hour (the leader was away): one start, and the next time is in the future
	s := e.add(t, "points", "restorePoint", "*/5 * * * *", tp(base.Add(-time.Hour)))
	out, err := e.tk.Once(ctx)
	if err != nil || len(out) != 1 || e.st.count() != 1 {
		t.Fatalf("%v %+v %d", err, out, e.st.count())
	}
	got := e.get(t, s.ID)
	if !got.NextRunAt.After(base) || got.NextRunAt.Sub(base) > 5*time.Minute {
		t.Fatalf("the next time %v is not within five minutes after now (%v)", got.NextRunAt, base)
	}
	for i := 0; i < 3; i++ {
		_, _ = e.tk.Once(ctx)
	}
	if e.st.count() != 1 {
		t.Fatalf("a backlog was started: %d", e.st.count())
	}
	// and when the next time comes it is one more
	e.now = got.NextRunAt.Add(time.Second)
	if _, err := e.tk.Once(ctx); err != nil || e.st.count() != 2 {
		t.Fatalf("%v %d", err, e.st.count())
	}
}

func TestEachKindStartsItsOwnTask(t *testing.T) {
	e := newEnv(t)
	past := tp(base.Add(-time.Minute))
	e.add(t, "full", "full", "0 3 * * 0", past)
	e.add(t, "points", "restorePoint", "*/30 * * * *", past)
	e.add(t, "expire", "expire", "0 4 * * *", past)
	out, err := e.tk.Once(context.Background())
	if err != nil || len(out) != 3 {
		t.Fatalf("%v %+v", err, out)
	}
	seen := map[string]call{}
	for _, c := range e.st.calls {
		seen[c.what] = c
	}
	if seen["run"].kind != "full" || seen["expire"].repo != e.repoID || seen["restorepoint"].scheduleID == 0 {
		t.Fatalf("%+v", seen)
	}
}

func TestARefusedStartIsRecordedAndTheScheduleTriesAtItsNextTime(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.add(t, "nightly", "full", "0 2 * * *", tp(base.Add(-time.Minute)))
	e.st.err = &task.ExcludedError{Kind: "backup.run", Other: "config.restart"}
	out, err := e.tk.Once(ctx)
	if err != nil || len(out) != 1 || out[0].Started || !strings.Contains(out[0].Skip, "config.restart") {
		t.Fatalf("%v %+v", err, out)
	}
	got := e.get(t, s.ID)
	if !strings.Contains(got.LastSkip, "config.restart") || got.LastSkipAt == nil || got.LastRunID != nil {
		t.Fatalf("%+v", got)
	}
	if !got.NextRunAt.After(base) {
		t.Fatalf("the due time was kept: %v", got.NextRunAt)
	}
	// the busy subject is told in words
	e.now = got.NextRunAt.Add(time.Second)
	e.st.err = task.ErrSubjectBusy
	out, _ = e.tk.Once(ctx)
	if len(out) != 1 || !strings.Contains(out[0].Skip, "still running") {
		t.Fatalf("%+v", out)
	}
	// a run that starts clears the reason
	got = e.get(t, s.ID)
	e.now = got.NextRunAt.Add(time.Second)
	e.st.err = nil
	if out, _ = e.tk.Once(ctx); len(out) != 1 || !out[0].Started {
		t.Fatalf("%+v", out)
	}
	if got = e.get(t, s.ID); got.LastSkip != "" || got.LastSkipAt != nil {
		t.Fatalf("the reason stayed: %+v", got)
	}
}

func TestNothingStartsWhileOffPausedOrUnreadable(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.add(t, "nightly", "full", "0 2 * * *", tp(base.Add(-time.Minute)))
	if err := catalog.SetEnabled(ctx, e.sys, false); err != nil {
		t.Fatal(err)
	}
	if out, err := e.tk.Once(ctx); err != nil || len(out) != 0 || e.st.count() != 0 {
		t.Fatalf("off: %v %+v", err, out)
	}
	_ = catalog.SetEnabled(ctx, e.sys, true)
	_ = catalog.SetPaused(ctx, e.sys, true)
	if out, err := e.tk.Once(ctx); err != nil || len(out) != 0 || e.st.count() != 0 {
		t.Fatalf("paused: %v %+v", err, out)
	}
	_ = catalog.SetPaused(ctx, e.sys, false)
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.cluster_setting SET value = '"yes"'::jsonb WHERE key = 'backup.enabled'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tk.Once(ctx); err == nil || e.st.count() != 0 {
		t.Fatalf("an unreadable switch started something or hid its error: %v", err)
	}
	// the due time was not used by any of these: when the feature is on again the run starts
	_ = catalog.SetEnabled(ctx, e.sys, true)
	if out, err := e.tk.Once(ctx); err != nil || len(out) != 1 {
		t.Fatalf("%v %+v", err, out)
	}
}

func TestADisabledScheduleAndANewOneDoNotStart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	off, err := catalog.CreateSchedule(ctx, e.sys, catalog.Schedule{Name: "off", Enabled: false, Cron: "0 2 * * *", Timezone: "UTC", Kind: "full", NextRunAt: tp(base.Add(-time.Hour))}, "t")
	if err != nil {
		t.Fatal(err)
	}
	fresh := e.add(t, "fresh", "full", "0 2 * * *", nil)
	if out, err := e.tk.Once(ctx); err != nil || len(out) != 0 || e.st.count() != 0 {
		t.Fatalf("%v %+v", err, out)
	}
	if g := e.get(t, off.ID); g.LastRunAt != nil {
		t.Fatalf("disabled ran: %+v", g)
	}
	// the new schedule got its first time, and it is in the future
	if g := e.get(t, fresh.ID); g.NextRunAt == nil || !g.NextRunAt.After(base) {
		t.Fatalf("no first time: %+v", g)
	}
}

func TestTwoTicksOnOneDueTimeStartOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.add(t, "nightly", "full", "0 2 * * *", tp(base.Add(-time.Minute)))
	// a second server's tick on its own connection to the same database
	c2, err := pgx.ConnectConfig(ctx, e.sys.Config())
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close(ctx)
	var wg sync.WaitGroup
	for _, c := range []*pgx.Conn{e.sys, c2} {
		c := c
		tk := schedule.Ticker{Starter: e.tk.Starter, Now: e.tk.Now, Sys: func(ctx context.Context, f func(*pgx.Conn) error) error { return f(c) }}
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = tk.Once(ctx) }()
	}
	wg.Wait()
	if e.st.count() != 1 {
		t.Fatalf("one due time started %d tasks", e.st.count())
	}
}

func TestOnlyTheLeaderTicks(t *testing.T) {
	e := newEnv(t)
	e.add(t, "nightly", "full", "0 2 * * *", tp(base.Add(-time.Minute)))
	e.tk.IsLeader = func(context.Context) bool { return false }
	if out, err := e.tk.Once(context.Background()); err != nil || len(out) != 0 || e.st.count() != 0 {
		t.Fatalf("%v %+v", err, out)
	}
}

func TestTheRepositoryOfASchedule(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	past := tp(base.Add(-time.Minute))
	// with two repositories and no default there is none to use, and the reason says so
	if _, err := catalog.CreateRepository(ctx, e.sys, "second", "directory", []byte(`{"path":"/y"}`), []byte(`{"mode":"none"}`), "id-2", "t"); err != nil {
		t.Fatal(err)
	}
	s := e.add(t, "nightly", "full", "0 2 * * *", past)
	out, err := e.tk.Once(ctx)
	if err != nil || len(out) != 1 || out[0].Started || !strings.Contains(out[0].Skip, "no default repository") {
		t.Fatalf("%v %+v", err, out)
	}
	// making one the default makes it work
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_repository SET cluster_default = true WHERE name = 'second'`); err != nil {
		t.Fatal(err)
	}
	e.now = e.get(t, s.ID).NextRunAt.Add(time.Second)
	if out, _ = e.tk.Once(ctx); len(out) != 1 || !out[0].Started || e.st.calls[0].repo == e.repoID {
		t.Fatalf("%+v %+v", out, e.st.calls)
	}
	// a schedule that names its repository uses it
	named := e.add(t, "named", "expire", "0 4 * * *", past)
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_schedule SET repository_id = $1 WHERE id = $2`, e.repoID, named.ID); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(time.Second)
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	last := e.st.calls[len(e.st.calls)-1]
	if last.what != "expire" || last.repo != e.repoID {
		t.Fatalf("%+v", last)
	}
}

func TestARowThatCannotBeReadIsRecordedAndNeverStarts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	past := tp(base.Add(-time.Minute))
	bad := e.add(t, "bad", "full", "0 2 * * *", past)
	// hand-edited rows: an expression that does not parse, a restore point every minute
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_schedule SET cron = 'nonsense' WHERE id = $1`, bad.ID); err != nil {
		t.Fatal(err)
	}
	fast := e.add(t, "fast", "restorePoint", "*/5 * * * *", past)
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_schedule SET cron = '* * * * *' WHERE id = $1`, fast.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if out, err := e.tk.Once(ctx); err != nil || len(out) != 0 || e.st.count() != 0 {
			t.Fatalf("%v %+v", err, out)
		}
	}
	if g := e.get(t, bad.ID); !strings.Contains(g.LastSkip, "cannot be used") {
		t.Fatalf("%+v", g)
	}
	if g := e.get(t, fast.ID); !strings.Contains(g.LastSkip, "more often") {
		t.Fatalf("%+v", g)
	}
}

func TestAnErrorOfTheStarterIsAReason(t *testing.T) {
	e := newEnv(t)
	e.add(t, "nightly", "full", "0 2 * * *", tp(base.Add(-time.Minute)))
	e.st.err = errors.New("the repository main is unreachable")
	out, err := e.tk.Once(context.Background())
	if err != nil || len(out) != 1 || !strings.Contains(out[0].Skip, "unreachable") {
		t.Fatalf("%v %+v", err, out)
	}
}

// The tick of the leader sends the settings of the archive to the servers that have not taken them (a server that was down when a setting changed): once for each tick while
// backup is on, never while it is off, and never on a server that is not the leader.
func TestTheTickOfTheLeaderSendsTheSettingsToTheServersThatMissedThem(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	syncs := 0
	e.tk.Sync = func(context.Context) { syncs++ }
	if _, err := e.tk.Once(ctx); err != nil || syncs != 1 {
		t.Fatalf("a tick while on: %d %v", syncs, err)
	}
	e.tk.IsLeader = func(context.Context) bool { return false }
	if _, err := e.tk.Once(ctx); err != nil || syncs != 1 {
		t.Fatalf("a tick of a server that is not the leader: %d %v", syncs, err)
	}
	e.tk.IsLeader = nil
	if err := catalog.SetEnabled(ctx, e.sys, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tk.Once(ctx); err != nil || syncs != 1 {
		t.Fatalf("a tick while off: %d %v", syncs, err)
	}
}
