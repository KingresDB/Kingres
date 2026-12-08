// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type oneRun struct{ run *OutRun }

func (f oneRun) Open(context.Context, int64) (*OutRun, error) { return f.run, nil }

type recHooks struct {
	checks []StepID
	rules  []bool
	cuts   map[int]LSN
	failOn StepID
}

func (h *recHooks) Check(_ context.Context, s StepID, _ TaskInput) error {
	h.checks = append(h.checks, s)
	if s == h.failOn {
		return errors.New("refused")
	}
	return nil
}
func (h *recHooks) Rules(_ context.Context, _ TaskInput, apply bool) error {
	h.rules = append(h.rules, apply)
	return nil
}
func (h *recHooks) SaveCuts(_ context.Context, _ int64, c map[int]LSN) error { h.cuts = c; return nil }
func (h *recHooks) LoadCuts(context.Context, int64) (map[int]LSN, error)     { return h.cuts, nil }

func driverFor(r *OutRun) (*RunDriver, *recHooks, *time.Duration) {
	h := &recHooks{}
	slept := new(time.Duration)
	d := &RunDriver{Factory: oneRun{r}, Hooks: h, Poll: time.Second, Wait: 3 * time.Second,
		Sleep: func(_ context.Context, t time.Duration) error { *slept += t; return nil }}
	return d, h, slept
}

func doAll(t *testing.T, d *RunDriver, kind string, in TaskInput) error {
	t.Helper()
	for _, s := range StepsOf(kind) {
		if err := d.Do(context.Background(), s, in); err != nil {
			return err
		}
	}
	return nil
}

func TestThePrepareStepsDoWhatPrepareDoes(t *testing.T) {
	r, j, _, _, log := newRun()
	d, h, _ := driverFor(r)
	if err := doAll(t, d, KindOutPrepare, TaskInput{TransferID: 7}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(h.checks, []StepID{StepPrepareRecheck}) || !reflect.DeepEqual(h.rules, []bool{true}) {
		t.Errorf("checks %v rules %v", h.checks, h.rules)
	}
	if j.states[0] != StatePreparing || j.states[len(j.states)-1] != StateCopying {
		t.Errorf("states %v", j.states)
	}
	// every role comes before the first publication, and each slot after its own publication
	roles, pubs := index(*log, "CREATE ROLE"), index(*log, "CREATE PUBLICATION")
	slot := index(*log, "pg_create_logical_replication_slot")
	sub := index(*log, "CREATE SUBSCRIPTION")
	if !(roles >= 0 && roles < pubs && pubs < slot && slot < sub) {
		t.Errorf("order %d %d %d %d:\n%s", roles, pubs, slot, sub, strings.Join(*log, "\n"))
	}
}

func TestACutoverWaitsForTheLevelAndGivesUp(t *testing.T) {
	r, _, s, tg, _ := newRun()
	s.cuts = map[int]LSN{0: 100, 1: 200}
	d, h, slept := driverFor(r)
	ctx := context.Background()
	if err := d.Do(ctx, StepCutPoint, TaskInput{TransferID: 7}); err != nil || len(h.cuts) != 2 {
		t.Fatalf("%v %v", h.cuts, err)
	}
	for _, g := range []int{0, 1} {
		tg.states = append(tg.states, TableState{g, "public", "orders", 'r'})
	}
	tg.states = append(tg.states, TableState{1, "public", "countries", 'r'})
	s.confirm = []SlotState{{0, 100, true}, {1, 150, true}}
	err := d.Do(ctx, StepCutWaitSlots, TaskInput{TransferID: 7})
	if !errors.Is(err, ErrNotLevel) || !strings.Contains(err.Error(), "behind:group 1") {
		t.Fatalf("%v", err)
	}
	if *slept != 3*time.Second {
		t.Errorf("slept %v, want the whole wait of 3s", *slept)
	}
	s.confirm[1].Confirmed = 200
	if err := d.Do(ctx, StepCutWaitSlots, TaskInput{TransferID: 7}); err != nil {
		t.Errorf("level: %v", err)
	}
}

func TestACutoverThatGetsLevelWhileWaitingStops(t *testing.T) {
	r, _, s, tg, _ := newRun()
	s.cuts = map[int]LSN{0: 100, 1: 200}
	for _, g := range []int{0, 1} {
		tg.states = append(tg.states, TableState{g, "public", "orders", 'r'})
	}
	tg.states = append(tg.states, TableState{1, "public", "countries", 'r'})
	s.confirm = []SlotState{{0, 100, true}, {1, 150, true}}
	d, h, _ := driverFor(r)
	h.cuts = s.cuts
	sleeps := 0
	d.Sleep = func(context.Context, time.Duration) error {
		sleeps++
		if sleeps == 2 {
			s.confirm[1].Confirmed = 200
		}
		return nil
	}
	if err := d.Do(context.Background(), StepCutWaitSlots, TaskInput{TransferID: 7}); err != nil {
		t.Fatal(err)
	}
	if sleeps != 2 {
		t.Errorf("slept %d times", sleeps)
	}
}

func TestVerifyNamesTheTablesThatDiffer(t *testing.T) {
	r, _, s, tg, _ := newRun()
	s.counts = map[string]int64{"orders": 10, "countries": 3}
	tg.counts = map[string]int64{"orders": 9, "countries": 3}
	d, _, _ := driverFor(r)
	for _, step := range []StepID{StepCutVerify, StepFinishDigests} {
		err := d.Do(context.Background(), step, TaskInput{TransferID: 7})
		if !errors.Is(err, ErrVerificationFailed) || !strings.Contains(err.Error(), "public.orders") || strings.Contains(err.Error(), "countries") {
			t.Errorf("%s: %v", step, err)
		}
	}
	tg.counts["orders"] = 10
	if err := d.Do(context.Background(), StepCutVerify, TaskInput{TransferID: 7}); err != nil {
		t.Error(err)
	}
}

func TestTheFinishAndTheAbandonRemoveWhatTheyMade(t *testing.T) {
	r, j, _, tg, _ := preparedRun(t)
	tg.marker = "kingres-transfer:c-9f3.example:7:a1b2c3d4"
	d, h, _ := driverFor(r)
	if err := d.Do(context.Background(), StepFinishRules, TaskInput{TransferID: 7}); err != nil || !reflect.DeepEqual(h.rules, []bool{false}) {
		t.Fatalf("rules %v %v", h.rules, err)
	}
	if err := d.Do(context.Background(), StepFinishTeardown, TaskInput{TransferID: 7}); err != nil {
		t.Fatal(err)
	}
	if j.states[len(j.states)-1] != StateFinished {
		t.Errorf("states %v", j.states)
	}
	r2, j2, s2, _, _ := preparedRun(t)
	d2, _, _ := driverFor(r2)
	s2.failOn = "pg_drop_replication_slot"
	err := d2.Do(context.Background(), StepAbandonTeardown, TaskInput{TransferID: 7})
	if !errors.Is(err, ErrCleanupIncomplete) {
		t.Fatalf("a slot that cannot be dropped must be reported: %v", err)
	}
	if st := j2.states[len(j2.states)-1]; st != StateAbandoning {
		t.Errorf("the transfer must stay abandoning while a slot is left: %v", j2.states)
	}
}

func TestWithoutHooksTheStepsThatNeedThemRefuse(t *testing.T) {
	r, _, _, _, _ := newRun()
	d := &RunDriver{Factory: oneRun{r}}
	for _, s := range []StepID{StepPreflightRead, StepPrepareRules, StepCutPoint, StepCutWaitSlots, StepFailoverSlotsApply} {
		if err := d.Do(context.Background(), s, TaskInput{TransferID: 7}); !errors.Is(err, ErrNoHooks) {
			t.Errorf("%s: %v", s, err)
		}
	}
	if err := (&RunDriver{}).Do(context.Background(), StepPrepareRoles, TaskInput{TransferID: 7}); err == nil {
		t.Error("no factory, no work")
	}
}

func TestAHookThatRefusesFailsTheStep(t *testing.T) {
	r, _, _, _, _ := newRun()
	d, h, _ := driverFor(r)
	h.failOn = StepCutConfirm
	if err := d.Do(context.Background(), StepCutConfirm, TaskInput{TransferID: 7}); err == nil {
		t.Error("the refusal of the confirmation was lost")
	}
}

func TestRecoverAdoptsWhatExistsAndReportsWhatIsLost(t *testing.T) {
	r, j, s, _, log := newRun()
	// a crash between making the publication and marking it: the record says planned, the server has it
	pub, _ := PublicationName(7)
	j.objs = []Object{{Side: SideSource, Kind: KindPublication, Name: pub, Group: 0, State: ObjPlanned}}
	*log = append(*log, `src g0: CREATE PUBLICATION "`+pub+`" []`)
	rec := RunRecover(oneRun{r})
	again, err := rec(context.Background(), StepPrepareSource, TaskInput{TransferID: 7})
	if err != nil || again {
		t.Fatalf("%v %v", again, err)
	}
	if j.objs[0].State != ObjCreated {
		t.Errorf("the publication that exists was not adopted: %+v", j.objs[0])
	}
	// a slot that the record calls created and that is gone is an error, never made again
	slot, _ := SlotName(7, 0)
	j.objs = append(j.objs, Object{Side: SideSource, Kind: KindSlot, Name: slot, Group: 0, State: ObjCreated})
	_ = s
	if _, err := rec(context.Background(), StepPrepareSource, TaskInput{TransferID: 7}); !errors.Is(err, ErrObjectLost) {
		t.Errorf("a lost slot: %v", err)
	}
	// the other steps have nothing to recover
	if ok, err := rec(context.Background(), StepPrepareRoles, TaskInput{TransferID: 7}); ok || err != nil {
		t.Errorf("%v %v", ok, err)
	}
}

func TestTheJanitorSweepsWithoutChangingTheState(t *testing.T) {
	r, j, s, tg, _ := preparedRun(t)
	tg.marker = "kingres-transfer:c-9f3.example:7:a1b2c3d4"
	before := len(j.states)
	jan := RunJanitor{Factory: oneRun{r}, Finished: func(context.Context, int64) (bool, error) { return true, nil }}
	left, err := jan.Pass(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(j.states) != before {
		t.Errorf("the state of an ended transfer changed: %v", j.states[before:])
	}
	if left != 0 {
		t.Errorf("left %d: the tables of the target of a finished transfer are not counted", left)
	}
	// a slot that cannot be dropped is counted
	s.failOn = "pg_drop_replication_slot"
	if left, _ = jan.Pass(context.Background(), 7); left == 0 {
		t.Error("a slot that is left must be counted")
	}
}

func TestTheAbandonStepPassesTheUntrackedSlotsThatWereNamed(t *testing.T) {
	r, _, _, _, log := preparedRun(t)
	d, _, _ := driverFor(r)
	if err := d.Do(context.Background(), StepAbandonTeardown, TaskInput{TransferID: 7, DropUntrackedSlots: []string{"pg_99999_sync_1_2"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(*log, "\n"), "[pg_99999_sync_1_2]") {
		t.Error("the named slot was not dropped by the step")
	}
	r2, _, _, _, log2 := preparedRun(t)
	d2, _, _ := driverFor(r2)
	if err := d2.Do(context.Background(), StepAbandonTeardown, TaskInput{TransferID: 7}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(*log2, "\n"), "[pg_99999_sync_1_2]") {
		t.Error("an untracked slot was dropped without being named")
	}
}

// The secrets of a transfer go when its teardown left nothing behind, and only then (review L5b).
func TestOnEndedRunsAfterACompleteTeardownOnly(t *testing.T) {
	r, _, _, _, _ := preparedRun(t)
	d, _, _ := driverFor(r)
	var ended []int64
	d.OnEnded = func(_ context.Context, id int64) error { ended = append(ended, id); return nil }
	if err := d.Do(context.Background(), StepAbandonTeardown, TaskInput{TransferID: 7}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ended, []int64{7}) {
		t.Fatalf("ended %v", ended)
	}
	r2, _, s2, _, _ := preparedRun(t)
	d2, _, _ := driverFor(r2)
	ended = nil
	d2.OnEnded = func(_ context.Context, id int64) error { ended = append(ended, id); return nil }
	s2.failOn = "pg_drop_replication_slot"
	if err := d2.Do(context.Background(), StepAbandonTeardown, TaskInput{TransferID: 7}); !errors.Is(err, ErrCleanupIncomplete) {
		t.Fatal(err)
	}
	if len(ended) != 0 {
		t.Errorf("the secrets were removed while a slot is left: %v", ended)
	}
}

type closingTarget struct {
	Target
	closed *int
}

func (c closingTarget) Close(context.Context) { *c.closed++ }

type optionalFactory struct {
	run  *OutRun
	seen []bool
}

func (f *optionalFactory) Open(ctx context.Context, _ int64) (*OutRun, error) {
	f.seen = append(f.seen, TargetOptional(ctx))
	return f.run, nil
}

// The session of the target is closed after every step, every recovery and every janitor pass, and a removal is opened with the target optional (reviews N2, N6).
func TestEveryStepAndPassClosesTheTargetAndARemovalOpensItOptional(t *testing.T) {
	r, _, _, _, _ := preparedRun(t)
	n := 0
	r.Target = closingTarget{Target: r.Target, closed: &n}
	f := &optionalFactory{run: r}
	d := &RunDriver{Factory: f, Hooks: &recHooks{}, Poll: time.Second, Wait: 3 * time.Second, Sleep: func(context.Context, time.Duration) error { return nil }}
	ctx := context.Background()
	if err := d.Do(ctx, StepCutVerify, TaskInput{TransferID: 7}); err != nil && !errors.Is(err, ErrVerificationFailed) {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("a step left the target open: closed %d", n)
	}
	_ = d.Do(ctx, StepAbandonTeardown, TaskInput{TransferID: 7})
	if n != 2 {
		t.Errorf("the teardown left the target open: closed %d", n)
	}
	if _, err := (RunJanitor{Factory: f}).Pass(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("the janitor left the target open: closed %d", n)
	}
	want := []bool{false, true, true}
	for i, w := range want {
		if i >= len(f.seen) || f.seen[i] != w {
			t.Errorf("optional flags %v want %v", f.seen, want)
			break
		}
	}
}

// A prepare step that fails for a reason that is not a secret ends the transfer through the hook, so that nothing stays preparing with slots on the groups (review N1).
func TestAFailedPrepareStepTellsTheHook(t *testing.T) {
	r, _, _, tg, _ := newRun()
	tg.failOn = "CREATE TABLE"
	d, _, _ := driverFor(r)
	var got []StepID
	d.OnPrepareFailed = func(_ context.Context, id int64, st StepID, err error) { got = append(got, st) }
	ctx := context.Background()
	for _, s := range []StepID{StepPrepareRoles, StepPrepareSource, StepPreparePush} {
		if err := d.Do(ctx, s, TaskInput{TransferID: 7}); err != nil {
			break
		}
	}
	if len(got) != 1 || got[0] != StepPreparePush {
		t.Errorf("hook calls %v", got)
	}
	got = nil
	_ = d.Do(ctx, StepCutVerify, TaskInput{TransferID: 7})
	if len(got) != 0 {
		t.Errorf("the hook is for the prepare only: %v", got)
	}
}

func TestTheRecoveryClosesTheTarget(t *testing.T) {
	r, j, _, _, log := newRun()
	pub, _ := PublicationName(7)
	j.objs = []Object{{Side: SideSource, Kind: KindPublication, Name: pub, Group: 0, State: ObjPlanned}}
	*log = append(*log, `src g0: CREATE PUBLICATION "`+pub+`" []`)
	n := 0
	r.Target = closingTarget{Target: r.Target, closed: &n}
	if _, err := RunRecover(oneRun{r})(context.Background(), StepPrepareSource, TaskInput{TransferID: 7}); err != nil || n != 1 {
		t.Errorf("%v closed %d", err, n)
	}
}

// A hook that returns because the context ended never lets the real step run half-cancelled.
func TestAStepHookThatReturnsOnACancelledContextStopsTheStep(t *testing.T) {
	r, _, s, _, log := newRun()
	_ = s
	d, _, _ := driverFor(r)
	StepHook = func(ctx context.Context, _ StepID) { <-ctx.Done() }
	t.Cleanup(func() { StepHook = nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	*log = (*log)[:0]
	if err := d.Do(ctx, StepPrepareRoles, TaskInput{TransferID: 7}); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if len(*log) != 0 {
		t.Errorf("the step ran: %v", *log)
	}
}
