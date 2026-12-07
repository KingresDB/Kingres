// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
)

func row(name string, v float64, kv ...string) MetricRow {
	l := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		l[kv[i]] = kv[i+1]
	}
	return MetricRow{Name: name, Labels: l, Value: v}
}

func findCond(conds []monitor.Condition, kind string) []monitor.Condition {
	var out []monitor.Condition
	for _, c := range conds {
		if c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}

func (r *rig) conds() ([]monitor.Condition, map[string]bool) {
	r.t.Helper()
	c, ev, err := r.svc.Tick(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return c, ev
}

// A healthy cluster raises nothing, and the pass says which kinds it looked at (the alert table clears the others' absence).
func TestHealthyClusterRaisesNothing(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	conds, ev := r.conds()
	if len(conds) != 0 {
		t.Fatalf("%+v", conds)
	}
	for _, k := range []string{AlertMemberBacklog, AlertWaitHigh, AlertInDoubt, AlertErrorsHigh, AlertGroupNotReady, AlertWindowOverrun, AlertIncident, AlertClockAnomaly} {
		if !ev[k] {
			t.Errorf("kind %s was not evaluated", k)
		}
		if AlertTitles[k] == "" {
			t.Errorf("no title for %s", k)
		}
	}
}

// The group and the node that block are named, in the subject and in the message; the severity follows the mode (statements fail in enforce).
func TestGroupNotReadyNamesTheBlockingGroup(t *testing.T) {
	for _, tc := range []struct {
		mode Mode
		sev  string
	}{{ModeEnforce, "critical"}, {ModeObserve, "warning"}} {
		r := newRig(t)
		r.steady(testDB, tc.mode, time.Hour)
		r.fake.With(3, func(n *FakeNode) { n.db(testDB).GroupReady = false; n.db(testDB).Note = "restore" })
		conds, _ := r.conds()
		got := findCond(conds, AlertGroupNotReady)
		if len(got) != 1 {
			t.Fatalf("%s: %+v", tc.mode, got)
		}
		c := got[0]
		if c.Severity != tc.sev || !strings.Contains(c.Subject, "group:1") || !strings.Contains(c.Subject, "database:shop") || !strings.Contains(c.Subject, "server:h2") ||
			!strings.Contains(c.Message, "Group 1") || !strings.Contains(c.Message, "node 3") || !strings.Contains(c.Message, "restore") {
			t.Fatalf("%s: %+v", tc.mode, c)
		}
	}
}

// A database that only records raises no readiness alert: it is the precondition of the next stage, shown in the status.
func TestRecordRaisesNoReadinessAlert(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeRecord, time.Hour)
	r.fake.With(3, func(n *FakeNode) { n.db(testDB).GroupReady = false })
	if conds, _ := r.conds(); len(findCond(conds, AlertGroupNotReady)) != 0 {
		t.Fatalf("%+v", conds)
	}
}

// A young group after a failover is information, a cluster in a gap names the reason, a node with other settings names the group.
func TestYoungGapAndSettingsConditions(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.fake.With(5, func(n *FakeNode) { n.Young = true })
	conds, _ := r.conds()
	young := findCond(conds, AlertGroupNotReady)
	if len(young) != 1 || young[0].Severity != "info" || !strings.Contains(young[0].Subject, "group:2") || !strings.Contains(young[0].Subject, "young") {
		t.Fatalf("%+v", young)
	}

	r2 := newRig(t)
	r2.steady(testDB, ModeEnforce, time.Hour)
	st := r2.state(testDB)
	st.ClusterReady, st.GapReason = false, "group 2 was promoted"
	_ = r2.store.Put(context.Background(), st)
	r2.fake.All(func(n *FakeNode) { n.db(testDB).ClusterReady = false })
	conds, _ = r2.conds()
	var gap *monitor.Condition
	for _, c := range findCond(conds, AlertGroupNotReady) {
		if strings.Contains(c.Subject, "readiness") {
			gap = &c
		}
	}
	if gap == nil || gap.Severity != "critical" || !strings.Contains(gap.Message, "group 2 was promoted") {
		t.Fatalf("%+v", conds)
	}

	r3 := newRig(t)
	r3.steady(testDB, ModeEnforce, time.Hour)
	r3.fake.With(3, func(n *FakeNode) { n.DtxWindow = 3 * time.Second })
	conds, _ = r3.conds()
	diff := findCond(conds, AlertGroupNotReady)
	if len(diff) != 1 || !strings.Contains(diff[0].Subject, "group:1") || !strings.Contains(diff[0].Subject, "settings") || !strings.Contains(diff[0].Message, "dtx_window") {
		t.Fatalf("%+v", conds)
	}
}

func TestMemberBacklogAlert(t *testing.T) {
	r := newRig(t)
	r.set.MemberMaxRows = 10_000
	r.steady(testDB, ModeObserve, time.Hour)
	r.fake.With(3, func(n *FakeNode) { n.MemberRows = 5_000 })
	conds, _ := r.conds()
	if g := findCond(conds, AlertMemberBacklog); len(g) != 1 || g[0].Severity != "warning" || !strings.Contains(g[0].Subject, "group:1") {
		t.Fatalf("at half of the cap: %+v", g)
	}
	r.fake.With(3, func(n *FakeNode) { n.MemberRows = 10_000 })
	conds, _ = r.conds()
	if g := findCond(conds, AlertMemberBacklog); len(g) != 1 || g[0].Severity != "critical" {
		t.Fatalf("at the cap: %+v", g)
	}
	r.fake.With(3, func(n *FakeNode) { n.MemberRows = 4_999 })
	if conds, _ = r.conds(); len(findCond(conds, AlertMemberBacklog)) != 0 {
		t.Fatalf("below half: %+v", conds)
	}
}

func TestInDoubtDecidedTransactionAlert(t *testing.T) {
	for _, tc := range []struct {
		age  time.Duration
		want string
	}{{5 * time.Second, ""}, {10 * time.Second, "warning"}, {59 * time.Second, "warning"}, {60 * time.Second, "critical"}} {
		r := newRig(t)
		r.steady(testDB, ModeEnforce, time.Hour)
		r.fake.With(5, func(n *FakeNode) { n.DecidedPending = ageOf(tc.age) })
		conds, _ := r.conds()
		g := findCond(conds, AlertInDoubt)
		if tc.want == "" {
			if len(g) != 0 {
				t.Errorf("%s: %+v", tc.age, g)
			}
			continue
		}
		if len(g) != 1 || g[0].Severity != tc.want || !strings.Contains(g[0].Subject, "group:2") {
			t.Errorf("%s: %+v", tc.age, g)
		}
	}
}

func TestClockAnomalyAndIncidentAlerts(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.fake.With(3, func(n *FakeNode) { n.ClockAnomaly = true; n.Incidents = 2 })
	conds, _ := r.conds()
	if g := findCond(conds, AlertClockAnomaly); len(g) != 1 || g[0].Severity != "critical" || !strings.Contains(g[0].Message, "node 3") {
		t.Fatalf("%+v", g)
	}
	if g := findCond(conds, AlertIncident); len(g) != 1 || g[0].Severity != "warning" || !strings.Contains(g[0].Message, "2 row") {
		t.Fatalf("%+v", g)
	}
}

// The overrun, error and wait alerts follow the change of the counters between two passes; the first pass has nothing to compare with, and a node that restarted (a
// smaller counter) counts its new value.
func TestCounterAlerts(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	rows := func(overrun, val, errs, waitSum, waitN float64) []MetricRow {
		return []MetricRow{row(MetricWindowOverrun, overrun), row(MetricValidations, val, "result", "ok"), row(MetricErrors, errs, "sqlstate", "KS030"),
			row(MetricWaitSecondsSum, waitSum), row(MetricWaitSecondsCount, waitN)}
	}
	set := func(rs []MetricRow) { r.fake.With(3, func(n *FakeNode) { n.Rows[testDB] = rs }) }
	set(rows(5, 1000, 3, 10, 100))
	if conds, _ := r.conds(); len(conds) != 0 {
		t.Fatalf("the first pass has no change to judge: %+v", conds)
	}
	// 4 overruns, 1000 validations, 6 errors (0.6 percent: below the threshold), no waits
	set(rows(9, 2000, 9, 10, 100))
	if conds, _ := r.conds(); len(findCond(conds, AlertErrorsHigh)) != 0 || len(findCond(conds, AlertWindowOverrun)) != 1 {
		t.Fatalf("%+v", conds)
	} else if o := findCond(conds, AlertWindowOverrun)[0]; o.Severity != "critical" || !strings.Contains(o.Message, "rolled back") {
		t.Fatalf("in enforce an overrun means rolled back transactions: %+v", o)
	}
	// 100 errors in 1000 validations: ten percent
	set(rows(9, 3000, 109, 10, 100))
	if conds, _ := r.conds(); len(findCond(conds, AlertErrorsHigh)) != 1 || findCond(conds, AlertErrorsHigh)[0].Severity != "critical" || len(findCond(conds, AlertWindowOverrun)) != 0 {
		t.Fatalf("%+v", conds)
	}
	// 3 percent: warning
	set(rows(9, 3100, 112, 10, 100))
	if conds, _ := r.conds(); len(findCond(conds, AlertErrorsHigh)) != 0 { // 3 errors: under the minimum count of 5
		t.Fatalf("%+v", conds)
	}
	set(rows(9, 3300, 118, 10, 100))
	if conds, _ := r.conds(); len(findCond(conds, AlertErrorsHigh)) != 1 || findCond(conds, AlertErrorsHigh)[0].Severity != "warning" {
		t.Fatalf("%+v", conds)
	}
	// waits: 20 waits that took 3 s each on average, the limit is 5 s so half is 2.5 s
	set(rows(9, 3300, 118, 70, 120))
	if conds, _ := r.conds(); len(findCond(conds, AlertWaitHigh)) != 1 {
		t.Fatalf("%+v", conds)
	}
	// the node restarts: counters from zero; the new values are the change
	set(rows(0, 0, 0, 0, 0))
	if conds, _ := r.conds(); len(conds) != 0 {
		t.Fatalf("%+v", conds)
	}
	set(rows(2, 50, 0, 0, 0))
	if conds, _ := r.conds(); len(findCond(conds, AlertWindowOverrun)) != 1 {
		t.Fatalf("a restart's new counter value was lost: %+v", conds)
	}
	// in observe the overrun is only counted
	rr := newRig(t)
	rr.steady(testDB, ModeObserve, time.Hour)
	rr.fake.With(3, func(n *FakeNode) { n.Rows[testDB] = []MetricRow{row(MetricWindowOverrun, 0)} })
	rr.conds()
	rr.fake.With(3, func(n *FakeNode) { n.Rows[testDB] = []MetricRow{row(MetricWindowOverrun, 3)} })
	conds, _ := rr.conds()
	if o := findCond(conds, AlertWindowOverrun); len(o) != 1 || o[0].Severity != "warning" || !strings.Contains(o[0].Message, "only counted") {
		t.Fatalf("%+v", o)
	}
}

// The rows of the nodes are summed by name and labels, an age is the maximum, unknown names are left out.
func TestAggregateMetrics(t *testing.T) {
	got := aggregate(map[int32][]MetricRow{
		1: {row(MetricValidations, 5, "result", "ok"), row(MetricValidations, 1, "result", "retaken"), row(MetricDecidedPending, 3), row(MetricMemberRows, 10), row("av_secret", 1)},
		3: {row(MetricValidations, 7, "result", "ok"), row(MetricDecidedPending, 9), row(MetricMemberRows, 20)},
	})
	want := map[string]float64{"av_validations_total/ok": 12, "av_validations_total/retaken": 1, "av_decided_pending_age_seconds/": 9, "dtx_member_rows/": 30}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for _, g := range got {
		if w, ok := want[g.Name+"/"+g.Labels["result"]]; !ok || w != g.Value {
			t.Errorf("%+v", g)
		}
	}
}

// The titles of the alert kinds are the ones the alert table shows (the monitor keeps the table).
func TestAlertTitlesAreTheMonitorsAndKindsAreManaged(t *testing.T) {
	for k, title := range AlertTitles {
		got, ok := monitor.Title(k)
		if !ok || got != title {
			t.Errorf("%s: the monitor says %q (%t), the keeper %q", k, got, ok, title)
		}
	}
	if len(AlertTitles) != 8 {
		t.Fatalf("%d kinds", len(AlertTitles))
	}
}

// The keeper is a job of the manager leader's scheduler and hands each pass to the reconciliation.
func TestJobRunsTheKeeper(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.fake.With(3, func(n *FakeNode) { n.db(testDB).GroupReady = false })
	var got []monitor.Condition
	var ev map[string]bool
	j := r.svc.Job(10*time.Second, func(_ context.Context, c []monitor.Condition, e map[string]bool) error { got, ev = c, e; return nil })
	if j.Name != "atomicvis.keeper" || j.Every != 10*time.Second || j.Run == nil {
		t.Fatalf("%+v", j)
	}
	if err := j.Run(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if len(findCond(got, AlertGroupNotReady)) == 0 || !ev[AlertGroupNotReady] {
		t.Fatalf("%+v %v", got, ev)
	}
}
