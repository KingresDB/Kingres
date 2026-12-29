// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func autoView() AutoView {
	return AutoView{
		Settings: AutoSettings{Enabled: true, TimeoutSeconds: 30, MaxCount: 1, FailureTimeout: 10 * time.Second},
		Servers: []AutoServer{
			{ID: "s1", Dead: true, Silence: 40 * time.Second, NotLiveFor: 2, Answered: 2, Members: 3, Groups: []int32{1}, WithStandby: []int32{1}},
			{ID: "s2"}, {ID: "s3"},
		},
		HearsMajority: true,
		Now:           time.Unix(1_000_000, 0),
	}
}

// Every row of the table of section 4.3 and the evidence of 4.2.
func TestEvaluateFollowsTheRulesOfTheDesign(t *testing.T) {
	for _, c := range []struct {
		name  string
		mod   func(v *AutoView)
		start string
		limit bool
	}{
		{"a dead server that a majority agrees on is failed over", func(v *AutoView) {}, "s1", false},
		{"off", func(v *AutoView) { v.Settings.Enabled = false }, "", false},
		{"the limit is reached", func(v *AutoView) { v.Settings.EventsSinceReset = 1 }, "", true},
		{"no majority is heard", func(v *AutoView) { v.HearsMajority = false }, "", false},
		{"silent for less than the timeout", func(v *AutoView) { v.Servers[0].Silence = 29 * time.Second }, "", false},
		{"the floor is three failure timeouts", func(v *AutoView) { v.Settings.TimeoutSeconds = 1; v.Servers[0].Silence = 20 * time.Second }, "", false},
		{"not dead for the tracker", func(v *AutoView) { v.Servers[0].Dead = false }, "", false},
		{"the others still hear it", func(v *AutoView) { v.Servers[0].NotLiveFor = 1 }, "", false},
		{"exactly half of the members agree is not a majority", func(v *AutoView) { v.Servers[0].NotLiveFor, v.Servers[0].Members = 2, 4 }, "", false},
		{"no member answered", func(v *AutoView) { v.Servers[0].NotLiveFor, v.Servers[0].Answered, v.Servers[0].Members = 0, 0, 3 }, "", false},
		{"silent for exactly the timeout", func(v *AutoView) { v.Servers[0].Silence = 30 * time.Second }, "s1", false},
		{"another failover is unfinished", func(v *AutoView) { v.Unfinished = true }, "", false},
		{"a group of it was failed over a minute ago", func(v *AutoView) { v.LastEnded = map[int32]time.Time{1: v.Now.Add(-time.Minute)} }, "", false},
		{"a restore of the cluster is under way", func(v *AutoView) { v.RestoreAll = true }, "", false},
		{"a restore of the group of the dead server holds its failover back", func(v *AutoView) { v.RestoreGroups = []int32{1} }, "", false},
		{"a restore of another group does not hold it", func(v *AutoView) { v.RestoreGroups = []int32{9} }, "s1", false},
		{"no group has a standby", func(v *AutoView) { v.Servers[0].WithStandby = nil }, "", false},
	} {
		v := autoView()
		c.mod(&v)
		d := Evaluate(v)
		if d.Start != c.start || d.LimitReached != c.limit {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
	// A cool-down that has passed does not hold it back.
	v := autoView()
	v.LastEnded = map[int32]time.Time{1: v.Now.Add(-AutoCooldown - time.Second)}
	if d := Evaluate(v); d.Start != "s1" {
		t.Errorf("after the cool-down: %+v", d)
	}
	// A group without a standby is named for the alert, the others are failed over.
	v = autoView()
	v.Servers[0].Groups = []int32{1, 2}
	if d := Evaluate(v); d.Start != "s1" || len(d.Blocked) != 1 || d.Blocked[0] != 2 {
		t.Errorf("blocked: %+v", d)
	}
}

type autoFake struct {
	v        AutoView
	stopOK   bool
	startErr error
	started  []string
	stops    int
	alerts   []string
	cleared  []string
	subjects []string
}

func (f *autoFake) View(context.Context) (AutoView, error) { return f.v, nil }
func (f *autoFake) StopRebalance(context.Context, string) (bool, error) {
	f.stops++
	return f.stopOK, nil
}
func (f *autoFake) Start(_ context.Context, s string) error {
	f.started = append(f.started, s)
	return f.startErr
}
func (f *autoFake) Alert(_ context.Context, kind, _, subject, message string, raise bool) {
	f.subjects = append(f.subjects, subject+"="+message)
	if raise {
		f.alerts = append(f.alerts, kind)
	} else {
		f.cleared = append(f.cleared, kind)
	}
}
func (f *autoFake) Log(string, ...any) {}

// The rebalance is stopped before the task starts, and a start that waits for it does not happen yet (4.5).
func TestAutoStopsTheRebalanceBeforeItStartsTheTask(t *testing.T) {
	f := &autoFake{v: autoView()}
	a := &Auto{P: f}
	if d, err := a.Step(context.Background()); err != nil || d.Start != "" || len(f.started) != 0 || f.stops != 1 {
		t.Fatalf("%+v %v started %v stops %d", d, err, f.started, f.stops)
	}
	f.stopOK = true
	if d, _ := a.Step(context.Background()); d.Start != "s1" || len(f.started) != 1 {
		t.Fatalf("%+v started %v", d, f.started)
	}
}

// A failed start backs off, and the back-off grows; the limit raises its alert once.
func TestAutoBacksOffAfterAFailedStartAndRaisesTheLimitOnce(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	f := &autoFake{v: autoView(), stopOK: true, startErr: errors.New("lease_still_held")}
	a := &Auto{P: f, Now: func() time.Time { return now }}
	_, _ = a.Step(context.Background())
	if len(f.started) != 1 {
		t.Fatal("no start")
	}
	_, _ = a.Step(context.Background())
	if len(f.started) != 1 {
		t.Fatal("the loop did not back off")
	}
	now = now.Add(61 * time.Second)
	_, _ = a.Step(context.Background())
	if len(f.started) != 2 {
		t.Fatal("the back-off did not end")
	}
	now = now.Add(61 * time.Second)
	_, _ = a.Step(context.Background())
	if len(f.started) != 2 {
		t.Fatal("the second back-off is not longer")
	}
	f2 := &autoFake{v: autoView(), stopOK: true}
	f2.v.Settings.EventsSinceReset = 1
	a2 := &Auto{P: f2}
	for i := 0; i < 3; i++ {
		_, _ = a2.Step(context.Background())
	}
	if len(f2.started) != 0 || len(f2.alerts) != 1 || f2.alerts[0] != "autoFailoverLimitReached" {
		t.Fatalf("started %v alerts %v", f2.started, f2.alerts)
	}
}

// F4-13. A leader that takes over does not know what the one before it raised: its first look clears the alert of the limit when the limit is
// not reached (after a reset, the alert of the old leader would stay for ever), and raises it when it is.
func TestANewLoopClearsTheAlertOfTheLimitWhenItIsNotReached(t *testing.T) {
	f := &autoFake{v: autoView(), stopOK: true}
	a := &Auto{P: f}
	_, _ = a.Step(context.Background())
	if n := countKind(f.cleared, "autoFailoverLimitReached"); n != 1 {
		t.Fatalf("cleared %v", f.cleared)
	}
	f.started = nil
	_, _ = a.Step(context.Background())
	if countKind(f.cleared, "autoFailoverLimitReached") != 1 {
		t.Fatalf("the clear is repeated every look: %v", f.cleared)
	}
	f2 := &autoFake{v: autoView(), stopOK: true}
	f2.v.Settings.EventsSinceReset = 1
	a2 := &Auto{P: f2}
	_, _ = a2.Step(context.Background())
	if countKind(f2.alerts, "autoFailoverLimitReached") != 1 {
		t.Fatalf("raised %v", f2.alerts)
	}
}

// Issue 86: an automatic failover that is wanted and does not start (the start is refused) raises the alert failoverBlocked with the reason, keeps it
// while the loop backs off, and ends it when the start works or the server is no longer to be failed over.
func TestAutoRaisesAnAlertForAStartThatDoesNotHappenAndEndsIt(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	f := &autoFake{v: autoView(), stopOK: true, startErr: errors.New("failover_needs_decision: could lose data")}
	a := &Auto{P: f, Now: func() time.Time { return now }}
	_, _ = a.Step(context.Background())
	var raised string
	for _, s := range f.subjects {
		if strings.HasPrefix(s, "server:s1|auto=") {
			raised = s
		}
	}
	if raised == "" || !strings.Contains(raised, "could lose data") || !strings.Contains(raised, "silent for 40s") {
		t.Fatalf("the alert is not raised with the reason: %v", f.subjects)
	}
	n := len(f.alerts)
	cleared := len(f.cleared)
	_, _ = a.Step(context.Background()) // backing off: the alert stays
	if len(f.cleared) != cleared {
		t.Fatalf("the alert was ended while the loop backs off: %v", f.cleared)
	}
	// The cause goes away: the server is heard again, so the alert ends.
	f.v.Servers[0].Dead = false
	_, _ = a.Step(context.Background())
	if len(f.cleared) != cleared+1 {
		t.Fatalf("the alert was not ended when the server is no longer to be failed over: %v (raised %d)", f.cleared, n)
	}
	// A start that works ends it too.
	f2 := &autoFake{v: autoView(), stopOK: true, startErr: errors.New("busy")}
	a2 := &Auto{P: f2, Now: func() time.Time { return now }}
	_, _ = a2.Step(context.Background())
	now = now.Add(2 * time.Minute)
	f2.startErr = nil
	before := len(f2.cleared)
	_, _ = a2.Step(context.Background())
	if len(f2.cleared) != before+1 || len(f2.started) != 2 {
		t.Fatalf("a start that worked did not end the alert: cleared %v started %v", f2.cleared, f2.started)
	}
}

type settleFake struct {
	autoFake
	settled []bool
}

func (f *settleFake) Settle(_ context.Context, unfinished bool) {
	f.settled = append(f.settled, unfinished)
}

// Issue 86: every look of the leader tells the port whether a failover is unfinished, so that the alert of a decision nothing waits for ends.
func TestAutoTellsThePortWhetherAFailoverIsUnfinished(t *testing.T) {
	f := &settleFake{autoFake: autoFake{v: autoView(), stopOK: true}}
	a := &Auto{P: f}
	_, _ = a.Step(context.Background())
	f.v.Unfinished = true
	_, _ = a.Step(context.Background())
	if len(f.settled) != 2 || f.settled[0] || !f.settled[1] {
		t.Fatalf("settled %v", f.settled)
	}
}

func countKind(list []string, kind string) int {
	n := 0
	for _, k := range list {
		if k == kind {
			n++
		}
	}
	return n
}

// Review finding: the memory of the alerts of starts that did not happen is lost with a leader change or a restart, so the first look of a loop ends
// the alert "server:X|auto" of every server that is not wanted, once; a server that is wanted keeps it.
func TestANewLoopEndsTheAlertsOfStartsThatAreNotWanted(t *testing.T) {
	f := &autoFake{v: autoView(), stopOK: true, startErr: errors.New("busy")}
	f.v.Servers[0].Dead = false // nothing is wanted
	a := &Auto{P: f}
	_, _ = a.Step(context.Background())
	got := 0
	for _, s := range f.subjects {
		if strings.HasPrefix(s, "server:s1|auto=") || strings.HasPrefix(s, "server:s2|auto=") || strings.HasPrefix(s, "server:s3|auto=") {
			got++
		}
	}
	if got != 3 {
		t.Fatalf("the first look did not end the alert of every server that is not wanted: %v", f.subjects)
	}
	_, _ = a.Step(context.Background())
	again := 0
	for _, s := range f.subjects {
		if strings.Contains(s, "|auto=") {
			again++
		}
	}
	if again != 3 {
		t.Fatalf("the ending is repeated at every look: %v", f.subjects)
	}
	// The wanted server keeps its alert at the first look.
	w := &autoFake{v: autoView(), stopOK: true, startErr: errors.New("busy")}
	b := &Auto{P: w}
	_, _ = b.Step(context.Background())
	if countKind(w.cleared, "failoverBlocked") != 2 {
		t.Fatalf("expected the clear of s2 and s3 only: %v %v", w.cleared, w.subjects)
	}
}

// noteFake is autoFake that also hears how long the server had been silent (issue 118).
type noteFake struct {
	*autoFake
	silence    time.Duration
	detectedAt time.Time
}

func (n *noteFake) NoteSilence(_ string, silence time.Duration, detectedAt time.Time) {
	n.silence, n.detectedAt = silence, detectedAt
}

// The detection time is the start of the silence at the moment it was measured; it does not move with the wait for the rebalance to stop.
func TestTheDetectionTimeIsTakenWhereTheSilenceIsMeasured(t *testing.T) {
	v := autoView()
	d := Evaluate(v)
	if want := v.Now.Add(-40 * time.Second); d.Start != "s1" || !d.DetectedAt.Equal(want) || d.Silence != 40*time.Second {
		t.Fatalf("%+v want detected at %v", d, want)
	}
	f := &noteFake{autoFake: &autoFake{v: autoView(), stopOK: true}}
	a := &Auto{P: f}
	if _, err := a.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if dt := time.Since(f.detectedAt) - 40*time.Second; dt < 0 || dt > 5*time.Second || f.silence != 40*time.Second {
		t.Errorf("the start heard %v after %v", f.detectedAt, f.silence)
	}
}
