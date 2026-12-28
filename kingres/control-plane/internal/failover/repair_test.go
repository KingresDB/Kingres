// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

type repairFake struct {
	proven     []GroupEpoch
	order      []string
	prim       map[int32]string
	states     map[int32]State
	stateErr   map[int32]error
	busy       []bool  // the answers of Busy in order (the last repeats): a task that has all groups
	busyOf     []int32 // the groups of an unfinished task
	busyN      int
	resumeErr  error
	resumed    []int32
	terms      []int64
	unquiesced []int32
	servers    []string
	others     map[string]State // the state of a server that is not a primary
	unpromoted [][]string
	epochs     map[int32]GroupEpoch
	retakes    []RetakeRequest
	retakeErr  error
}

func (f *repairFake) Servers(context.Context) ([]string, error) { return f.servers, nil }

func (f *repairFake) Primaries(context.Context) (map[int32]string, error) { return f.prim, nil }
func (f *repairFake) State(_ context.Context, server string, g int32) (State, error) {
	if st, ok := f.others[server]; ok {
		f.order = append(f.order, "asked "+server)
		return st, nil
	}
	if err := f.stateErr[g]; err != nil {
		return State{}, err
	}
	return f.states[g], nil
}
func (f *repairFake) Epochs(context.Context) (map[int32]GroupEpoch, error) { return f.epochs, nil }
func (f *repairFake) LastFailover(context.Context, int32) int64            { return 11 }
func (f *repairFake) Retake(_ context.Context, _ string, r RetakeRequest) error {
	f.retakes = append(f.retakes, r)
	return f.retakeErr
}
func (f *repairFake) Term(context.Context) (int64, error) { return 7, nil }
func (f *repairFake) TopEpoch(context.Context, int32) (int64, string, error) {
	f.order = append(f.order, "top-epoch")
	return 7, "top-owner", nil
}

func (f *repairFake) Resume(_ context.Context, _ string, g int32, term int64, proven GroupEpoch, unpromoted []string) error {
	f.proven = append(f.proven, proven)
	f.unpromoted = append(f.unpromoted, unpromoted)
	f.terms = append(f.terms, term)
	f.resumed = append(f.resumed, g)
	return f.resumeErr
}
func (f *repairFake) Unquiesce(_ context.Context, _ string, g int32, term int64) error {
	f.terms = append(f.terms, term)
	f.unquiesced = append(f.unquiesced, g)
	return nil
}
func (f *repairFake) Busy(context.Context) (BusyGroups, error) {
	if len(f.busyOf) != 0 {
		var b BusyGroups
		in, _ := json.Marshal(Input{Mode: ModeHard, Groups: f.busyOf})
		b.add(KindFailover, in)
		return b, nil
	}
	if len(f.busy) == 0 {
		return BusyGroups{}, nil
	}
	n := f.busyN
	f.busyN++
	if n >= len(f.busy) {
		n = len(f.busy) - 1
	}
	return BusyGroups{All: f.busy[n]}, nil
}
func (f *repairFake) Log(string, ...any) {}

func newRepair(f *repairFake) (*Repair, *time.Time) {
	now := time.Unix(1_000_000, 0)
	return &Repair{P: f, Grace: time.Minute, Now: func() time.Time { return now }}, &now
}

// F4-02. A group whose primary stays held (the hold rules, or the marker of a hand-over) while no failover task exists is resumed, after a
// grace period in which a task that is about to begin can show itself.
func TestRepairResumesAGroupThatStaysHeld(t *testing.T) {
	f := &repairFake{prim: map[int32]string{1: "s1"}, states: map[int32]State{1: {Quiesced: true}}}
	r, now := newRepair(f)
	ctx := context.Background()
	if done, _ := r.Step(ctx); len(done) != 0 || len(f.resumed) != 0 {
		t.Fatal("repaired at the first sight")
	}
	*now = now.Add(30 * time.Second)
	if done, _ := r.Step(ctx); len(done) != 0 {
		t.Fatal("repaired inside the grace period")
	}
	*now = now.Add(31 * time.Second)
	done, err := r.Step(ctx)
	for _, x := range f.terms {
		if x != 7 {
			t.Errorf("an undo call carried the term %d, the catalog's is 7", x)
		}
	}
	if err != nil || len(done) != 1 || done[0] != 1 || len(f.resumed) != 1 || len(f.unquiesced) != 1 {
		t.Fatalf("%v %v resumed %v unquiesced %v", done, err, f.resumed, f.unquiesced)
	}
}

// A marker of a hand-over (the primary was given up and stopped) is a hold as well.
func TestRepairResumesAPrimaryThatWasGivenUp(t *testing.T) {
	f := &repairFake{prim: map[int32]string{2: "s2"}, states: map[int32]State{2: {Relinquished: true}}}
	r, now := newRepair(f)
	_, _ = r.Step(context.Background())
	*now = now.Add(2 * time.Minute)
	if done, _ := r.Step(context.Background()); len(done) != 1 || len(f.resumed) != 1 {
		t.Fatalf("%v", done)
	}
}

// While a task is unfinished nothing is repaired, and what was seen before is forgotten: a task owns its holds.
func TestRepairWaitsForTheTask(t *testing.T) {
	f := &repairFake{prim: map[int32]string{1: "s1"}, states: map[int32]State{1: {Quiesced: true}}, busy: []bool{false, true, false}}
	r, now := newRepair(f)
	ctx := context.Background()
	_, _ = r.Step(ctx)
	*now = now.Add(2 * time.Minute)
	_, _ = r.Step(ctx) // busy: forgets
	*now = now.Add(2 * time.Minute)
	if done, _ := r.Step(ctx); len(done) != 0 || len(f.resumed) != 0 {
		t.Fatal("repaired right after a task ended, with no time to see the hold again")
	}
}

// A task that begins between the look and the repair owns the hold.
func TestRepairLooksAtTheTasksAgainBeforeItActs(t *testing.T) {
	f := &repairFake{prim: map[int32]string{1: "s1"}, states: map[int32]State{1: {Quiesced: true}}, busy: []bool{false, false, true}}
	r, now := newRepair(f)
	ctx := context.Background()
	_, _ = r.Step(ctx)
	*now = now.Add(2 * time.Minute)
	if done, _ := r.Step(ctx); len(done) != 0 || len(f.resumed) != 0 {
		t.Fatalf("a task that began meanwhile was ignored: %v", done)
	}
}

// A server that does not answer, and a repair that fails, are tried again; a group that is not held is never touched.
func TestRepairTriesAgain(t *testing.T) {
	f := &repairFake{prim: map[int32]string{1: "s1", 2: "s2"}, states: map[int32]State{1: {Quiesced: true}, 2: {}},
		stateErr: map[int32]error{}, resumeErr: errors.New("down")}
	r, now := newRepair(f)
	ctx := context.Background()
	_, _ = r.Step(ctx)
	*now = now.Add(2 * time.Minute)
	if done, _ := r.Step(ctx); len(done) != 0 || len(f.resumed) != 1 || f.resumed[0] != 1 {
		t.Fatalf("%v %v", done, f.resumed)
	}
	f.resumeErr = nil
	if done, _ := r.Step(ctx); len(done) != 1 || len(f.resumed) != 2 {
		t.Fatalf("not repeated: %v %v", done, f.resumed)
	}
	f.stateErr[1] = ErrUnreachable
	f.states[1] = State{Quiesced: true}
	n := len(f.resumed)
	_, _ = r.Step(ctx)
	if len(f.resumed) != n {
		t.Fatal("a server that does not answer was repaired")
	}
}

// A primary that is held back by the epochs is given back the group only through a server that is seen to be a standby still (ADR 0091).
func TestRepairEpochHeld(t *testing.T) {
	standby := func(rec bool) State {
		return State{Group: 1, Instances: []StateInstance{{Group: 1, Running: true, InRecovery: &rec}}}
	}
	for _, c := range []struct {
		name  string
		other State
		want  []string
	}{
		{"the candidate is a standby still", standby(true), []string{"s2"}},
		{"the candidate was promoted", standby(false), nil},
		{"the candidate shows nothing", State{Group: 1}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &repairFake{prim: map[int32]string{1: "s1"}, states: map[int32]State{1: {Group: 1, EpochHeld: true}},
				servers: []string{"s1", "s2"}, others: map[string]State{"s2": c.other}}
			r, now := newRepair(f)
			ctx := context.Background()
			_, _ = r.Step(ctx)
			*now = now.Add(2 * time.Minute)
			_, _ = r.Step(ctx)
			if c.want == nil {
				if len(f.resumed) != 0 {
					t.Fatalf("resumed with no proof: %v", f.unpromoted)
				}
				return
			}
			if len(f.unpromoted) != 1 || !slices.Equal(f.unpromoted[0], c.want) {
				t.Fatalf("unpromoted %v, want %v", f.unpromoted, c.want)
			}
		})
	}
}

// An epoch recorded for another server than the catalog primary: after the grace, and with no task unfinished, the primary's server is told
// the epoch and the last task, although it takes no state call (it is held back). Nothing is resumed by it.
func TestRepairAsksAHeldPrimaryToRetake(t *testing.T) {
	ctx := context.Background()
	f := &repairFake{prim: map[int32]string{2: "a"}, stateErr: map[int32]error{2: &CallError{Status: 409, Code: "fenced"}},
		epochs: map[int32]GroupEpoch{2: {Epoch: 5, Owner: "b"}}}
	r, now := newRepair(f)
	step := func() {
		t.Helper()
		if _, err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	step()
	*now = now.Add(59 * time.Second)
	step()
	if len(f.retakes) != 0 {
		t.Fatal("before the grace")
	}
	*now = now.Add(2 * time.Second)
	f.busy = []bool{true}
	step()
	if len(f.retakes) != 0 {
		t.Fatal("with an unfinished task")
	}
	f.busy, f.busyN = nil, 0
	step()
	*now = now.Add(2 * time.Minute)
	step()
	want := RetakeRequest{Group: 2, Task: 11, Epoch: 5, ExpectedTerm: 7}
	if len(f.retakes) == 0 || f.retakes[0] != want || len(f.resumed) != 0 {
		t.Fatalf("retake %+v, resumed %v", f.retakes, f.resumed)
	}
	// the primary owns the record and tells its state: nothing is asked (one that refuses it may have a mark to end, a test below)
	f.retakes, f.stateErr, f.epochs = nil, nil, map[int32]GroupEpoch{2: {Epoch: 6, Owner: "a"}}
	step()
	*now = now.Add(2 * time.Minute)
	step()
	if len(f.retakes) != 0 {
		t.Fatalf("asked for its own epoch: %+v", f.retakes)
	}
}

// The retake looks at the tasks again just before it asks, and a task seen meanwhile starts the grace again.
func TestRepairRetakeAndTheTasks(t *testing.T) {
	ctx := context.Background()
	f := &repairFake{prim: map[int32]string{2: "a"}, stateErr: map[int32]error{2: &CallError{Status: 409, Code: "fenced"}},
		epochs: map[int32]GroupEpoch{2: {Epoch: 5, Owner: "b"}}}
	r, now := newRepair(f)
	_, _ = r.Step(ctx)
	*now = now.Add(2 * time.Minute)
	f.busy, f.busyN = []bool{false, true}, 0 // a task begins between the look and the question
	_, _ = r.Step(ctx)
	if len(f.retakes) != 0 {
		t.Fatalf("asked beside a task: %+v", f.retakes)
	}
	f.busy, f.busyN = []bool{true}, 0
	_, _ = r.Step(ctx)
	f.busy, f.busyN = nil, 0
	_, _ = r.Step(ctx)
	if len(f.retakes) != 0 {
		t.Fatalf("no grace after a task: %+v", f.retakes)
	}
	*now = now.Add(2 * time.Minute)
	_, _ = r.Step(ctx)
	if len(f.retakes) != 1 {
		t.Fatalf("after the grace: %+v", f.retakes)
	}
}

// A directory whose role file says primary is no standby, although it is in recovery: a pg_promote may still be pending in it.
func TestShowsStandby(t *testing.T) {
	yes := true
	st := State{Group: 1, Instances: []StateInstance{{Group: 1, Running: true, InRecovery: &yes, Role: "standby"}}}
	if !st.ShowsStandby() {
		t.Fatal("a standby")
	}
	st.Instances[0].Role = "primary"
	if st.ShowsStandby() {
		t.Fatal("the role file says primary")
	}
}

// The repair reads the epoch before it asks the other servers what they did with the group, and the resume carries it.
func TestRepairReadsTheEpochBeforeItAsks(t *testing.T) {
	yes := true
	f := &repairFake{prim: map[int32]string{1: "s1"}, states: map[int32]State{1: {EpochHeld: true}}, servers: []string{"s1", "s2"},
		others: map[string]State{"s2": {Group: 1, Instances: []StateInstance{{Group: 1, Role: "standby", Running: true, InRecovery: &yes}}}}}
	r, now := newRepair(f)
	if !f.others["s2"].ShowsStandby() {
		t.Fatal("the fake shows no standby")
	}
	ctx := context.Background()
	_, _ = r.Step(ctx)
	*now = now.Add(2 * time.Minute)
	if _, err := r.Step(ctx); err != nil || len(f.proven) != 1 {
		t.Fatalf("%v %+v", err, f.proven)
	}
	if f.proven[0] != (GroupEpoch{Epoch: 7, Owner: "top-owner"}) {
		t.Fatalf("the resume names %+v", f.proven[0])
	}
	if i := slices.Index(f.order, "top-epoch"); i < 0 || slices.Index(f.order, "asked s2") < i {
		t.Fatalf("order %v", f.order)
	}
}

// A group whose epoch is still its primary's own is asked for only when that server refuses to tell its state, after the grace and with no task.
func TestRepairAsksAPrimaryThatRefusesItsStateToEndAHandOver(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		err  error
		busy bool
		want int
	}{
		"refused":         {err: &CallError{Status: 409, Code: "fenced"}, want: 1},
		"refused, a task": {err: &CallError{Status: 409, Code: "fenced"}, busy: true},
		"unreachable":     {err: ErrUnreachable},
		"answers":         {},
	} {
		t.Run(name, func(t *testing.T) {
			f := &repairFake{prim: map[int32]string{1: "s1"}, epochs: map[int32]GroupEpoch{1: {Epoch: 1, Owner: "s1"}}, stateErr: map[int32]error{1: c.err}}
			if c.busy {
				f.busy = []bool{true}
			}
			now := time.Unix(1000, 0)
			r := &Repair{P: f, Now: func() time.Time { return now }}
			for range 3 {
				if _, err := r.Step(ctx); err != nil {
					t.Fatal(err)
				}
				if len(f.retakes) != 0 && now.Sub(time.Unix(1000, 0)) < time.Minute {
					t.Fatal("asked before the grace")
				}
				now = now.Add(40 * time.Second)
			}
			if len(f.retakes) != c.want || c.want > 0 && (f.retakes[0].Epoch != 1 || f.retakes[0].Group != 1) {
				t.Fatalf("asked %v", f.retakes)
			}
		})
	}
}

// An unfinished failover keeps the repair from its own groups only: a paused one of another group does not keep this one down.
func TestRepairLeavesOnlyTheGroupsOfATaskAlone(t *testing.T) {
	ctx := context.Background()
	refused := &CallError{Status: 409, Code: "fenced"}
	run := func(busy []int32) (retaken, resumed []int32) {
		f := &repairFake{prim: map[int32]string{1: "a", 2: "c", 3: "b"}, busyOf: busy,
			epochs:   map[int32]GroupEpoch{1: {Epoch: 1, Owner: "a"}, 2: {Epoch: 1, Owner: "c"}},
			states:   map[int32]State{3: {Relinquished: true}},
			stateErr: map[int32]error{1: refused, 2: refused}}
		r, now := newRepair(f)
		for range 2 {
			if _, err := r.Step(ctx); err != nil {
				t.Fatal(err)
			}
			*now = now.Add(2 * time.Minute)
		}
		for _, x := range f.retakes {
			retaken = append(retaken, x.Group)
		}
		slices.Sort(retaken)
		return retaken, f.resumed
	}
	for _, c := range []struct{ busy, retaken, resumed []int32 }{
		{nil, []int32{1, 2}, []int32{3}},
		{[]int32{2}, []int32{1}, []int32{3}},
		{[]int32{1, 3}, []int32{2}, nil},
		{[]int32{2, 0}, nil, nil},
	} {
		if a, b := run(c.busy); !slices.Equal(a, c.retaken) || !slices.Equal(b, c.resumed) {
			t.Errorf("a task of %v: retaken %v, resumed %v", c.busy, a, b)
		}
	}
}

// The grace starts again when a task had the group meanwhile.
func TestRepairCountsTheGraceFromTheEndOfATask(t *testing.T) {
	f := &repairFake{prim: map[int32]string{1: "a"}, epochs: map[int32]GroupEpoch{1: {Epoch: 1, Owner: "a"}},
		stateErr: map[int32]error{1: &CallError{Status: 409, Code: "fenced"}}}
	r, now := newRepair(f)
	for i, busy := range [][]int32{nil, {1}, nil, nil} {
		f.busyOf = busy
		if _, err := r.Step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if want := i == 3; (len(f.retakes) != 0) != want {
			t.Fatalf("look %d: asked %v", i, f.retakes)
		}
		*now = now.Add(2 * time.Minute)
	}
}

func TestBusyGroupsOfATask(t *testing.T) {
	for name, c := range map[string]struct {
		kind, input string
		all, one    bool
	}{
		"its groups":       {KindFailover, `{"mode":"hard","groups":[2]}`, false, true},
		"another group":    {KindFailover, `{"mode":"hard","groups":[3]}`, false, false},
		"the map group":    {KindFailover, `{"mode":"hard","groups":[3,0]}`, true, true},
		"no groups":        {KindFailover, `{"mode":"hard"}`, true, true},
		"unreadable input": {KindFailover, `{`, true, true},
		"a restore":        {KindRestore, `{"mode":"restore","groups":[3]}`, true, true},
	} {
		var b BusyGroups
		b.add(c.kind, []byte(c.input))
		if b.All != c.all || b.Has(2) != c.one {
			t.Errorf("%s: %+v", name, b)
		}
	}
}
