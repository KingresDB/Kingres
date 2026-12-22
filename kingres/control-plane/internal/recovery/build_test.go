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
		{"nothing requested does not close", &OpenEpisode{ID: 1}, 0, 0, ActNone},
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
	cases := []struct {
		name  string
		state string
		obs   []Observation
		want  string
	}{
		{"planned is untested", "planned", nil, DrillUntested},
		{"a verification alone never makes a drill", "planned", []Observation{obs(KindDataCheck, pass, t0)}, DrillUntested},
		{"running", "running", nil, DrillInProgress},
		{"completed with nothing recorded", "completed", nil, DrillCompletedUnchecked},
		{"completed with a passed check", "completed", []Observation{obs(KindDataCheck, pass, t0)}, DrillPassed},
		{"completed with a last confirmed transaction", "completed", []Observation{obs(KindLastConfirmedTransaction, nil, t0)}, DrillPassed},
		{"completed with a failed check", "completed", []Observation{obs(KindDataCheck, pass, t0), obs(KindApplicationCheck, fail, t0)}, DrillFailed},
		{"failed", "failed", nil, DrillFailed},
		{"rolled back", "rolledBack", nil, DrillFailed},
		{"client reads do not verify data", "completed", []Observation{obs(KindClientRead, pass, t0)}, DrillCompletedUnchecked},
	}
	for _, c := range cases {
		got, _ := DrillStatus(DrillFacts{State: c.state, Observations: c.obs})
		if got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
	_, unk := DrillStatus(DrillFacts{State: "completed"})
	if len(unk) != 2 {
		t.Errorf("unknown %v", unk)
	}
}

func TestValidate(t *testing.T) {
	ok := ObservationRequest{SubjectType: SubjectFailover, SubjectID: "12", Kind: KindClientRead, ObservedAt: t0}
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
	}
	for i, b := range bad {
		if err := b.Validate(t0); err == nil {
			t.Errorf("case %d was accepted: %+v", i, b)
		}
	}
}
