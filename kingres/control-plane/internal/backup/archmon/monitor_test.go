// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archmon_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archmon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
)

const seg = 16 << 20

// fake is the instance manager, the reader and the alert sink of a pass.
type fake struct {
	t       *testing.T
	dir     string
	roles   map[int]instance.Role
	managed map[int]*instance.ManagedSettings
	read    map[int]archmon.Reading
	readErr map[int]error
	reloads map[int]int
	open    map[partsched.OpenAlert]string
	raised  []string
	cleared []string
}

func newFake(t *testing.T) *fake {
	return &fake{t: t, dir: t.TempDir(), roles: map[int]instance.Role{}, managed: map[int]*instance.ManagedSettings{}, read: map[int]archmon.Reading{}, readErr: map[int]error{},
		reloads: map[int]int{}, open: map[partsched.OpenAlert]string{}}
}

func (f *fake) RoleOf(id int) (instance.Role, bool, error) {
	r, ok := f.roles[id]
	if !ok {
		return instance.Role{}, false, errors.New("no role file")
	}
	return r, true, nil
}
func (f *fake) Settings(id int) (instance.ManagedSettings, error) { return *f.managed[id], nil }
func (f *fake) UpdateManaged(_ context.Context, id int, fn func(*instance.ManagedSettings) error) error {
	s := *f.managed[id]
	if err := fn(&s); err != nil {
		return err
	}
	f.managed[id] = &s
	return nil
}
func (f *fake) Reload(_ context.Context, id int) error {
	f.reloads[id]++
	rd := f.read[id] // the reload takes the file
	rd.SummarizeOn = f.managed[id].Backup.Summarize
	f.read[id] = rd
	return nil
}
func (f *fake) DataDir(id int) (string, error) { return f.pgdata(id), nil }
func (f *fake) pgdata(id int) string           { return filepath.Join(f.dir, "pg", fmt.Sprint(id)) }
func (f *fake) Read(_ context.Context, id int, _ bool) (archmon.Reading, error) {
	if e := f.readErr[id]; e != nil {
		return archmon.Reading{}, e
	}
	return f.read[id], nil
}
func (f *fake) Open(_ context.Context, kinds []string) ([]partsched.OpenAlert, error) {
	var out []partsched.OpenAlert
	for a := range f.open {
		out = append(out, a)
	}
	return out, nil
}
func (f *fake) Raise(_ context.Context, kind, sev, subject, msg string) error {
	f.open[partsched.OpenAlert{Kind: kind, Subject: subject}] = sev
	f.raised = append(f.raised, kind+"/"+sev)
	return nil
}
func (f *fake) Clear(_ context.Context, kind, subject string) error {
	delete(f.open, partsched.OpenAlert{Kind: kind, Subject: subject})
	f.cleared = append(f.cleared, kind)
	return nil
}

// add makes an instance: role, block, state file, pg_wal with n .ready files.
func (f *fake) add(id int, role string, summarize bool, state string, ready int) {
	f.roles[id] = instance.Role{Role: role, Origin: instance.OriginOwn}
	f.managed[id] = &instance.ManagedSettings{Backup: &instance.BackupBlock{Instance: id, Helper: "/opt/kingres/bin/kingres-backup", KeepDays: 14, TimeoutSeconds: 300, Summarize: summarize}}
	st := archive.State{Instance: id, State: state, Repository: archive.RepoRef{Kind: "directory", Path: "/r"}, ClusterID: "c", Lineage: repo.Lineage{GroupID: 1, SystemIdentifier: "42"}}
	if err := archive.WriteState(archive.StatePath(f.dir, false, id), st); err != nil {
		f.t.Fatal(err)
	}
	f.setReady(id, ready)
}

func (f *fake) setReady(id, n int) {
	d := filepath.Join(f.pgdata(id), "pg_wal", "archive_status")
	_ = os.RemoveAll(d)
	if err := os.MkdirAll(d, 0o755); err != nil {
		f.t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := os.WriteFile(filepath.Join(d, fmt.Sprintf("0000000100000000%08X.ready", i)), nil, 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *fake) state(id int) archive.State {
	st, err := archive.ReadState(archive.StatePath(f.dir, false, id))
	if err != nil {
		f.t.Fatal(err)
	}
	return st
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func (f *fake) monitor(percent *int, cfg settings.Settings) *archmon.Monitor {
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	return &archmon.Monitor{Host: "s1", DataDir: f.dir, Instances: f, Reader: f, Alerts: f,
		IDs: func() []int {
			ids := []int{}
			for id := range f.managed {
				ids = append(ids, id)
			}
			return ids
		},
		Settings: func(context.Context) (settings.Settings, error) { return cfg, nil },
		Disk:     func(string) (uint64, uint64, error) { return 100, uint64(100 - *percent), nil },
		Helpers:  func(int, time.Time) []time.Duration { return nil }, Now: c.now}
}

func has(rep archmon.Report, kind string) bool {
	for _, x := range rep.Findings {
		if x.Kind == kind {
			return true
		}
	}
	return false
}

func pass(t *testing.T, m *archmon.Monitor) archmon.Report {
	t.Helper()
	rep, err := m.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rep.Errors {
		t.Errorf("pass error: %v", e)
	}
	return rep
}

// 9.1a: after a promotion the new primary has the summarizer off until the monitor reads the role file and turns it on; a promotion never waits for it.
func TestTheSummarizerFollowsTheRoleFile(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RoleStandby, false, archive.StateActive, 0)
	pc := 10
	m := f.monitor(&pc, settings.Defaults())
	if rep := pass(t, m); len(rep.Actions) != 0 || f.reloads[1] != 0 {
		t.Fatalf("a standby with the summarizer off is left as it is: %+v reloads %d", rep.Actions, f.reloads[1])
	}
	// the failover: the role file says primary, the managed file still says off
	f.roles[1] = instance.Role{Role: instance.RolePrimary, Origin: instance.OriginOwn}
	rep := pass(t, m)
	if !f.managed[1].Backup.Summarize || f.reloads[1] != 1 || len(rep.Actions) != 1 || rep.Actions[0].What != "summarizer-on" {
		t.Fatalf("the new primary did not get the summarizer: %+v reloads %d actions %+v", f.managed[1].Backup, f.reloads[1], rep.Actions)
	}
	// stable: the next pass does nothing
	if rep := pass(t, m); len(rep.Actions) != 0 || f.reloads[1] != 1 {
		t.Fatalf("a second pass changed something: %+v", rep.Actions)
	}
	// the old primary is demoted: off again
	f.roles[1] = instance.Role{Role: instance.RoleStandby, Origin: instance.OriginCopy}
	rep = pass(t, m)
	if f.managed[1].Backup.Summarize || f.reloads[1] != 2 {
		t.Fatalf("the demoted primary kept the summarizer: %+v", f.managed[1].Backup)
	}
	if !has(rep, archmon.AlertSummarizerStandby) {
		t.Fatalf("no alert for a standby with the summarizer on: %+v", rep.Findings)
	}
	if f.open[partsched.OpenAlert{Kind: archmon.AlertSummarizerStandby, Subject: "server:s1|aspect:instance:1"}] != "warning" {
		t.Fatalf("not raised: %v", f.open)
	}
	// and the alert is cleared by the next pass, which finds it right
	pass(t, m)
	if len(f.open) != 0 {
		t.Fatalf("the alert stays: %v", f.open)
	}
}

// the running value that disagrees with the file (a reload that did not take) is reloaded again, with no change of the file
func TestARunningSummarizerThatDisagreesIsReloaded(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RoleStandby, false, archive.StateActive, 0)
	f.read[1] = archmon.Reading{SummarizeOn: true, SegmentBytes: seg}
	pc := 10
	rep := pass(t, f.monitor(&pc, settings.Defaults()))
	if f.reloads[1] != 1 || len(rep.Actions) != 1 || !has(rep, archmon.AlertSummarizerStandby) {
		t.Fatalf("reloads %d actions %+v findings %+v", f.reloads[1], rep.Actions, rep.Findings)
	}
}

// a role file that cannot be read is never taken for a primary, and a held, switched-off or abandoned instance has no summarizer either
func TestTheSummarizerIsNeverOnWhereTheRoleIsNotKnownToBePrimary(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(f *fake)
	}{
		{"no role file", func(f *fake) { f.add(1, instance.RolePrimary, true, archive.StateActive, 0); delete(f.roles, 1) }},
		{"hold", func(f *fake) { f.add(1, instance.RolePrimary, true, archive.StateHold, 0) }},
		{"off", func(f *fake) { f.add(1, instance.RolePrimary, true, archive.StateOff, 0) }},
		{"summaries off", func(f *fake) {
			f.add(1, instance.RolePrimary, true, archive.StateActive, 0)
			st := f.state(1)
			st.SummariesOff = true
			_ = archive.WriteState(archive.StatePath(f.dir, false, 1), st)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			c.setup(f)
			pc := 10
			m := f.monitor(&pc, settings.Defaults())
			rep, err := m.Pass(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			_ = rep
			if f.managed[1].Backup.Summarize {
				t.Fatal("the summarizer is on")
			}
		})
	}
}

func TestTheBacklogLevels(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateActive, 0)
	pc := 10
	cfg := settings.Defaults() // warn 8 segments or 20 percent, critical 64 or 40
	m := f.monitor(&pc, cfg)
	if rep := pass(t, m); len(rep.Findings) != 0 {
		t.Fatalf("a quiet archive has findings: %+v", rep.Findings)
	}
	f.setReady(1, 8)
	if rep := pass(t, m); !has(rep, archmon.AlertArchiveBehind) || has(rep, archmon.AlertArchiveBehindCrit) {
		t.Fatalf("8 segments: %+v", rep.Findings)
	}
	f.setReady(1, 64)
	rep := pass(t, m)
	if !has(rep, archmon.AlertArchiveBehindCrit) || has(rep, archmon.AlertArchiveBehind) {
		t.Fatalf("64 segments: %+v", rep.Findings)
	}
	// the warning was replaced, not kept beside it
	if _, ok := f.open[partsched.OpenAlert{Kind: archmon.AlertArchiveBehind, Subject: "server:s1|aspect:instance:1"}]; ok {
		t.Fatal("the warning stays beside the critical alert")
	}
	// a full disk with nothing waiting is not the archive's doing: no archive alert at all
	f.setReady(1, 0)
	pc = 95
	if rep := pass(t, m); len(rep.Findings) != 0 {
		t.Fatalf("a full disk with no backlog: %+v", rep.Findings)
	}
	if len(f.open) != 0 {
		t.Fatalf("alerts stay: %v", f.open)
	}
	// the disk is what a single waiting segment explains
	f.setReady(1, 1)
	rep = pass(t, m)
	if !has(rep, archmon.AlertArchiveWalDiskLow) || !has(rep, archmon.AlertArchiveBehindCrit) {
		t.Fatalf("a full disk with a backlog: %+v", rep.Findings)
	}
}

func TestAFailingArchiverBecomesCriticalAfterThreePasses(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateActive, 0)
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	f.read[1] = archmon.Reading{SummarizeOn: true, SegmentBytes: seg, Archiver: archmon.ArchiverStat{LastArchivedTime: &t0, LastFailedTime: &t1, LastFailedWAL: "000000010000000000000007", FailedCount: 3}}
	pc := 10
	m := f.monitor(&pc, settings.Defaults())
	var sev []string
	for i := 0; i < 3; i++ {
		rep := pass(t, m)
		for _, x := range rep.Findings {
			if x.Kind == archmon.AlertArchiveFailing {
				sev = append(sev, x.Severity)
				if !strings.Contains(x.Message, "000000010000000000000007") {
					t.Errorf("the message does not name the failed segment: %s", x.Message)
				}
			}
		}
	}
	if strings.Join(sev, ",") != "warning,warning,critical" {
		t.Fatalf("severities %v", sev)
	}
	// a success after the failure clears it and resets the count
	t2 := t1.Add(time.Minute)
	a := f.read[1]
	a.Archiver.LastArchivedTime = &t2
	f.read[1] = a
	if rep := pass(t, m); has(rep, archmon.AlertArchiveFailing) || len(f.open) != 0 {
		t.Fatalf("still failing: %+v %v", rep.Findings, f.open)
	}
}

func TestAHelperPastItsDeadlineIsStuck(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateActive, 0)
	pc := 10
	m := f.monitor(&pc, settings.Defaults()) // deadline 120 s
	m.Helpers = func(int, time.Time) []time.Duration { return []time.Duration{5 * time.Second, 121 * time.Second} }
	if rep := pass(t, m); !has(rep, archmon.AlertArchiveStuck) {
		t.Fatalf("%+v", rep.Findings)
	}
	m.Helpers = func(int, time.Time) []time.Duration { return []time.Duration{120 * time.Second} }
	if rep := pass(t, m); has(rep, archmon.AlertArchiveStuck) {
		t.Fatalf("at the deadline is not past it: %+v", rep.Findings)
	}
}

func TestTheSummarizerLag(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateActive, 0)
	pc := 10
	m := f.monitor(&pc, settings.Defaults()) // warn 8, critical 64
	set := func(segs int64) {
		f.read[1] = archmon.Reading{SummarizeOn: true, SegmentBytes: seg, Summarizer: &archmon.SummarizerStat{Running: true, BehindBytes: segs * seg}}
	}
	set(7)
	if rep := pass(t, m); len(rep.Findings) != 0 {
		t.Fatalf("%+v", rep.Findings)
	}
	set(8)
	if rep := pass(t, m); !has(rep, archmon.AlertSummarizerBehind) {
		t.Fatalf("%+v", rep.Findings)
	}
	set(64)
	if rep := pass(t, m); !has(rep, archmon.AlertSummarizerCritical) || has(rep, archmon.AlertSummarizerBehind) {
		t.Fatalf("%+v", rep.Findings)
	}
}

func TestTheLocalAlarmFile(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateActive, 64)
	pc := 10
	m := f.monitor(&pc, settings.Defaults())
	m.Alerts = nil // the leader cannot be reached: the alarm still exists
	pass(t, m)
	b, err := os.ReadFile(archmon.AlarmPath(f.dir))
	if err != nil || !strings.Contains(string(b), archmon.AlertArchiveBehindCrit) {
		t.Fatalf("no alarm: %v %s", err, b)
	}
	// an instance that could not be read must not clear it
	delete(f.read, 1)
	f.readErr[1] = errors.New("connection refused")
	m.Instances = f
	rep, _ := m.Pass(context.Background())
	if len(rep.Unread) != 1 {
		t.Fatalf("unread %v", rep.Unread)
	}
	if _, err := os.Stat(archmon.AlarmPath(f.dir)); err != nil {
		t.Fatal("the alarm was removed on a pass that could not see")
	}
	// the backlog drains: the alarm goes
	f.readErr[1] = nil
	f.setReady(1, 0)
	pass(t, m)
	if _, err := os.Stat(archmon.AlarmPath(f.dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the alarm stays: %v", err)
	}
}

func TestAnInstanceThatCannotBeReadKeepsItsAlerts(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateActive, 8)
	pc := 10
	m := f.monitor(&pc, settings.Defaults())
	pass(t, m)
	if len(f.open) != 1 {
		t.Fatalf("%v", f.open)
	}
	f.readErr[1] = errors.New("boom")
	m.Pass(context.Background()) //nolint:errcheck
	if len(f.open) != 1 {
		t.Fatalf("an alert was cleared on a failed reading: %v", f.open)
	}
	// an instance that is down is not unread: its WAL is on disk and still measured? no, nothing to read: the alert stays
	f.readErr[1] = archmon.ErrNotRunning
	m.Pass(context.Background()) //nolint:errcheck
	if len(f.open) != 1 {
		t.Fatalf("an alert was cleared for an instance that is down: %v", f.open)
	}
}

// B-k: the automatic exit is off by default, waits for a backlog that does not shrink, and always leaves a record.
func TestTheAutomaticExit(t *testing.T) {
	cfg := settings.Defaults()
	cfg.Archive.AutoAbandonPercent = 60
	t.Run("off by default", func(t *testing.T) {
		f := newFake(t)
		f.add(1, instance.RolePrimary, true, archive.StateActive, 70)
		pc := 99
		m := f.monitor(&pc, settings.Defaults())
		pass(t, m)
		pass(t, m)
		if f.state(1).State != archive.StateActive {
			t.Fatal("abandoned with the exit off")
		}
	})
	t.Run("a shrinking backlog is left alone, a standing one is abandoned", func(t *testing.T) {
		f := newFake(t)
		f.add(1, instance.RolePrimary, true, archive.StateActive, 70)
		pc := 70
		m := f.monitor(&pc, cfg)
		pass(t, m) // the first pass has nothing to compare with
		if f.state(1).State != archive.StateActive {
			t.Fatal("abandoned on the first pass")
		}
		f.setReady(1, 60)
		pass(t, m)
		if f.state(1).State != archive.StateActive {
			t.Fatal("abandoned while the backlog shrinks")
		}
		pc = 59
		f.setReady(1, 60)
		pass(t, m)
		if f.state(1).State != archive.StateActive {
			t.Fatal("abandoned below the level")
		}
		pc = 70
		rep := pass(t, m)
		st := f.state(1)
		if st.State != archive.StateOff || !st.Abandoned || f.managed[1].Backup.Summarize {
			t.Fatalf("not abandoned: %+v summarize %v actions %+v", st, f.managed[1].Backup.Summarize, rep.Actions)
		}
		es, err := abandon.ReadJournal(f.dir)
		if err != nil || len(es) != 1 || es[0].Kind != abandon.KindArchive || !es[0].Auto || es[0].Percent != 70 || es[0].Instance != 1 {
			t.Fatalf("the journal: %+v %v", es, err)
		}
	})
	t.Run("the summarizer that holds the WAL is switched off first", func(t *testing.T) {
		f := newFake(t)
		f.add(1, instance.RolePrimary, true, archive.StateActive, 70)
		f.read[1] = archmon.Reading{SummarizeOn: true, SegmentBytes: seg, Summarizer: &archmon.SummarizerStat{Running: true, BehindBytes: 100 * seg}}
		pc := 70
		m := f.monitor(&pc, cfg)
		pass(t, m)
		pass(t, m)
		st := f.state(1)
		if !st.SummariesOff || st.State != archive.StateActive || st.Abandoned {
			t.Fatalf("%+v", st)
		}
		es, _ := abandon.ReadJournal(f.dir)
		if len(es) != 1 || es[0].Kind != abandon.KindSummaries {
			t.Fatalf("%+v", es)
		}
		// and the monitor does not switch it on again, although the role file says primary
		f.read[1] = archmon.Reading{SummarizeOn: false, SegmentBytes: seg}
		pass(t, m)
		if f.managed[1].Backup.Summarize {
			t.Fatal("the monitor switched the summarizer on again")
		}
	})
}

// Design 9.3: archive_mode waits for a restart, the monitor says so (an info alert, never an action) and the card reads the same facts; a restart that is not the archive's
// raises nothing, and the alert goes when the restart has been taken.
func TestTheRestartTheArchiveWaitsFor(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateActive, 0)
	f.read[1] = archmon.Reading{SummarizeOn: true, SegmentBytes: seg, PendingRestart: []string{"archive_mode", "shared_buffers"}}
	pc := 10
	m := f.monitor(&pc, settings.Defaults())
	rep := pass(t, m)
	if !has(rep, archmon.AlertRestartPending) || len(rep.Actions) != 0 || f.reloads[1] != 0 {
		t.Fatalf("%+v", rep)
	}
	if len(rep.Restarts) != 1 || !rep.Restarts[0].ArchivePending || len(rep.Restarts[0].Pending) != 2 {
		t.Fatalf("%+v", rep.Restarts)
	}
	if f.open[partsched.OpenAlert{Kind: archmon.AlertRestartPending, Subject: "server:s1|aspect:instance:1"}] != "info" {
		t.Fatalf("%v", f.open)
	}
	if alarm, err := os.Stat(archmon.AlarmPath(f.dir)); err == nil {
		t.Fatalf("an info alert wrote the alarm file: %v", alarm)
	}
	// another setting waits, not the archive's: no alert
	f.read[1] = archmon.Reading{SummarizeOn: true, SegmentBytes: seg, PendingRestart: []string{"shared_buffers"}}
	rep = pass(t, m)
	if has(rep, archmon.AlertRestartPending) || rep.Restarts[0].ArchivePending || len(f.open) != 0 {
		t.Fatalf("%+v %v", rep, f.open)
	}
}

// The two numbers of the metrics come from the pass: what waits to be archived (the .ready files) and the time the archiver last succeeded, for each instance, and they travel
// in the report to the leader.
func TestThePassReadsTheNumbersOfTheArchive(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateActive, 3)
	last := time.Date(2026, 12, 1, 9, 58, 0, 0, time.UTC)
	rd := f.read[1]
	rd.Archiver.LastArchivedTime = &last
	f.read[1] = rd
	pc := 10
	m := f.monitor(&pc, settings.Defaults())
	rep := pass(t, m)
	if len(rep.Restarts) != 1 || rep.Restarts[0].BehindSegments != 3 || rep.Restarts[0].LastSuccessUnix != last.Unix() {
		t.Fatalf("%+v", rep.Restarts)
	}
	snap := archmon.SnapshotOf("s1", []int{1}, rep)
	if snap.Restarts[0].BehindSegments != 3 || snap.Restarts[0].LastSuccessUnix != last.Unix() {
		t.Fatalf("the report lost the numbers: %+v", snap.Restarts)
	}
	if it := snap.Items(); len(it) != 1 || it[0].BehindSegments != 3 || it[0].LastSuccessUnix != last.Unix() {
		t.Fatalf("the items lost the numbers: %+v", it)
	}
	// an archiver that never succeeded has no time
	f.add(2, instance.RoleStandby, false, archive.StateActive, 0)
	rep = pass(t, f.monitor(&pc, settings.Defaults()))
	for _, r := range rep.Restarts {
		if r.Instance == 2 && r.LastSuccessUnix != 0 {
			t.Fatalf("a time for an archiver that never succeeded: %+v", r)
		}
	}
}

// An instance in the state awaitGroup refuses every segment until the catalog names its group: the alert names the state and the number of segments that stay in pg_wal, and it
// is not raised while nothing waits or once the group is known.
func TestAnInstanceThatAwaitsItsGroupRaisesItsOwnAlert(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateAwaitGroup, 3)
	pc := 10
	m := f.monitor(&pc, settings.Defaults())
	rep := pass(t, m)
	if !has(rep, archmon.AlertAwaitingGroup) {
		t.Fatalf("not raised: %+v", rep.Findings)
	}
	for _, fd := range rep.Findings {
		if fd.Kind == archmon.AlertAwaitingGroup && (!strings.Contains(fd.Message, "awaitGroup") || !strings.Contains(fd.Message, "3 WAL segments")) {
			t.Errorf("the message does not name the state and the count: %s", fd.Message)
		}
	}
	f.add(1, instance.RolePrimary, true, archive.StateAwaitGroup, 0)
	if rep := pass(t, m); has(rep, archmon.AlertAwaitingGroup) {
		t.Errorf("raised with nothing waiting: %+v", rep.Findings)
	}
	f.add(1, instance.RolePrimary, true, archive.StateActive, 3)
	if rep := pass(t, m); has(rep, archmon.AlertAwaitingGroup) {
		t.Errorf("raised for an active archive: %+v", rep.Findings)
	}
}

// After a switch-off (the block is Off, or gone after a restart) the alerts that the instance had close at the next pass: the archive no longer exists to be behind or failing,
// and an instance that archive_mode off waits to restart is not an archive that waits for a restart.
func TestTheAlertsOfAnInstanceCloseWhenBackupIsSwitchedOff(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateActive, 40)
	f.read[1] = archmon.Reading{SummarizeOn: true, SegmentBytes: seg, PendingRestart: []string{"archive_mode"}, Archiver: archmon.ArchiverStat{FailedCount: 5, LastFailedWAL: "000000010000000000000001"}}
	pc := 10
	m := f.monitor(&pc, settings.Defaults())
	rep := pass(t, m)
	if !has(rep, archmon.AlertArchiveBehind) || !has(rep, archmon.AlertRestartPending) || len(f.open) < 2 {
		t.Fatalf("setup: %+v %v", rep, f.open)
	}
	f.managed[1].Backup.Off, f.managed[1].Backup.Summarize, f.managed[1].Backup.TimeoutSeconds = true, false, 0
	if rep = pass(t, m); len(rep.Findings) != 0 || len(f.open) != 0 {
		t.Fatalf("after the switch-off: %+v %v", rep, f.open)
	}
	// and when the restart took the block out altogether
	f.open[partsched.OpenAlert{Kind: archmon.AlertArchiveBehind, Subject: "server:s1|aspect:instance:1"}] = "warning"
	f.managed[1].Backup = nil
	if rep = pass(t, m); len(f.open) != 0 {
		t.Fatalf("after the restart: %v", f.open)
	}
}

func severityOf(rep archmon.Report, kind string) string {
	for _, x := range rep.Findings {
		if x.Kind == kind {
			return x.Severity
		}
	}
	return ""
}

// A group that is never named would fill pg_wal until PostgreSQL stops: the alert is a warning at first and critical after AwaitGroupCriticalAfter, or at once
// when the WAL file system is past the critical level (review of pull request #93).
func TestTheAwaitingGroupAlertBecomesCritical(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateAwaitGroup, 3)
	pc := 10
	m := f.monitor(&pc, settings.Defaults())
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	m.Now = func() time.Time { return now }
	if sev := severityOf(pass(t, m), archmon.AlertAwaitingGroup); sev != "warning" {
		t.Fatalf("first pass: %q", sev)
	}
	now = now.Add(archmon.AwaitGroupCriticalAfter - time.Minute)
	if sev := severityOf(pass(t, m), archmon.AlertAwaitingGroup); sev != "warning" {
		t.Fatalf("before the limit: %q", sev)
	}
	now = now.Add(2 * time.Minute)
	if sev := severityOf(pass(t, m), archmon.AlertAwaitingGroup); sev != "critical" {
		t.Fatalf("after the limit: %q", sev)
	}
	// the group is named: the clock starts again for a later wait
	f.add(1, instance.RolePrimary, true, archive.StateActive, 0)
	pass(t, m)
	f.add(1, instance.RolePrimary, true, archive.StateAwaitGroup, 3)
	if sev := severityOf(pass(t, m), archmon.AlertAwaitingGroup); sev != "warning" {
		t.Fatalf("a new wait: %q", sev)
	}
	// a full WAL file system is critical at once
	pc = 95
	if sev := severityOf(pass(t, m), archmon.AlertAwaitingGroup); sev != "critical" {
		t.Fatalf("a full pg_wal: %q", sev)
	}
}

// An instance that was stopped for a long time and is started again while its archive awaits the group is not critical at once: the wait is counted from the start
// (review of pull request #93).
func TestTheAwaitingGroupClockStartsAgainAfterAStop(t *testing.T) {
	f := newFake(t)
	f.add(1, instance.RolePrimary, true, archive.StateAwaitGroup, 3)
	pc := 10
	m := f.monitor(&pc, settings.Defaults())
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	m.Now = func() time.Time { return now }
	if sev := severityOf(pass(t, m), archmon.AlertAwaitingGroup); sev != "warning" {
		t.Fatalf("first pass: %q", sev)
	}
	f.readErr[1] = archmon.ErrNotRunning // stopped
	pass(t, m)
	now = now.Add(3 * archmon.AwaitGroupCriticalAfter)
	pass(t, m)
	delete(f.readErr, 1) // started again
	if sev := severityOf(pass(t, m), archmon.AlertAwaitingGroup); sev != "warning" {
		t.Fatalf("after a long stop: %q", sev)
	}
}
