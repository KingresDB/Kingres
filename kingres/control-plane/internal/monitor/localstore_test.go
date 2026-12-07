// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package monitor_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/gather"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func openLocal(t *testing.T) (*monitor.LocalStore, string) {
	t.Helper()
	// Windows may keep a just-renamed file busy for a moment (a scanner), so the removal is tried again.
	dir, err := os.MkdirTemp("", "alertstore")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50 && os.RemoveAll(dir) != nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})
	path := filepath.Join(dir, "alerts-local.json")
	l, err := monitor.OpenLocal(path, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return l, path
}

func cond(kind, sev, subject string) monitor.Condition {
	return monitor.Condition{Kind: kind, Severity: sev, Subject: subject, Message: kind + " on " + subject}
}

// The store raises an alert once, follows the severity, resolves it when the condition is gone and does not touch kinds
// that were not evaluated or scopes of another server.
func TestLocalStoreFollowsReconcileRules(t *testing.T) {
	l, _ := openLocal(t)
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	ev := map[string]bool{"diskSpaceLow": true}
	for i, sev := range []string{"warning", "critical", "critical"} {
		if err := l.Reconcile("server:h1", []monitor.Condition{cond("diskSpaceLow", sev, "server:h1")}, ev, t0.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := listLocal(t, l, "open", "")
	if len(got) != 1 || got[0].Severity != "critical" || !got[0].RaisedAt.Equal(t0) || got[0].Kind != "diskSpaceLow" {
		t.Fatalf("raised once, severity followed, first raise time kept: %+v", got)
	}
	// Another kind, not evaluated now, stays; another scope is never touched.
	if err := l.Reconcile("server:h1", []monitor.Condition{cond("memoryPressure", "warning", "server:h1")}, map[string]bool{"memoryPressure": true}, t0.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := l.Reconcile("server:h2", nil, ev, t0.Add(6*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, _ := listLocal(t, l, "open", ""); len(got) != 2 {
		t.Fatalf("two open: %+v", got)
	}
	// The disk recovers: resolved, with the time of the round.
	if err := l.Reconcile("server:h1", nil, ev, t0.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	res, _ := listLocal(t, l, "resolved", "")
	if len(res) != 1 || res[0].Kind != "diskSpaceLow" || res[0].ResolvedAt == nil || !res[0].ResolvedAt.Equal(t0.Add(10*time.Second)) {
		t.Fatalf("resolved: %+v", res)
	}
	// A condition of another server is refused.
	if err := l.Reconcile("server:h1", []monitor.Condition{cond("diskSpaceLow", "warning", "server:h2")}, ev, t0); err == nil {
		t.Error("a condition of another server was accepted")
	}
	// A database subject belongs to the scope.
	if err := l.Reconcile("server:h1", []monitor.Condition{cond("ledgerPendingTooOld", "warning", "server:h1|database:shop")}, map[string]bool{"ledgerPendingTooOld": true}, t0.Add(11*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := l.Reconcile("server:h1", nil, map[string]bool{"ledgerPendingTooOld": true}, t0.Add(12*time.Second)); err != nil {
		t.Fatal(err)
	}
	if res, _ := listLocal(t, l, "resolved", ""); len(res) != 2 {
		t.Errorf("the database alert is resolved with the server's scope: %+v", res)
	}
}

func listLocal(t *testing.T, l *monitor.LocalStore, state, severity string) ([]alertView, error) {
	t.Helper()
	monitor.SetLocal(l)
	t.Cleanup(func() { monitor.SetLocal(nil) })
	// ListAfter needs a connection for the table; the tests without PostgreSQL read the store through the exported listing.
	out := l.Alerts(state, severity, nil, 1000, 7)
	v := make([]alertView, len(out))
	for i, a := range out {
		v[i] = alertView{ID: a.ID, Kind: a.Kind, Severity: a.Severity, State: a.State, RaisedAt: a.RaisedAt, ResolvedAt: a.ResolvedAt}
	}
	return v, nil
}

type alertView struct {
	ID         int64
	Kind       string
	Severity   string
	State      string
	RaisedAt   time.Time
	ResolvedAt *time.Time
}

// An outage that ended is stored as a resolved serverDown alert with its own times; the ids are local, above the base, and
// grow.
func TestLocalStoreRecordsAnOutageAndAcknowledges(t *testing.T) {
	l, _ := openLocal(t)
	since := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	l.RecordOutage("h1", since, since.Add(time.Minute))
	l.RecordOutage("h1", since.Add(time.Hour), since.Add(time.Hour+time.Second))
	got, _ := listLocal(t, l, "resolved", "critical")
	if len(got) != 2 || got[0].RaisedAt.Before(got[1].RaisedAt) || got[0].ID <= got[1].ID || got[1].ID < monitor.LocalIDBase {
		t.Fatalf("outages: %+v", got)
	}
	if !got[1].ResolvedAt.Equal(since.Add(time.Minute)) {
		t.Errorf("the end of the outage is the time it ended: %+v", got[1])
	}
	if _, err := l.Acknowledge(got[0].ID, "alice", since); !errors.Is(err, monitor.ErrResolved) {
		t.Errorf("a resolved alert cannot be acknowledged: %v", err)
	}
	if _, err := l.Acknowledge(monitor.LocalIDBase+99, "alice", since); !errors.Is(err, monitor.ErrNotFound) {
		t.Errorf("unknown id: %v", err)
	}
	if err := l.Reconcile("server:h1", []monitor.Condition{cond("memoryPressure", "warning", "server:h1")}, map[string]bool{"memoryPressure": true}, since); err != nil {
		t.Fatal(err)
	}
	open, _ := listLocal(t, l, "open", "")
	a, err := l.Acknowledge(open[0].ID, "alice", since.Add(time.Second))
	if err != nil || a.State != "acknowledged" || a.AcknowledgedBy == nil || *a.AcknowledgedBy != "alice" {
		t.Fatalf("acknowledge: %+v %v", a, err)
	}
	again, err := l.Acknowledge(open[0].ID, "bob", since.Add(2*time.Second))
	if err != nil || *again.AcknowledgedBy != "alice" {
		t.Errorf("the first acknowledgement stays: %+v %v", again, err)
	}
	// An acknowledged alert is still the same alert when its condition goes on.
	if err := l.Reconcile("server:h1", []monitor.Condition{cond("memoryPressure", "warning", "server:h1")}, map[string]bool{"memoryPressure": true}, since.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, _ := listLocal(t, l, "acknowledged", ""); len(got) != 1 {
		t.Errorf("acknowledged: %+v", got)
	}
}

// The store keeps what it holds over a restart, and a damaged file does not stop it.
func TestLocalStoreIsKeptOverARestartAndSurvivesADamagedFile(t *testing.T) {
	l, path := openLocal(t)
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	// A round with nothing to say writes nothing.
	if err := l.Reconcile("server:h1", nil, map[string]bool{"diskSpaceLow": true}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the file was written for a round that changed nothing")
	}
	if err := l.Reconcile("server:h1", []monitor.Condition{cond("diskSpaceLow", "critical", "server:h1")}, map[string]bool{"diskSpaceLow": true}, t0); err != nil {
		t.Fatal(err)
	}
	first, _ := listLocal(t, l, "open", "")
	l2, err := monitor.OpenLocal(path, quiet)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := listLocal(t, l2, "open", "")
	if len(again) != 1 || again[0].ID != first[0].ID {
		t.Fatalf("after a restart: %+v, before %+v", again, first)
	}
	// The next id goes on from the saved counter, not from the number of alerts.
	l2.RecordOutage("h1", t0, t0.Add(time.Second))
	all, _ := listLocal(t, l2, "", "")
	if len(all) != 2 || all[0].ID == first[0].ID {
		t.Fatalf("ids: %+v", all)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	l3, err := monitor.OpenLocal(path, quiet)
	if err != nil || l3.Len() != 0 {
		t.Fatalf("a damaged file: %v %d", err, l3.Len())
	}
	if m, _ := filepath.Glob(path + ".bad-*"); len(m) != 1 {
		t.Errorf("the damaged file is not kept aside once: %v", m)
	}
	// A file whose ids repeat or run past the counter is damaged too.
	dup := `{"next":2147483650,"alerts":[{"id":2147483649,"kind":"a","subject":"server:h1","raisedAt":"2026-12-05T10:00:00Z"},{"id":2147483649,"kind":"b","subject":"server:h1","raisedAt":"2026-12-05T10:00:00Z"}]}`
	if err := os.WriteFile(path, []byte(dup), 0o600); err != nil {
		t.Fatal(err)
	}
	if l4, err := monitor.OpenLocal(path, quiet); err != nil || l4.Len() != 0 {
		t.Errorf("a file with a repeated id: %v %d", err, l4.Len())
	}
}

// The store holds at most MaxLocalAlerts: the oldest resolved alerts go first and an open alert is the last to go.
func TestLocalStoreIsBounded(t *testing.T) {
	l, _ := openLocal(t)
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if err := l.Reconcile("server:h1", []monitor.Condition{cond("diskSpaceLow", "critical", "server:h1")}, map[string]bool{"diskSpaceLow": true}, t0); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < monitor.MaxLocalAlerts+20; i++ {
		l.RecordOutage("h1", t0.Add(time.Duration(i)*time.Second), t0.Add(time.Duration(i)*time.Second+time.Millisecond))
	}
	if l.Len() != monitor.MaxLocalAlerts {
		t.Fatalf("%d alerts held, want %d", l.Len(), monitor.MaxLocalAlerts)
	}
	open, _ := listLocal(t, l, "open", "")
	if len(open) != 1 {
		t.Errorf("the open alert was dropped before the resolved ones: %+v", open)
	}
	res, _ := listLocal(t, l, "resolved", "")
	if len(res) != monitor.MaxLocalAlerts-1 || !res[0].RaisedAt.Equal(t0.Add(time.Duration(monitor.MaxLocalAlerts+19)*time.Second)) {
		t.Errorf("the newest resolved alerts are kept: %d, newest %v", len(res), res[0].RaisedAt)
	}
}

// ---------------------------------------------------------------- with PostgreSQL

func readOnlyConn(t *testing.T, in *pgtest.Instance) *pgx.Conn {
	t.Helper()
	c := in.Connect(t, "kingres_system")
	if _, err := c.Exec(context.Background(), "SET default_transaction_read_only = on"); err != nil {
		t.Fatal(err)
	}
	return c
}

func systemDB(t *testing.T) (*pgtest.Instance, *pgx.Conn) {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	c := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, c); err != nil {
		t.Fatal(err)
	}
	return in, c
}

// A refused write goes to the store, the listing shows the store's alerts next to those of the table in the order of the
// listing, an alert of the store is acknowledged by its id, and a write that works goes to the table again.
func TestAlertsOfAStandbySystemDatabaseAreKeptListedAndAcknowledged(t *testing.T) {
	in, c := systemDB(t)
	ctx := context.Background()
	l, _ := openLocal(t)
	monitor.SetLocal(l)
	t.Cleanup(func() { monitor.SetLocal(nil) })
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	// An alert of the table from before the demotion, raised earlier.
	ev := map[string]bool{"diskSpaceLow": true, "memoryPressure": true}
	if err := monitor.Reconcile(ctx, c, "h1", []monitor.Condition{cond("diskSpaceLow", "warning", "server:h1")}, ev, t0); err != nil {
		t.Fatal(err)
	}
	ro := readOnlyConn(t, in)
	// The write is refused by the table, taken by the store; no error.
	local, err := monitor.ReconcileLocal(ctx, ro, l, "server:h1", []monitor.Condition{cond("diskSpaceLow", "critical", "server:h1"), cond("memoryPressure", "warning", "server:h1")}, ev, t0.Add(time.Minute))
	if err != nil || !local {
		t.Fatalf("local %v, err %v", local, err)
	}
	// Without a store the refusal is the error, as before.
	if local, err := monitor.ReconcileLocal(ctx, ro, nil, "server:h1", nil, ev, t0); local || !monitor.IsReadOnly(err) {
		t.Errorf("without a store: %v %v", local, err)
	}
	// A cluster alert is never stored here: it is the leader's.
	if local, err := monitor.ReconcileLocal(ctx, ro, l, "cluster", nil, map[string]bool{"versionMismatch": true}, t0); local || !monitor.IsReadOnly(err) {
		t.Errorf("a cluster scope: %v %v", local, err)
	}
	// The listing shows the store's alert instead of the table's copy of the same kind and subject.
	rows, err := monitor.ListAfter(ctx, c, "", "", nil, 10, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("listing: %+v", rows)
	}
	for _, a := range rows {
		ord, id := gather.SplitAlertID(a.ID)
		if ord != 3 || id < monitor.LocalIDBase {
			t.Errorf("the alert %s has the id %d (ordinal %d, local %d)", a.Kind, a.ID, ord, id)
		}
	}
	var disk, mem = rows[0], rows[1]
	if disk.Kind != "diskSpaceLow" {
		disk, mem = mem, disk
	}
	// diskSpaceLow came from the table at t0, then the store raised its own at t0+1m: the table's copy is hidden.
	if disk.Severity != "critical" || mem.Kind != "memoryPressure" {
		t.Errorf("the store's alert hides the table's copy: %+v / %+v", disk, mem)
	}
	// Paging by the position works across the two sources.
	page1, err := monitor.ListAfter(ctx, c, "", "", nil, 1, 3)
	if err != nil || len(page1) != 1 {
		t.Fatalf("page 1: %+v %v", page1, err)
	}
	page2, err := monitor.ListAfter(ctx, c, "", "", &gather.AlertKey{Time: page1[0].RaisedAt, ID: page1[0].ID}, 5, 3)
	if err != nil || len(page2) != 1 || page2[0].ID == page1[0].ID {
		t.Fatalf("page 2: %+v %v", page2, err)
	}
	// Acknowledge by the local id of the cluster-wide id.
	_, local1 := gather.SplitAlertID(mem.ID)
	a, err := monitor.Acknowledge(ctx, c, local1, "alice", t0.Add(2*time.Minute))
	if err != nil || a.State != "acknowledged" {
		t.Fatalf("acknowledge: %+v %v", a, err)
	}
	// The table becomes writable: the store moves into it (the acknowledgement and the first raise time with it), then is empty.
	if err := l.Drain(ctx, ro); !monitor.IsReadOnly(err) || l.Len() != 2 {
		t.Fatalf("a drain into a standby: %v, %d held", err, l.Len())
	}
	if err := l.Drain(ctx, c); err != nil || l.Len() != 0 {
		t.Fatalf("drain: %v, %d held", err, l.Len())
	}
	var n int
	var sev string
	var raised time.Time
	var by *string
	if err := c.QueryRow(ctx, "SELECT count(*) FILTER (WHERE cleared_at IS NULL), max(severity) FILTER (WHERE kind = 'diskSpaceLow'), min(raised_at) FILTER (WHERE kind = 'diskSpaceLow'), max(acknowledged_by) FROM kingres_cp.alert").Scan(&n, &sev, &raised, &by); err != nil {
		t.Fatal(err)
	}
	if n != 2 || sev != "critical" || !raised.Equal(t0) || by == nil || *by != "alice" {
		t.Errorf("the table after the drain: open %d, severity %s, raised %v, by %v", n, sev, raised, by)
	}
}

type src struct {
	in *pgtest.Instance
	t  *testing.T
	ro atomic.Bool
}

func (s *src) ServiceConn(ctx context.Context, db string) (*pgx.Conn, error) {
	if s.ro.Load() {
		return readOnlyConn(s.t, s.in), nil
	}
	return s.in.Connect(s.t, db), nil
}
func (s *src) InstanceRunning(context.Context) (bool, error) { return true, nil }

// The monitor of a server whose system database is a standby: a round with a measured fault stores its alert and its outage
// in the store, the round after the table is writable moves them into the table and clears what is no longer true.
func TestMonitorKeepsTheAlertsOfAStandbyAndMovesThemWhenWritable(t *testing.T) {
	in, c := systemDB(t)
	ctx := context.Background()
	l, _ := openLocal(t)
	monitor.SetLocal(l)
	t.Cleanup(func() { monitor.SetLocal(nil) })
	s := &src{in: in, t: t}
	s.ro.Store(true)
	var disk atomic.Value
	disk.Store(96.0)
	r := &monitor.Runner{Src: s, Ring: monitor.NewRing(10, 100), Host: "h1", DataDir: t.TempDir(), System: "kingres_system", Log: quiet, Local: l,
		DiskFault: func() (float64, bool) { v := disk.Load().(float64); return v, v > 0 }}
	t0 := time.Now().Truncate(time.Second)
	for i := 0; i < 3; i++ {
		r.Once(ctx, t0.Add(time.Duration(i)*3*time.Second))
	}
	got := l.Alerts("open", "", nil, 50, 1)
	if len(got) != 1 || got[0].Kind != "diskSpaceLow" || got[0].Severity != "critical" || !got[0].RaisedAt.Equal(t0) {
		t.Fatalf("open alerts of the store after three rounds: %+v", got)
	}
	var inTable int
	if err := c.QueryRow(ctx, "SELECT count(*) FROM kingres_cp.alert").Scan(&inTable); err != nil || inTable != 0 {
		t.Fatalf("the table holds %d alerts (%v) while it is a standby", inTable, err)
	}
	// The table is writable and the disk is fine: the store moves in; the alert is then resolved by the same round.
	s.ro.Store(false)
	disk.Store(10.0)
	r.Once(ctx, t0.Add(30*time.Second))
	if l.Len() != 0 {
		t.Errorf("%d alerts still in the store", l.Len())
	}
	var open, resolved int
	if err := c.QueryRow(ctx, "SELECT count(*) FILTER (WHERE cleared_at IS NULL AND kind = 'diskSpaceLow'), count(*) FILTER (WHERE cleared_at IS NOT NULL AND kind = 'diskSpaceLow') FROM kingres_cp.alert").Scan(&open, &resolved); err != nil {
		t.Fatal(err)
	}
	if open != 0 || resolved != 1 {
		t.Errorf("table: open %d, resolved %d", open, resolved)
	}
}

func countRows(t *testing.T, c *pgx.Conn, where string) int {
	t.Helper()
	var n int
	if err := c.QueryRow(context.Background(), "SELECT count(*) FROM kingres_cp.alert WHERE "+where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A drain that ran again (the process ended between the commit and the emptying of the file) adds nothing.
func TestDrainTwiceAddsNothing(t *testing.T) {
	_, c := systemDB(t)
	ctx := context.Background()
	l, path := openLocal(t)
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	l.RecordOutage("h1", t0, t0.Add(time.Minute))
	if err := l.Reconcile("server:h1", []monitor.Condition{cond("memoryPressure", "warning", "server:h1")}, map[string]bool{"memoryPressure": true}, t0); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Drain(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, saved, 0o600); err != nil { // the file as the crash left it
		t.Fatal(err)
	}
	again, err := monitor.OpenLocal(path, quiet)
	if err != nil || again.Len() != 2 {
		t.Fatalf("reopened: %v %d", err, again.Len())
	}
	if err := again.Drain(ctx, c); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, c, "kind = 'serverDown' AND cleared_at IS NOT NULL"); n != 1 {
		t.Errorf("%d resolved outages after two drains, want 1", n)
	}
	if n := countRows(t, c, "kind = 'memoryPressure' AND cleared_at IS NULL"); n != 1 {
		t.Errorf("%d open alerts after two drains, want 1", n)
	}
}

// An alert that was open in the table when the database became a standby goes on in the store as the same alert: its raise time
// and its acknowledgement are kept, and it is resolved there when its condition has gone.
func TestStoreContinuesTheOpenAlertOfTheTable(t *testing.T) {
	in, c := systemDB(t)
	ctx := context.Background()
	l, _ := openLocal(t)
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	ev := map[string]bool{"diskSpaceLow": true, "memoryPressure": true}
	if err := monitor.Reconcile(ctx, c, "h1", []monitor.Condition{cond("diskSpaceLow", "warning", "server:h1"), cond("memoryPressure", "warning", "server:h1")}, ev, t0); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := c.QueryRow(ctx, "SELECT id FROM kingres_cp.alert WHERE kind = 'diskSpaceLow'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := monitor.Acknowledge(ctx, c, id, "alice", t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	ro := readOnlyConn(t, in)
	// Disk goes on, memory is fine again.
	local, err := monitor.ReconcileLocal(ctx, ro, l, "server:h1", []monitor.Condition{cond("diskSpaceLow", "warning", "server:h1")}, ev, t0.Add(time.Hour))
	if err != nil || !local {
		t.Fatal(local, err)
	}
	open := l.Alerts("acknowledged", "", nil, 10, 1)
	if len(open) != 1 || open[0].Kind != "diskSpaceLow" || !open[0].RaisedAt.Equal(t0) || open[0].AcknowledgedBy == nil || *open[0].AcknowledgedBy != "alice" {
		t.Fatalf("the continued alert: %+v", open)
	}
	res := l.Alerts("resolved", "", nil, 10, 1)
	if len(res) != 1 || res[0].Kind != "memoryPressure" || !res[0].RaisedAt.Equal(t0) || res[0].ResolvedAt == nil || !res[0].ResolvedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("the alert that went: %+v", res)
	}
}

// The listing keeps the size of its page when the store replaces alerts of the table, shows the resolved history of the table, and
// pages through both sources without a gap or a repeat.
func TestListingPagesAcrossTheTableAndTheStore(t *testing.T) {
	in, c := systemDB(t)
	ctx := context.Background()
	l, _ := openLocal(t)
	monitor.SetLocal(l)
	t.Cleanup(func() { monitor.SetLocal(nil) })
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	kinds := []string{"diskSpaceLow", "memoryPressure", "replicationLagHigh", "certificateExpiring"}
	ev := map[string]bool{}
	var conds []monitor.Condition
	for _, k := range kinds {
		ev[k] = true
		conds = append(conds, cond(k, "warning", "server:h1"))
	}
	// History: diskSpaceLow was raised and resolved before.
	if err := monitor.Reconcile(ctx, c, "h1", conds[:1], ev, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := monitor.Reconcile(ctx, c, "h1", nil, map[string]bool{"diskSpaceLow": true}, t0.Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for i, cd := range conds {
		if err := monitor.Reconcile(ctx, c, "h1", []monitor.Condition{cd}, map[string]bool{cd.Kind: true}, t0.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	// The store takes over the two newest.
	ro := readOnlyConn(t, in)
	if _, err := monitor.ReconcileLocal(ctx, ro, l, "server:h1", conds[2:], map[string]bool{kinds[2]: true, kinds[3]: true}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	var after *gather.AlertKey
	for page := 0; page < 10; page++ {
		got, err := monitor.ListAfter(ctx, c, "", "", after, 2, 4)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range got {
			if seen[a.ID] {
				t.Fatalf("alert %d listed twice", a.ID)
			}
			seen[a.ID] = true
		}
		if len(got) < 2 {
			break
		}
		after = &gather.AlertKey{Time: got[1].RaisedAt, ID: got[1].ID}
		if page == 0 && len(got) != 2 {
			t.Fatalf("first page has %d", len(got))
		}
	}
	// Four open alerts (two from the table, two of the store) and the resolved history of the table.
	if len(seen) != 5 {
		t.Errorf("%d alerts listed across the pages, want 5", len(seen))
	}
}

// Acknowledging an alert of the table through a standby gives the refusal that the REST layer maps to 503, not a plain failure.
func TestAcknowledgeOnAStandbyIsTheReadOnlyRefusal(t *testing.T) {
	in, c := systemDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if err := monitor.Reconcile(ctx, c, "h1", []monitor.Condition{cond("diskSpaceLow", "warning", "server:h1")}, map[string]bool{"diskSpaceLow": true}, t0); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := c.QueryRow(ctx, "SELECT id FROM kingres_cp.alert").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := monitor.Acknowledge(ctx, readOnlyConn(t, in), id, "alice", t0); !monitor.IsReadOnly(err) {
		t.Errorf("got %v", err)
	}
}
