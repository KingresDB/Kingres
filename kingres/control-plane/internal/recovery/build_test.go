// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package recovery

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func obs(kind string, result *string, at time.Time) Observation {
	return Observation{Kind: kind, Result: result, ObservedAt: at, Source: "external"}
}

func TestEpisodeStep(t *testing.T) {
	cases := []struct {
		name       string
		open       *OpenEpisode
		have, want int
		act        Action
	}{
		{"whole and nothing open", nil, 2, 2, ActNone},
		{"short opens", nil, 1, 2, ActOpen},
		{"short again updates", &OpenEpisode{ID: 1}, 0, 2, ActUpdate},
		{"whole closes", &OpenEpisode{ID: 1}, 2, 2, ActClose},
		{"more than requested closes", &OpenEpisode{ID: 1}, 3, 2, ActClose},
		{"nothing requested does nothing", nil, 0, 0, ActNone},
		{"nothing requested closes an open episode", &OpenEpisode{ID: 1}, 0, 0, ActClose},
	}
	for _, c := range cases {
		if got := EpisodeStep(c.open, c.have, c.want); got != c.act {
			t.Errorf("%s: got %d, want %d", c.name, got, c.act)
		}
	}
}

func TestAutomaticFailoverMeasuresFromDetection(t *testing.T) {
	det := t0.Add(-40 * time.Second)
	prom, fin, wr, restored := t0.Add(3*time.Second), t0.Add(45*time.Second), t0.Add(10*time.Second), t0.Add(95*time.Second)
	f := GroupFacts{Group: 2, FromServer: "a", ToServer: "b", Outcome: "done", DetectedAt: &det, DecidedAt: t0, PromotedAt: &prom, WritesResumed: &wr, FinishedAt: &fin,
		Episode: &Episode{ID: 7, ShardGroupID: 2, StartedAt: t0.Add(4 * time.Second), EndedAt: &restored, Requested: 1, MinStreaming: 0, LastStreaming: 1},
		Observations: []Observation{obs(KindClientWrite, ptr(ResultPass), t0.Add(50*time.Second)), obs(KindClientRead, ptr(ResultPass), t0.Add(20*time.Second)),
			obs(KindClientRead, ptr(ResultPass), t0.Add(30*time.Second))}}
	g := BuildGroup(f, t0.Add(10*time.Minute))
	if g.Reference.Kind != MDetected {
		t.Fatalf("reference %s", g.Reference.Kind)
	}
	want := map[string]float64{"toPromoted": 43, "toWritesResumed": 50, "toTaskFinished": 85, "toFirstClientRead": 60, "toFirstClientWrite": 90, "toRedundancyRestored": 135}
	for k, v := range want {
		if g.Durations[k] == nil || *g.Durations[k] != v {
			t.Errorf("%s: %v, want %v", k, g.Durations[k], v)
		}
	}
	if g.Redundancy.DegradedSeconds == nil || *g.Redundancy.DegradedSeconds != 91 || g.Redundancy.Open || !g.Redundancy.Known {
		t.Errorf("redundancy %+v", g.Redundancy)
	}
}

func TestManualFailoverHasNoDetectionAndUnknownIsNotInvented(t *testing.T) {
	prom := t0.Add(2 * time.Second)
	g := BuildGroup(GroupFacts{Group: 1, FromServer: "a", Outcome: "pending", DecidedAt: t0, PromotedAt: &prom}, t0.Add(time.Minute))
	if g.Reference.Kind != MDecided {
		t.Fatalf("reference %s", g.Reference.Kind)
	}
	for _, m := range g.Milestones {
		switch m.Kind {
		case MDetected, MWritesResumed, MTaskFinished, MFirstClientRead, MFirstClientWrite, MRedundancyRestored:
			if m.At != nil || m.Source != "unknown" && m.Kind != MRedundancyRestored {
				t.Errorf("%s is not unknown: %+v", m.Kind, m)
			}
		}
	}
	for _, k := range []string{"toWritesResumed", "toTaskFinished", "toFirstClientRead", "toFirstClientWrite", "toRedundancyRestored"} {
		if g.Durations[k] != nil {
			t.Errorf("%s was invented: %v", k, *g.Durations[k])
		}
	}
	if g.Redundancy.Known || g.Redundancy.RestoredAt != nil {
		t.Errorf("redundancy of a group without an episode must be unknown: %+v", g.Redundancy)
	}
}

func TestOpenEpisodeKeepsTheActionOutstanding(t *testing.T) {
	g := BuildGroup(GroupFacts{Group: 3, DecidedAt: t0, Episode: &Episode{ID: 1, StartedAt: t0, Requested: 2, MinStreaming: 0, LastStreaming: 1, LastSeenAt: t0.Add(30 * time.Second)}}, t0.Add(time.Hour))
	if !g.Redundancy.Open || g.Redundancy.RestoredAt != nil || g.Redundancy.OutstandingAction == "" || g.Durations["toRedundancyRestored"] != nil {
		t.Fatalf("%+v", g.Redundancy)
	}
	// the last sighting is old: the seconds are not counted up to now
	if *g.Redundancy.DegradedSeconds != 30 {
		t.Errorf("degraded %v", *g.Redundancy.DegradedSeconds)
	}
	if g.Redundancy.AlertSubject != "cluster|group:3" {
		t.Errorf("subject %s", g.Redundancy.AlertSubject)
	}
}

func TestAFailedClientReadDoesNotCountAsRecovery(t *testing.T) {
	g := BuildGroup(GroupFacts{Group: 1, DecidedAt: t0, Observations: []Observation{obs(KindClientRead, ptr(ResultFail), t0.Add(5*time.Second))}}, t0.Add(time.Minute))
	if g.Durations["toFirstClientRead"] != nil {
		t.Fatal("a failed read was taken as the first read")
	}
}

func TestDrillStatus(t *testing.T) {
	pass, fail := ptr(ResultPass), ptr(ResultFail)
	fin := t0.Add(5 * time.Minute)
	after := fin.Add(time.Minute)
	cases := []struct {
		name  string
		state string
		obs   []Observation
		want  string
	}{
		{"planned is untested", "planned", nil, DrillUntested},
		{"a check of a planned restore never counts", "planned", []Observation{obs(KindDataCheck, pass, after)}, DrillUntested},
		{"running", "running", nil, DrillInProgress},
		{"completed with nothing recorded", "completed", nil, DrillCompletedUnchecked},
		{"completed with a passed check", "completed", []Observation{obs(KindDataCheck, pass, after)}, DrillPassed},
		{"a last confirmed transaction alone is never passed", "completed", []Observation{obs(KindLastConfirmedTransaction, nil, t0)}, DrillCompletedUnchecked},
		{"completed with a failed check", "completed", []Observation{obs(KindDataCheck, pass, after), obs(KindApplicationCheck, fail, after)}, DrillFailed},
		{"a later pass corrects an earlier failure of the same check", "completed", []Observation{named(obs(KindDataCheck, fail, after), "r"), named(obs(KindDataCheck, pass, after.Add(time.Minute)), "r")}, DrillPassed},
		{"a later failure beats an earlier pass", "completed", []Observation{named(obs(KindDataCheck, pass, after), "r"), named(obs(KindDataCheck, fail, after.Add(time.Minute)), "r")}, DrillFailed},
		{"a check before the restore finished does not count", "completed", []Observation{obs(KindDataCheck, pass, t0)}, DrillCompletedUnchecked},
		{"an early check does not hide the real one", "completed", []Observation{obs(KindDataCheck, pass, t0), named(obs(KindDataCheck, fail, after), "x")}, DrillFailed},
		{"a backdated check (year 1970) does not count", "completed", []Observation{obs(KindDataCheck, pass, time.Unix(0, 0))}, DrillCompletedUnchecked},
		{"failed", "failed", nil, DrillFailed},
		{"rolled back", "rolledBack", nil, DrillFailed},
		{"client reads do not verify data", "completed", []Observation{obs(KindClientRead, pass, after)}, DrillCompletedUnchecked},
	}
	for _, c := range cases {
		got, _ := DrillStatus(DrillFacts{State: c.state, Finished: &fin, Observations: c.obs})
		if got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
	_, unk := DrillStatus(DrillFacts{State: "completed", Finished: &fin})
	if len(unk) != 2 {
		t.Errorf("unknown %v", unk)
	}
}

func named(o Observation, name string) Observation { o.Name = name; return o }

func TestAReadBeforeTheFailoverOrWithoutAResultIsNotTheFirstRead(t *testing.T) {
	early := obs(KindClientRead, ptr(ResultPass), t0.Add(-5*time.Minute))
	noResult := obs(KindClientRead, nil, t0.Add(6*time.Second))
	real := obs(KindClientRead, ptr(ResultPass), t0.Add(25*time.Second))
	g := BuildGroup(GroupFacts{Group: 1, DecidedAt: t0, Observations: []Observation{early, noResult, real}}, t0.Add(time.Minute))
	if g.Durations["toFirstClientRead"] == nil || *g.Durations["toFirstClientRead"] != 25 {
		t.Fatalf("first read %v", g.Durations["toFirstClientRead"])
	}
	flags := 0
	for _, o := range g.Observations {
		if o.OutsideWindow {
			flags++
		}
	}
	if flags != 1 {
		t.Errorf("%d observations flagged outside the window, want 1", flags)
	}
}

func TestAnEpisodeThatEndedWithoutBeingWholeIsNotARestoredRedundancy(t *testing.T) {
	end := t0.Add(time.Minute)
	why := "notRequested"
	g := BuildGroup(GroupFacts{Group: 1, DecidedAt: t0, Episode: &Episode{ID: 1, StartedAt: t0, EndedAt: &end, EndReason: &why, Requested: 2}}, t0.Add(time.Hour))
	if g.Redundancy.RestoredAt != nil || g.Durations["toRedundancyRestored"] != nil || g.Redundancy.OutstandingAction == "" {
		t.Fatalf("%+v", g.Redundancy)
	}
	whole := "whole"
	g = BuildGroup(GroupFacts{Group: 1, DecidedAt: t0.Add(30 * time.Second), Episode: &Episode{ID: 1, StartedAt: t0, EndedAt: &end, EndReason: &whole, EndUncertain: true, Requested: 2}}, t0.Add(time.Hour))
	if !g.Redundancy.PreExisting || !g.Redundancy.RestoredAtIsUpperBound || g.Redundancy.RestoredAt == nil {
		t.Fatalf("%+v", g.Redundancy)
	}
}

func TestValidate(t *testing.T) {
	ok := ObservationRequest{SubjectType: SubjectFailover, SubjectID: "12", Kind: KindClientRead, ShardGroupID: ptr(int32(1)), Result: ptr(ResultPass), ObservedAt: t0}
	if err := ok.Validate(t0); err != nil {
		t.Fatal(err)
	}
	bad := []ObservationRequest{
		{SubjectType: "other", SubjectID: "12", Kind: KindClientRead, ObservedAt: t0},
		{SubjectType: SubjectFailover, SubjectID: "x", Kind: KindClientRead, ObservedAt: t0},
		{SubjectType: SubjectFailover, SubjectID: "12", Kind: "nope", ObservedAt: t0},
		{SubjectType: SubjectRestore, SubjectID: "12", Kind: KindDataCheck, ObservedAt: t0},
		{SubjectType: SubjectRestore, SubjectID: "12", Kind: KindLastConfirmedTransaction, Result: ptr(ResultPass), ObservedAt: t0},
		{SubjectType: SubjectRestore, SubjectID: "12", Kind: KindDataCheck, Result: ptr("maybe"), ObservedAt: t0},
		{SubjectType: SubjectRestore, SubjectID: "12", Kind: KindClientRead, ShardGroupID: ptr(int32(1)), ObservedAt: t0},
		{SubjectType: SubjectFailover, SubjectID: "12", Kind: KindClientRead, ObservedAt: t0.Add(time.Hour)},
		{SubjectType: SubjectFailover, SubjectID: "12", Kind: KindClientRead},
		{SubjectType: SubjectFailover, SubjectID: "12", Kind: KindClientRead, ObservedAt: t0, Detail: string(make([]byte, 501))},
		{SubjectType: SubjectFailover, SubjectID: "12", Kind: KindClientRead, ObservedAt: t0, Name: "a\nb"},
		{SubjectType: SubjectFailover, SubjectID: "05", Kind: KindClientRead, ShardGroupID: ptr(int32(1)), Result: ptr(ResultPass), ObservedAt: t0},
		{SubjectType: SubjectFailover, SubjectID: "+5", Kind: KindClientRead, ShardGroupID: ptr(int32(1)), Result: ptr(ResultPass), ObservedAt: t0},
		{SubjectType: SubjectFailover, SubjectID: "0", Kind: KindClientRead, ShardGroupID: ptr(int32(1)), Result: ptr(ResultPass), ObservedAt: t0},
		{SubjectType: SubjectFailover, SubjectID: "12", Kind: KindClientRead, ShardGroupID: ptr(int32(1)), ObservedAt: t0},
		{SubjectType: SubjectFailover, SubjectID: "12", Kind: KindClientWrite, Result: ptr(ResultPass), ObservedAt: t0},
	}
	for i, b := range bad {
		if err := b.Validate(t0); err == nil {
			t.Errorf("case %d was accepted: %+v", i, b)
		}
	}
}

func withID(o Observation, id int64) Observation { o.ID = id; return o }

// "Latest" is the order of recording, not the time the client gives.
func TestTheLatestResultOfACheckIsTheLastRecordedNotTheLatestObservedAt(t *testing.T) {
	pass, fail := ptr(ResultPass), ptr(ResultFail)
	fin := t0
	at1, at2 := t0.Add(10*time.Minute), t0.Add(8*time.Minute)
	status := func(obs ...Observation) string {
		s, _ := DrillStatus(DrillFacts{State: "completed", Finished: &fin, Observations: obs})
		return s
	}
	// the pass has the later observedAt, the failure was recorded later: failed
	if got := status(withID(named(obs(KindDataCheck, pass, at1), "r"), 1), withID(named(obs(KindDataCheck, fail, at2), "r"), 2)); got != DrillFailed {
		t.Errorf("a failure recorded after a pass with an earlier observedAt: %s", got)
	}
	// the same rows given in another order: the ids decide
	if got := status(withID(named(obs(KindDataCheck, fail, at2), "r"), 2), withID(named(obs(KindDataCheck, pass, at1), "r"), 1)); got != DrillFailed {
		t.Errorf("order of the slice must not matter: %s", got)
	}
	// a pass posted later, with a later time, after a failure: the check was corrected
	if got := status(withID(named(obs(KindDataCheck, fail, at2), "r"), 1), withID(named(obs(KindDataCheck, pass, at1), "r"), 2)); got != DrillPassed {
		t.Errorf("a pass recorded after a failure: %s", got)
	}
	// a pass posted later with an EARLIER time than the failure also corrects it (recording order, not the clock)
	if got := status(withID(named(obs(KindDataCheck, fail, at1), "r"), 1), withID(named(obs(KindDataCheck, pass, at2), "r"), 2)); got != DrillPassed {
		t.Errorf("a pass recorded after a failure with an earlier time: %s", got)
	}
}

func TestTheClockToleranceOfTheWindow(t *testing.T) {
	fin := t0
	inside := obs(KindDataCheck, ptr(ResultPass), t0.Add(-20*time.Second))
	outside := obs(KindDataCheck, ptr(ResultPass), t0.Add(-40*time.Second))
	if s, _ := DrillStatus(DrillFacts{State: "completed", Finished: &fin, Observations: []Observation{inside}}); s != DrillPassed {
		t.Errorf("20 s before the end is inside the tolerance: %s", s)
	}
	if s, _ := DrillStatus(DrillFacts{State: "completed", Finished: &fin, Observations: []Observation{outside}}); s != DrillCompletedUnchecked {
		t.Errorf("40 s before the end is outside: %s", s)
	}
	g := BuildGroup(GroupFacts{Group: 1, DecidedAt: t0, Observations: []Observation{obs(KindClientRead, ptr(ResultPass), t0.Add(-20*time.Second))}}, t0.Add(time.Minute))
	if d := g.Durations["toFirstClientRead"]; d == nil || *d != 0 || g.Observations[0].OutsideWindow {
		t.Errorf("a read 20 s before the start counts at the start: %v %+v", d, g.Observations[0])
	}
}
