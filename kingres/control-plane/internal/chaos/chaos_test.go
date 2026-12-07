// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
)

func TestCatalogueInvariants(t *testing.T) {
	if err := CheckCatalogue(); err != nil {
		t.Fatal(err)
	}
	if len(Catalogue) != 12 {
		t.Errorf("N1 to N11 and N8b: %d entries", len(Catalogue))
	}
}

func TestTier0AllowsOnlyTheContractsFaults(t *testing.T) {
	want := map[NemesisID]bool{N1: true, N2: true, N4: true, N7: true, N8: true, N9: true}
	for _, s := range Catalogue {
		if got := s.AllowedOn(bench.Tier0Rig); got != want[s.ID] {
			t.Errorf("%s on tier0: %v, want %v", s.ID, got, want[s.ID])
		}
		if !s.AllowedOn(bench.Tier1Rig) {
			t.Errorf("%s must run on tier1", s.ID)
		}
	}
	// None of the excluded host-wide faults has a tier 0 form.
	for _, id := range []NemesisID{N3, N5, N6, N8b, N10, N11} {
		s, _ := Find(id)
		if s.Tier0 != Tier0No {
			t.Errorf("%s has a tier 0 form", id)
		}
	}
}

func TestEveryMechanismIsCoveredOnTier0AndTier1(t *testing.T) {
	for _, tier := range []bench.Tier{bench.Tier0Rig, bench.Tier1Rig} {
		got := MechanismsCovered(tier)
		for _, m := range []Mechanism{MechLocal, MechLease, MechAuto} {
			found := false
			for _, g := range got {
				if g == m {
					found = true
				}
			}
			if !found {
				t.Errorf("tier %s: mechanism %s has no nemesis", tier, m)
			}
		}
	}
}

func TestN8bIsNeverInARandomRun(t *testing.T) {
	s, err := Generate(DefaultParams(1, bench.Tier1Rig, 4*3600*1000, 3))
	if err != nil {
		t.Fatal(err)
	}
	if s.CountByNemesis()[N8b] != 0 {
		t.Errorf("N8b appeared in a random schedule")
	}
	p := DefaultParams(1, bench.Tier1Rig, 3600*1000, 3)
	p.Nemeses = []NemesisID{N8b}
	if s, err := Generate(p); err != nil || len(s.Events) == 0 {
		t.Errorf("N8b by name: %v", err)
	}
}

func TestGenerateIsAPureFunctionOfTheSeed(t *testing.T) {
	p := DefaultParams(42, bench.Tier1Rig, 4*3600*1000, 3)
	a, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Generate(p)
	ja, _ := a.JSON()
	jb, _ := b.JSON()
	if string(ja) != string(jb) {
		t.Fatalf("the same seed gave two schedules")
	}
	p.Seed = 43
	c, _ := Generate(p)
	jc, _ := c.JSON()
	if string(ja) == string(jc) {
		t.Errorf("different seeds gave the same schedule")
	}
	if len(a.Events) < 20 {
		t.Errorf("only %d events in 4 hours", len(a.Events))
	}
}

func TestEveryEventHasAHealAndIsValid(t *testing.T) {
	for seed := uint64(1); seed <= 20; seed++ {
		for _, tier := range []bench.Tier{bench.Tier0Rig, bench.Tier1Rig} {
			s, err := Generate(DefaultParams(seed, tier, 2*3600*1000, 3))
			if err != nil {
				t.Fatalf("seed %d tier %s: %v", seed, tier, err)
			}
			for _, e := range s.Events {
				if e.HealAfterMs <= 0 {
					t.Fatalf("event %d has no heal", e.ID)
				}
			}
		}
	}
}

func TestTier0ScheduleNeverHoldsAHostWideFault(t *testing.T) {
	for seed := uint64(1); seed <= 30; seed++ {
		s, err := Generate(DefaultParams(seed, bench.Tier0Rig, 3600*1000, 3))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range s.Events {
			switch e.Nemesis {
			case N1, N2, N4, N7, N8, N9:
			default:
				t.Fatalf("seed %d: %s on tier0", seed, e.Nemesis)
			}
		}
	}
}

func TestMixCoversEveryAllowedNemesis(t *testing.T) {
	s, _ := Generate(DefaultParams(7, bench.Tier1Rig, 40*3600*1000, 3))
	c := s.CountByNemesis()
	for _, sp := range Catalogue {
		if sp.NotALeaseTest {
			continue
		}
		if c[sp.ID] == 0 {
			t.Errorf("%s never drawn in a long schedule", sp.ID)
		}
	}
}

func TestAutoFailoverEventsRespectTheCoolDownPerGroup(t *testing.T) {
	p := DefaultParams(5, bench.Tier1Rig, 20*3600*1000, 3)
	s, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	last := map[int]int64{}
	n := 0
	for _, e := range s.Events {
		sp, _ := Find(e.Nemesis)
		if !sp.CanReachAuto {
			continue
		}
		n++
		if l, ok := last[e.Group]; ok && e.AtMs-l < p.CoolDownMs+p.StableEstimateMs {
			t.Fatalf("group %d: events %d ms apart, less than cool-down plus stable estimate", e.Group, e.AtMs-l)
		}
		last[e.Group] = e.AtMs
	}
	if n == 0 {
		t.Errorf("no auto-capable event drawn")
	}
}

func TestTriggeredAndCompoundEvents(t *testing.T) {
	p := DefaultParams(9, bench.Tier1Rig, 6*3600*1000, 3)
	p.TriggeredPercent = 50
	p.MovePhases = []string{"preparing", "copying", "catching_up", "switching"}
	p.CompoundPercent = 30
	s, err := Generate(p)
	if err != nil {
		t.Fatal(err)
	}
	trig, overlap := 0, 0
	var prevEnd int64
	for _, e := range s.Events {
		if e.Trigger != nil {
			trig++
			if e.AtMs != 0 {
				t.Errorf("triggered event with an offset")
			}
			continue
		}
		if e.AtMs < prevEnd {
			overlap++
		}
		prevEnd = e.AtMs + e.HealAfterMs
	}
	if trig == 0 {
		t.Errorf("no triggered event")
	}
	if overlap == 0 {
		t.Errorf("no compound event (two faults at once)")
	}
}

func TestGenerateRefusals(t *testing.T) {
	if _, err := Generate(Params{Groups: 0, DurationMs: 1, MinGapMs: 1, MaxGapMs: 2, Tier: bench.Tier1Rig}); err == nil {
		t.Errorf("no groups")
	}
	p := DefaultParams(1, bench.Tier0Rig, 1000000, 3)
	p.Nemeses = []NemesisID{N3}
	if _, err := Generate(p); err == nil || !strings.Contains(err.Error(), "does not run on tier") {
		t.Errorf("power off on tier0: %v", err)
	}
	p.Nemeses = []NemesisID{"N99"}
	if _, err := Generate(p); err == nil {
		t.Errorf("unknown nemesis")
	}
	p = DefaultParams(1, bench.Tier1Rig, 1000000, 3)
	p.MaxGapMs = 1
	if _, err := Generate(p); err == nil {
		t.Errorf("bad gap bounds")
	}
}

func TestScheduleFileRoundTripAndValidate(t *testing.T) {
	s, _ := Generate(DefaultParams(3, bench.Tier1Rig, 3600*1000, 3))
	b, _ := s.JSON()
	r, err := ParseSchedule(b)
	if err != nil || !reflect.DeepEqual(s, r) {
		t.Fatalf("round trip: %v", err)
	}
	bad := *s
	bad.Events = append([]Event(nil), s.Events...)
	bad.Events[0].HealAfterMs = 0
	if bad.Validate() == nil {
		t.Errorf("event without a heal")
	}
	bad.Events[0] = s.Events[0]
	bad.Events[0].Group = 9
	if bad.Validate() == nil {
		t.Errorf("group outside topology")
	}
	bad.Events[0] = s.Events[0]
	bad.Events[0].Selector = SelLink
	if sp, _ := Find(bad.Events[0].Nemesis); !contains(sp.Selectors, SelLink) && bad.Validate() == nil {
		t.Errorf("selector not valid for the nemesis")
	}
	bad = *s
	bad.Events = append([]Event(nil), s.Events...)
	bad.Events[0], bad.Events[1] = bad.Events[1], bad.Events[0]
	if bad.Events[0].AtMs > bad.Events[1].AtMs && bad.Validate() == nil {
		t.Errorf("unsorted events")
	}
	if got := len(s.Shrink()); got != len(s.Events) {
		t.Errorf("shrink gave %d candidates for %d events", got, len(s.Events))
	}
}

func contains(l []Selector, s Selector) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func obs(at int64, stable bool, syncs int) Observation {
	return Observation{AtMs: at, MajorityReachable: true, Stable: stable, Durability: "sync",
		Groups: []GroupObs{{Group: 0, Primary: "a", StreamingSync: syncs}, {Group: 1, Primary: "b", StreamingSync: syncs}}}
}

func TestBudgetClassIsLive(t *testing.T) {
	ev := Event{ID: 3, Group: 0}
	cases := []struct {
		name string
		o    Observation
		want bool
	}{
		{"all well", obs(10, true, 1), false},
		{"no streaming sync standby", obs(10, true, 0), true},
		{"no majority", func() Observation { o := obs(10, true, 1); o.MajorityReachable = false; return o }(), true},
		{"durability not sync", func() Observation { o := obs(10, true, 1); o.Durability = "off"; return o }(), true},
		{"earlier recovery incomplete (two failures at once)", obs(10, false, 1), true},
		{"group not observed", Observation{AtMs: 10, MajorityReachable: true, Stable: true, Durability: "sync"}, true},
	}
	for _, c := range cases {
		var b BudgetState
		b.Apply(ev, c.o)
		if b.Beyond != c.want {
			t.Errorf("%s: beyond=%v want %v (%s)", c.name, b.Beyond, c.want, b.Reason)
		}
		if b.Beyond && (b.AtEvent != 3 || b.AtMs != 10 || b.Reason == "") {
			t.Errorf("%s: the mark must name the event and the observation: %+v", c.name, b)
		}
	}
	// Sticky: a later good observation does not move it back.
	var b BudgetState
	b.Apply(Event{ID: 1, Group: 0}, obs(5, true, 0))
	b.Apply(Event{ID: 2, Group: 0}, obs(9, true, 1))
	if !b.Beyond || b.AtEvent != 1 {
		t.Errorf("sticky mark lost: %+v", b)
	}
	// The other group's standby does not count for group 0.
	o := obs(10, true, 1)
	o.Groups[0].StreamingSync = 0
	var c BudgetState
	c.Apply(Event{ID: 4, Group: 0}, o)
	if !c.Beyond {
		t.Errorf("group 0 had none while group 1 had one")
	}
}

func TestLossExcusedOnlyAfterTheEventAndWithinTheBound(t *testing.T) {
	within := BudgetState{}
	if within.LossExcused(100, 0, 10) {
		t.Errorf("within budget nothing is excused")
	}
	b := BudgetState{Beyond: true, AtEvent: 2, AtMs: 1000}
	if !b.LossExcused(1500, 3, 5) {
		t.Errorf("after the event and within the bound")
	}
	if b.LossExcused(900, 3, 5) {
		t.Errorf("before the event: a violation")
	}
	if b.LossExcused(1500, 6, 5) {
		t.Errorf("above the announced bound: a violation")
	}
	if b.LossExcused(1000, 0, 5) {
		t.Errorf("at the event itself is not after it")
	}
}

func TestLabelMechanismFromWhatWasObserved(t *testing.T) {
	cases := []struct {
		sig  []Signal
		want Mechanism
	}{
		{nil, MechNone},
		{[]Signal{SigInstanceRestart}, MechLocal},
		{[]Signal{SigLeaseLost, SigInstanceRestart}, MechLease},
		{[]Signal{SigLeaseLost, SigAutoFailoverTask}, MechAuto},
		{[]Signal{SigManualTask}, MechManual},
	}
	for _, c := range cases {
		if got := LabelMechanism(c.sig); got != c.want {
			t.Errorf("%v: %s, want %s", c.sig, got, c.want)
		}
	}
}

// ---- fakes for the scheduler ----

type fakeNem struct {
	applied, healed []Target
	failApply       error
	failHeal        error
	log             *[]string
	name            string
}

func (f *fakeNem) Apply(ctx context.Context, t Target, a map[string]string) error {
	*f.log = append(*f.log, "apply "+f.name+" "+t.Name)
	if f.failApply != nil {
		return f.failApply
	}
	f.applied = append(f.applied, t)
	return nil
}
func (f *fakeNem) Heal(ctx context.Context, t Target) error {
	*f.log = append(*f.log, "heal "+f.name+" "+t.Name)
	if f.failHeal != nil {
		return f.failHeal
	}
	f.healed = append(f.healed, t)
	return nil
}

type fakeEnv struct {
	now         int64
	stableAt    int64 // observations are stable from this time on; 0 means always
	neverStable bool
	syncs       int
	resolveErr  error
	signals     []Signal
	signalsFn   func(since, until int64, group int) []Signal
	cancelAt    int64 // cancel the context when the clock reaches this time
	cancel      context.CancelFunc
	trigger     map[string]int64
}

func (e *fakeEnv) NowMs() int64 { return e.now }
func (e *fakeEnv) SleepUntil(ctx context.Context, at int64) error {
	if at > e.now {
		e.now = at
	}
	if e.cancel != nil && e.cancelAt > 0 && e.now >= e.cancelAt {
		e.cancel()
	}
	return ctx.Err()
}
func (e *fakeEnv) Observe() Observation {
	st := !e.neverStable && e.now >= e.stableAt
	return obs(e.now, st, e.syncs)
}
func (e *fakeEnv) Resolve(sel Selector, g int) (Target, error) {
	if e.resolveErr != nil {
		return Target{}, e.resolveErr
	}
	return Target{Name: string(sel) + "-g"}, nil
}
func (e *fakeEnv) Signals(since, until int64, group int) []Signal {
	if e.signalsFn != nil {
		return e.signalsFn(since, until, group)
	}
	return e.signals
}
func (e *fakeEnv) WaitTrigger(ctx context.Context, tr Trigger) (int64, error) {
	at, ok := e.trigger[tr.Value]
	if !ok {
		return 0, errors.New("trigger never fired")
	}
	return at, nil
}

func sched(events ...Event) *Schedule {
	return &Schedule{Seed: 1, Tier: bench.Tier1Rig, DurationMs: 100000, Groups: 2, Events: events}
}

func ev(id int, at int64, n NemesisID, sel Selector, g int, heal int64) Event {
	return Event{ID: id, AtMs: at, Nemesis: n, Selector: sel, Group: g, HealAfterMs: heal}
}

func TestRunAppliesAndHealsInOrder(t *testing.T) {
	var log []string
	n1 := &fakeNem{log: &log, name: "N1"}
	n9 := &fakeNem{log: &log, name: "N9"}
	env := &fakeEnv{syncs: 1, signals: []Signal{SigLeaseLost}}
	s := sched(
		ev(1, 10000, N1, SelPrimaryOfGroup, 0, 5000),
		ev(2, 30000, N9, SelManagerLeader, 1, 4000),
	)
	rec, err := Run(context.Background(), s, map[NemesisID]Nemesis{N1: n1, N9: n9}, env, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"apply N1 primary_of_group-g", "heal N1 primary_of_group-g", "apply N9 manager_leader-g", "heal N9 manager_leader-g"}
	if !reflect.DeepEqual(log, want) {
		t.Errorf("log %v", log)
	}
	if rec.Applied != 2 || rec.Healed != 2 || rec.Budget.Beyond {
		t.Errorf("%+v", rec)
	}
	if rec.Entries[1].Kind != EntryHeal || rec.Entries[1].Mechanism != MechLease {
		t.Errorf("the heal entry must carry the observed mechanism: %+v", rec.Entries[1])
	}
}

func TestCompoundFaultsHealIndependently(t *testing.T) {
	var log []string
	n1 := &fakeNem{log: &log, name: "N1"}
	n4 := &fakeNem{log: &log, name: "N4"}
	env := &fakeEnv{syncs: 1}
	s := sched(
		ev(1, 10000, N4, SelServerOfGroupPrimary, 0, 20000),
		ev(2, 15000, N1, SelPrimaryOfGroup, 1, 2000),
	)
	rec, err := Run(context.Background(), s, map[NemesisID]Nemesis{N1: n1, N4: n4}, env, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"apply N4 server_of_group_primary-g", "apply N1 primary_of_group-g", "heal N1 primary_of_group-g", "heal N4 server_of_group_primary-g"}
	if !reflect.DeepEqual(log, want) {
		t.Errorf("log %v", log)
	}
	_ = rec
}

func TestInterruptionHealsEverythingApplied(t *testing.T) {
	var log []string
	n4 := &fakeNem{log: &log, name: "N4"}
	ctx, cancel := context.WithCancel(context.Background())
	env := &fakeEnv{syncs: 1, cancel: cancel, cancelAt: 12000}
	s := sched(
		ev(1, 10000, N4, SelServerOfGroupPrimary, 0, 50000),
		ev(2, 40000, N4, SelServerOfGroupPrimary, 1, 1000),
	)
	rec, err := Run(ctx, s, map[NemesisID]Nemesis{N4: n4}, env, DefaultOptions())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if !rec.Interrupted || rec.Applied != 1 || rec.Healed != 1 || len(n4.healed) != 1 {
		t.Errorf("a cancelled run must heal what it applied: %+v", rec)
	}
}

func TestFailedApplyIsHealedAtOnce(t *testing.T) {
	var log []string
	n := &fakeNem{log: &log, name: "N1", failApply: errors.New("boom")}
	env := &fakeEnv{syncs: 1}
	rec, err := Run(context.Background(), sched(ev(1, 1000, N1, SelPrimaryOfGroup, 0, 500)), map[NemesisID]Nemesis{N1: n}, env, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if rec.Applied != 0 || len(n.healed) != 1 || rec.Entries[0].Kind != EntryError {
		t.Errorf("%+v log %v", rec, log)
	}
}

func TestFailedHealIsRecorded(t *testing.T) {
	var log []string
	n := &fakeNem{log: &log, name: "N1", failHeal: errors.New("stuck")}
	env := &fakeEnv{syncs: 1}
	rec, _ := Run(context.Background(), sched(ev(1, 1000, N1, SelPrimaryOfGroup, 0, 500)), map[NemesisID]Nemesis{N1: n}, env, DefaultOptions())
	found := false
	for _, e := range rec.Entries {
		if e.Kind == EntryError && strings.Contains(e.Detail, "heal: stuck") {
			found = true
		}
	}
	if !found || rec.Healed != 0 {
		t.Errorf("a failed heal must be in the record: %+v", rec)
	}
}

func TestPacingWaitsForAStableCluster(t *testing.T) {
	var log []string
	n := &fakeNem{log: &log, name: "N1"}
	env := &fakeEnv{syncs: 1, stableAt: 25000}
	rec, err := Run(context.Background(), sched(ev(1, 10000, N1, SelPrimaryOfGroup, 0, 500)), map[NemesisID]Nemesis{N1: n}, env, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	var applyAt int64
	for _, e := range rec.Entries {
		if e.Kind == EntryApply {
			applyAt = e.AtMs
		}
	}
	if applyAt < 25000 {
		t.Errorf("applied at %d before the cluster was stable", applyAt)
	}
	if rec.Budget.Beyond {
		t.Errorf("the cluster became stable inside the timeout: the run stays within budget")
	}
}

func TestNoStableClusterMarksTheRunBeyondBudget(t *testing.T) {
	var log []string
	n := &fakeNem{log: &log, name: "N1"}
	env := &fakeEnv{syncs: 1, neverStable: true}
	rec, err := Run(context.Background(), sched(ev(1, 10000, N1, SelPrimaryOfGroup, 0, 500)), map[NemesisID]Nemesis{N1: n}, env, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Budget.Beyond || rec.Budget.Reason != "no_stable_cluster" || rec.Budget.AtEvent != 1 {
		t.Errorf("%+v", rec.Budget)
	}
	if rec.Applied != 1 {
		t.Errorf("the event is applied, in a run marked beyond budget")
	}
	if env.now < 10000+DefaultOptions().StableTimeoutMs {
		t.Errorf("the runner gave up after %d ms, before the timeout", env.now)
	}
}

func TestEventWithoutAStandbyMarksBeyondBudget(t *testing.T) {
	var log []string
	env := &fakeEnv{syncs: 0}
	rec, _ := Run(context.Background(), sched(ev(1, 1000, N1, SelPrimaryOfGroup, 0, 500)),
		map[NemesisID]Nemesis{N1: &fakeNem{log: &log, name: "N1"}}, env, DefaultOptions())
	if !rec.Budget.Beyond || rec.Budget.AtEvent != 1 {
		t.Errorf("%+v", rec.Budget)
	}
}

func TestUnresolvableTargetIsSkippedAndRecorded(t *testing.T) {
	var log []string
	env := &fakeEnv{syncs: 1, resolveErr: errors.New("no such standby")}
	rec, err := Run(context.Background(), sched(ev(1, 1000, N1, SelSyncStandbyOfGroup, 0, 500)),
		map[NemesisID]Nemesis{N1: &fakeNem{log: &log, name: "N1"}}, env, DefaultOptions())
	if err != nil || rec.Applied != 0 || rec.Entries[0].Kind != EntrySkip || len(log) != 0 {
		t.Errorf("%v %+v %v", err, rec, log)
	}
}

func TestAutoFailoverCountComesFromObservation(t *testing.T) {
	var log []string
	env := &fakeEnv{syncs: 1, signals: []Signal{SigAutoFailoverTask}}
	rec, _ := Run(context.Background(), sched(
		ev(1, 1000, N2, SelServerOfGroupPrimary, 0, 500),
		ev(2, 50000, N2, SelServerOfGroupPrimary, 1, 500)),
		map[NemesisID]Nemesis{N2: &fakeNem{log: &log, name: "N2"}}, env, DefaultOptions())
	if rec.AutoFailovers != 2 {
		t.Errorf("auto failovers %d", rec.AutoFailovers)
	}
}

func TestTriggeredEventFiresAtTheObservedTime(t *testing.T) {
	var log []string
	env := &fakeEnv{syncs: 1, trigger: map[string]int64{"switching": 33000}}
	e := ev(1, 0, N1, SelPrimaryOfGroup, 0, 500)
	e.Trigger = &Trigger{Kind: "bucket_move_phase", Value: "switching"}
	rec, err := Run(context.Background(), sched(e), map[NemesisID]Nemesis{N1: &fakeNem{log: &log, name: "N1"}}, env, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if rec.Entries[0].Kind != EntryApply || rec.Entries[0].AtMs != 33000 {
		t.Errorf("%+v", rec.Entries[0])
	}
}

func TestRunRefusals(t *testing.T) {
	var log []string
	env := &fakeEnv{syncs: 1}
	s := sched(ev(1, 1000, N1, SelPrimaryOfGroup, 0, 500))
	if _, err := Run(context.Background(), s, map[NemesisID]Nemesis{}, env, DefaultOptions()); err == nil {
		t.Errorf("a nemesis that is not registered")
	}
	nems := map[NemesisID]Nemesis{N1: &fakeNem{log: &log, name: "N1"}}
	if _, err := Run(context.Background(), s, nems, env, Options{StableTimeoutMs: 1000, PollMs: 600}); err == nil {
		t.Errorf("a monitor interval above 500 ms")
	}
	s0 := *s
	s0.Tier = bench.Tier0Rig
	s0.Events = []Event{ev(1, 1000, N3, SelServerOfGroupPrimary, 0, 500)}
	if _, err := Run(context.Background(), &s0, map[NemesisID]Nemesis{N3: &fakeNem{log: &log}}, env, DefaultOptions()); err == nil {
		t.Errorf("power off on a tier 0 schedule must be refused before anything runs")
	}
	if len(log) != 0 {
		t.Errorf("nothing may run: %v", log)
	}
}

// Overlapping faults in two groups: the automatic failover of group 1 must not
// be credited to the fault of group 0 that is still applied (design 12.3).
func TestSignalsAreFilteredByGroupAndWindow(t *testing.T) {
	var log []string
	var windows [][3]int64
	env := &fakeEnv{syncs: 1}
	env.signalsFn = func(since, until int64, group int) []Signal {
		windows = append(windows, [3]int64{since, until, int64(group)})
		if group == 1 {
			return []Signal{SigAutoFailoverTask}
		}
		return nil
	}
	rec, err := Run(context.Background(), sched(
		ev(1, 1000, N2, SelServerOfGroupPrimary, 0, 20000),
		ev(2, 5000, N2, SelServerOfGroupPrimary, 1, 500)),
		map[NemesisID]Nemesis{N2: &fakeNem{log: &log, name: "N2"}}, env, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if rec.AutoFailovers != 1 {
		t.Fatalf("auto failovers %d, want 1 (only group 1 had one)", rec.AutoFailovers)
	}
	for _, w := range windows {
		if w[2] == 0 && w[1] > 5000 {
			t.Errorf("the window of the first event reaches %d, past the apply of the next event at 5000", w[1])
		}
	}
}
