// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup_test

import (
	"bufio"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// Rule 6, test 3.14: every kind of task that the contract has is in the list of kinds that make warming wait or in the list of kinds known not to
// matter, and in only one of them. A kind that is added to the contract without a decision fails this test, which is the intent.
func TestEveryTaskKindIsPlaced(t *testing.T) {
	f, err := os.Open("../../../api/openapi.yaml")
	if os.IsNotExist(err) {
		t.Skip("the contract is not next to this test binary (a test binary that runs in a private area of the machine)")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var kinds []string
	in := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "    TaskKind:") {
			in = true
			continue
		}
		if in && strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "     ") && strings.HasSuffix(strings.TrimSpace(line), ":") {
			break // the next schema
		}
		if in && strings.HasPrefix(strings.TrimSpace(line), "- ") {
			kinds = append(kinds, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- ")))
		}
	}
	if len(kinds) < 50 {
		t.Fatalf("read %d kinds of the contract: %v", len(kinds), kinds)
	}
	give, not, future := set(warmup.GiveWayKinds()), set(warmup.NotMatterKinds()), set(warmup.FutureKinds())
	for _, k := range kinds {
		switch {
		case give[k] && not[k]:
			t.Errorf("the kind %s is in both lists", k)
		case !give[k] && !not[k]:
			t.Errorf("the kind %s of the contract is in neither list: decide whether an unfinished task of it makes warming wait", k)
		}
	}
	inContract := set(kinds)
	for k := range give {
		if !inContract[k] && !future[k] {
			t.Errorf("giveWayKinds names %s, which the contract does not have", k)
		}
	}
	for k := range not {
		if !inContract[k] {
			t.Errorf("notMatterKinds names %s, which the contract does not have", k)
		}
	}
	// What the design lists is in the list.
	for _, k := range []string{"rebalance", "bucket.split", "server.failover", "wal.move", "memory.apply", "preload.update", "config.restart", "cluster.upgrade", "ledger.upgrade", "table.alter", "instance.restart"} {
		if !give[k] {
			t.Errorf("%s must make warming wait", k)
		}
	}
	// An operation of the phase itself never holds warming back: a run is not a reason to give way to a run, and an install is short.
	for _, k := range []string{"memory.run", "warmup.install"} {
		if give[k] {
			t.Errorf("%s must not make warming wait", k)
		}
	}
}

func set(s []string) map[string]bool {
	m := map[string]bool{}
	for _, k := range s {
		m[k] = true
	}
	return m
}

func TestATaskCoversTheInstancesItTouches(t *testing.T) {
	cases := []struct {
		task   warmup.TaskRef
		server string
		inst   int
		want   bool
	}{
		{warmup.TaskRef{Kind: "rebalance", SubjectType: "cluster", SubjectID: "rebalance"}, "s1", 1, true},
		{warmup.TaskRef{Kind: "instance.stop", SubjectType: "instance", SubjectID: "2"}, "s1", 2, true},
		{warmup.TaskRef{Kind: "instance.stop", SubjectType: "instance", SubjectID: "2"}, "s1", 1, false},
		{warmup.TaskRef{Kind: "server.remove", SubjectType: "server", SubjectID: "s2"}, "s1", 1, false},
		{warmup.TaskRef{Kind: "server.remove", SubjectType: "server", SubjectID: "s2"}, "s2", 7, true},
		{warmup.TaskRef{Kind: "wal.move", SubjectType: "walmove", SubjectID: "s1"}, "s1", 3, true},
		{warmup.TaskRef{Kind: "wal.move", SubjectType: "walmove", SubjectID: "s1"}, "s2", 3, false},
	}
	for _, c := range cases {
		if got := c.task.Covers(c.server, c.inst); got != c.want {
			t.Errorf("%+v on %s/%d: %v", c.task, c.server, c.inst, got)
		}
	}
}

func TestTheHoursWindowWrapsOverMidnight(t *testing.T) {
	s := warmup.Default()
	at := func(h, m int) time.Time { return time.Date(2026, 12, 1, h, m, 0, 0, time.UTC) }
	if !s.HoursOpen(at(12, 0)) {
		t.Error("no window is always open")
	}
	s.Limits.Hours = []warmup.Window{{From: "22:00", To: "06:00", TimeZone: "UTC"}}
	for h, want := range map[int]bool{21: false, 22: true, 3: true, 5: true, 6: false, 12: false} {
		if got := s.HoursOpen(at(h, 0)); got != want {
			t.Errorf("%d:00: %v want %v", h, got, want)
		}
	}
	s.Limits.Hours = []warmup.Window{{From: "08:00", To: "09:00", TimeZone: "Nowhere/Land"}}
	if s.HoursOpen(at(8, 30)) {
		t.Error("a window that cannot be read never contains")
	}
	s.Limits.Hours = []warmup.Window{{From: "08:00", To: "09:00", TimeZone: "UTC"}, {From: "20:00", To: "21:00", TimeZone: "UTC"}}
	if !s.HoursOpen(at(20, 30)) || s.HoursOpen(at(12, 0)) {
		t.Error("any of the windows opens")
	}
}

func switchOn(t *testing.T, core *warmup.Core, patch string) {
	t.Helper()
	if _, _, err := core.Service.Update(context.Background(), []byte(patch)); err != nil {
		t.Fatal(err)
	}
}

// The order and the effect of the reasons of the leader's side of rule 6, with a real system database.
func TestGiveWayReasons(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	g := &warmup.GiveWayer{Core: core, Now: func() time.Time { return now }}
	tg := warmup.Target{ServerID: "s1", InstanceID: 2, Group: 1, Role: "primary", RunID: 0, Part: warmup.PartManual}
	reason := func(tg warmup.Target) (warmup.Decision, string) { d := g.Check(ctx, tg); return d, d.Reason }

	// Off: the work ends (cancel); a switch of another part is not the part of this target.
	if d, r := reason(tg); !d.Cancel || r != warmup.ReasonSwitchedOff {
		t.Fatalf("off: %+v", d)
	}
	switchOn(t, core, `{"enabled": true, "keeper": {"enabled": true}}`)
	if d, _ := reason(tg); !d.Cancel {
		t.Fatalf("the master is on, manual is off: %+v", d)
	}
	switchOn(t, core, `{"manual": {"enabled": true}}`)
	if d, r := reason(tg); !d.Proceed || r != "" {
		t.Fatalf("on: %+v", d)
	}
	if d, _ := reason(tg); d.Settings.Limits.SliceMillis != 1000 {
		t.Errorf("the settings of the decision are not returned: %+v", d.Settings.Limits)
	}

	// The pause of all warming, fresh from the document.
	if _, err := core.Service.PauseAll(ctx, 30); err != nil {
		t.Fatal(err)
	}
	g.Now = func() time.Time { return time.Now() }
	if d, r := reason(tg); d.Proceed || d.Cancel || r != warmup.ReasonPausedAll {
		t.Fatalf("paused: %+v", d)
	}
	if _, err := core.Service.PauseAll(ctx, 0); err != nil {
		t.Fatal(err)
	}
	g.Now = func() time.Time { return now }

	// The run: its manual pause, and its end.
	exec(t, admin, `INSERT INTO kingres_cp.warm_run (scope, state, started_by) VALUES ('{}', 'running', 'ops')`)
	var runID int64
	if err := admin.QueryRow(ctx, `SELECT max(id) FROM kingres_cp.warm_run`).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	tr := tg
	tr.RunID = runID
	if d, _ := reason(tr); !d.Proceed {
		t.Fatalf("a running run: %+v", d)
	}
	exec(t, admin, `UPDATE kingres_cp.warm_run SET paused = true, paused_at = now() WHERE id = $1`, runID)
	if d, r := reason(tr); d.Proceed || d.Cancel || r != warmup.ReasonRunPaused {
		t.Fatalf("a paused run: %+v", d)
	}
	exec(t, admin, `UPDATE kingres_cp.warm_run SET paused = false, state = 'canceled' WHERE id = $1`, runID)
	if d, r := reason(tr); !d.Cancel || r != warmup.ReasonRunFinished {
		t.Fatalf("a finished run: %+v", d)
	}

	// The hours: outside them the instance waits, unless the run is forced.
	switchOn(t, core, `{"limits": {"hours": [{"from": "22:00", "to": "23:00", "timeZone": "UTC"}]}}`)
	if _, r := reason(tg); r != warmup.ReasonOutsideHours {
		t.Fatalf("outside the hours: %q", r)
	}
	forced := tg
	forced.Force = true
	if d, _ := reason(forced); !d.Proceed {
		t.Fatal("force skips the hours")
	}
	switchOn(t, core, `{"limits": {"hours": []}}`)

	// The tasks: a kind that matters and covers the instance; one that does not matter; one that is finished.
	task := func(kind, state, subjType, subjID string) {
		exec(t, admin, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by) VALUES ($1, $2, $3, $4, 'admin')`, kind, state, subjType, subjID)
	}
	task("extension.install", "running", "extension", "shop/pg_prewarm")
	task("rebalance", "done", "cluster", "rebalance")
	task("instance.stop", "running", "instance", "9")
	if d, _ := reason(tg); !d.Proceed {
		t.Fatalf("no task in the way: %+v", d)
	}
	task("instance.restart", "paused", "instance", "2")
	if _, r := reason(tg); r != "task:instance.restart" {
		t.Fatalf("a paused task of the instance: %q", r)
	}
	other := tg
	other.InstanceID = 3
	if d, _ := reason(other); !d.Proceed {
		t.Fatal("a task of another instance holds this one")
	}
	exec(t, admin, `UPDATE kingres_cp.task SET state = 'done' WHERE kind = 'instance.restart'`)
	task("rebalance", "running", "cluster", "rebalance2")
	if _, r := reason(other); r != "task:rebalance" {
		t.Fatalf("a cluster-wide kind: %q", r)
	}
	exec(t, admin, `UPDATE kingres_cp.task SET state = 'failed' WHERE kind = 'rebalance'`)
	if d, _ := reason(tg); !d.Proceed {
		t.Fatalf("every task is over: %+v", d)
	}
}

// Reasons 6 and 7: the lag of the standbys of the group, a lag that is not known, and a group that has no primary.
func TestGiveWayLagAndFailover(t *testing.T) {
	core, admin := pgCore(t)
	ctx := context.Background()
	switchOn(t, core, `{"enabled": true, "manual": {"enabled": true}}`)
	lag := func(n int64) *int64 { return &n }
	members := []warmup.Member{
		{ServerID: "s1", InstanceID: 1, Group: 1, Role: "primary", Running: true},
		{ServerID: "s2", InstanceID: 2, Group: 1, Role: "standby", Running: true, LagBytes: lag(1 << 20)},
		{ServerID: "s3", InstanceID: 3, Group: 2, Role: "primary", Running: true},
		{ServerID: "s2", InstanceID: 4, Group: 2, Role: "standby", Running: true, LagBytes: lag(500 << 20)},
	}
	var topoErr error
	g := &warmup.GiveWayer{Core: core, Topology: func(context.Context) ([]warmup.Member, error) { return members, topoErr }}
	check := func(server string, inst, group int, role string) (bool, string) {
		d := g.Check(ctx, warmup.Target{ServerID: server, InstanceID: inst, Group: group, Role: role, Part: warmup.PartManual})
		return d.Proceed, d.Reason
	}
	if ok, r := check("s1", 1, 1, "primary"); !ok {
		t.Fatalf("a group in step: %q", r)
	}
	// Group 2's standby lags by 500 MiB: both of its instances give way, group 1 does not.
	if ok, r := check("s3", 3, 2, "primary"); ok || warmup.ReasonName(r) != warmup.ReasonStandbyLag {
		t.Fatalf("a lagging standby: %v %q", ok, r)
	}
	if ok, _ := check("s2", 4, 2, "standby"); ok {
		t.Fatal("the lagging standby itself is warmed")
	}
	// The limit is a setting; null follows rebalance.maxStandbyLagBytes.
	switchOn(t, core, `{"limits": {"maxStandbyLagBytes": 1000000000}}`)
	if ok, r := check("s3", 3, 2, "primary"); !ok {
		t.Fatalf("under the limit of the setting: %q", r)
	}
	switchOn(t, core, `{"limits": {"maxStandbyLagBytes": null}}`)
	if ok, _ := check("s3", 3, 2, "primary"); ok {
		t.Fatal("the default of 64 MiB was not followed")
	}
	exec(t, admin, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ('rebalance.maxStandbyLagBytes', '1000000000')`)
	if ok, r := check("s3", 3, 2, "primary"); !ok {
		t.Fatalf("the setting of the rebalance: %q", r)
	}
	// A lag that is not known counts as lagging; so does a standby that is down.
	members[3].LagBytes = nil
	if ok, r := check("s3", 3, 2, "primary"); ok || r != warmup.ReasonStandbyLagUnknown {
		t.Fatalf("unknown lag: %v %q", ok, r)
	}
	members[3].LagBytes, members[3].Running = lag(0), false
	if ok, r := check("s3", 3, 2, "primary"); ok || r != warmup.ReasonStandbyLagUnknown {
		t.Fatalf("a standby that is down: %v %q", ok, r)
	}
	members[3].Running = true
	// No running primary in the group: a failover is under way.
	members[2].Running = false
	if ok, r := check("s2", 4, 2, "standby"); ok || r != warmup.ReasonGroupUnavailable {
		t.Fatalf("no primary: %v %q", ok, r)
	}
	members[2].Running = true
	// An instance that the topology does not list yet, and a topology that cannot be read.
	if ok, r := check("s9", 99, 1, "primary"); ok || r != warmup.ReasonGroupUnavailable {
		t.Fatalf("unlisted: %v %q", ok, r)
	}
	topoErr = errors.New("no")
	if ok, r := check("s1", 1, 1, "primary"); ok || r != warmup.ReasonTopologyUnknown {
		t.Fatalf("a topology that cannot be read: %v %q", ok, r)
	}
}

// A system database that cannot be read is a reason to give way, not an end (rule 1, "three answers").
func TestGiveWayWhenTheSettingsCannotBeRead(t *testing.T) {
	core, _ := pgCore(t)
	switchOn(t, core, `{"enabled": true, "manual": {"enabled": true}}`)
	broken := warmup.New(func(context.Context, func(tx pgx.Tx) error) error { return errors.New("system database unreachable") })
	g := &warmup.GiveWayer{Core: broken}
	d := g.Check(context.Background(), warmup.Target{ServerID: "s1", InstanceID: 1, Part: warmup.PartManual})
	if d.Proceed || d.Cancel || d.Reason != warmup.ReasonUnreadable {
		t.Fatalf("unreadable: %+v", d)
	}
}

// A change of the settings that ends the slices that run: a part that works is switched off (the master or its own switch), or the pause of all warming
// begins. Switching something on, a part that did not work, and a change of a limit stop nothing.
func TestStopIsNeededWhenAPartGoesOffOrAPauseBegins(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	on := warmup.Default()
	on.Enabled, on.Manual.Enabled, on.Keeper.Enabled = true, true, true
	change := func(f func(*warmup.Settings)) warmup.Settings { s := on; f(&s); return s }
	until := now.Add(time.Hour)
	for _, c := range []struct {
		name          string
		before, after warmup.Settings
		want          bool
	}{
		{"the master goes off", on, change(func(s *warmup.Settings) { s.Enabled = false }), true},
		{"manual goes off", on, change(func(s *warmup.Settings) { s.Manual.Enabled = false }), true},
		{"the keeper goes off", on, change(func(s *warmup.Settings) { s.Keeper.Enabled = false }), true},
		{"a pause begins", on, change(func(s *warmup.Settings) { s.PausedUntil = &until }), true},
		{"a pause that was there", change(func(s *warmup.Settings) { s.PausedUntil = &until }), change(func(s *warmup.Settings) { s.PausedUntil = &until; s.Generation++ }), false},
		{"the pause ends", change(func(s *warmup.Settings) { s.PausedUntil = &until }), on, false},
		{"switched on", warmup.Default(), on, false},
		{"a part that did not work", change(func(s *warmup.Settings) { s.Manual.Enabled = false }), change(func(s *warmup.Settings) { s.Manual.Enabled = false; s.Keeper.Enabled = true; s.Advice.Enabled = true }), false},
		{"another part goes off", on, change(func(s *warmup.Settings) { s.Advice.Enabled = false }), false},
		{"a limit changes", on, change(func(s *warmup.Settings) { s.Limits.ChunkBlocks = 64 }), false},
	} {
		if got := warmup.StopNeeded(c.before, c.after, now); got != c.want {
			t.Errorf("%s: %v want %v", c.name, got, c.want)
		}
	}
	past := now.Add(-time.Minute)
	expired := change(func(s *warmup.Settings) { s.PausedUntil = &past })
	if warmup.StopNeeded(on, expired, now) {
		t.Error("a pause that is over began a stop")
	}
}
