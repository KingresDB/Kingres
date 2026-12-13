// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// fakeTasks is a task table for the tests of the gate: every task not set is a pending server.add.
type fakeTasks struct {
	mu sync.Mutex
	t  map[int64]task.Task
}

func newFakeTasks() *fakeTasks { return &fakeTasks{t: map[int64]task.Task{}} }

func (f *fakeTasks) set(id int64, kind string, state task.State) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t[id] = task.Task{ID: id, Kind: kind, State: state, UpdatedAt: time.Now()}
}

func (f *fakeTasks) get(_ context.Context, id int64) (task.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.t[id]; ok {
		return t, nil
	}
	return task.Task{ID: id, Kind: KindAdd, State: task.Running, UpdatedAt: time.Now()}, nil
}

func (m *Manager) gateHolder() int64 {
	m.addGate.mu.Lock()
	defer m.addGate.mu.Unlock()
	return m.addGate.holder
}

// eventually polls until cond holds or the deadline passes.
func eventually(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for !cond() {
		if time.Now().After(end) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// never fails when cond holds at any moment during d.
func never(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if cond() {
			t.Fatal(what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Two server.add tasks that run at the same time must not overlap from the preparation to the record (found in 0.4.0: both created their instance from a peer list that held
// the other new server in neither, and each node ended up trusting itself and one peer).
func TestServerAddTasksTakeTurns(t *testing.T) {
	m := &Manager{}
	var mu sync.Mutex
	working := 0
	maxWorking := 0
	m.addGate.get = newFakeTasks().get
	step := func(ctx context.Context, env *task.Env) error {
		mu.Lock()
		working++
		maxWorking = max(maxWorking, working)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		working--
		mu.Unlock()
		return nil
	}
	// A task holds its turn from its first step up to the record: between the steps the other one must not start.
	run := func(id int64, wg *sync.WaitGroup) {
		defer wg.Done()
		env := &task.Env{Task: task.Task{ID: id}}
		steps := []func(context.Context, *task.Env) error{m.inAddTurn(step), m.inAddTurn(step), m.inAddTurn(step, true)}
		for _, s := range steps {
			if err := s(context.Background(), env); err != nil {
				t.Error(err)
			}
			time.Sleep(10 * time.Millisecond) // between two steps
		}
	}
	var wg sync.WaitGroup
	wg.Add(3)
	for id := int64(1); id <= 3; id++ {
		go run(id, &wg)
	}
	wg.Wait()
	mu.Lock()
	mw := maxWorking
	mu.Unlock()
	if mw != 1 {
		t.Fatalf("%d adds worked at once", mw)
	}
	if h := m.gateHolder(); h != 0 {
		t.Fatalf("task %d still holds the turn after the record", h)
	}
}

// A task that holds the turn and ends (canceled, or failed and cleaned up) does not keep the others waiting.
func TestServerAddTurnOfAnEndedTaskIsTaken(t *testing.T) {
	m := &Manager{}
	ft := newFakeTasks()
	m.addGate.get = ft.get
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.takeAddTurn(ctx, 1); err != nil {
		t.Fatal(err)
	}
	ft.set(1, KindAdd, task.Done)
	if err := m.takeAddTurn(ctx, 2); err != nil {
		t.Fatalf("the second add did not get the turn of the ended first one: %v", err)
	}
	// A task that is alive keeps it until the context of the waiting one ends.
	short, c2 := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer c2()
	if err := m.takeAddTurn(short, 3); err == nil {
		t.Fatal("a second add took the turn of a task that still works")
	}
	m.releaseAddTurn(2)
	if err := m.takeAddTurn(ctx, 3); err != nil {
		t.Fatal(err)
	}
}

// A paused add keeps its turn: it is past its preparation and goes on when it is resumed.
func TestServerAddTurnIsKeptByAPausedTask(t *testing.T) {
	m := &Manager{}
	ft := newFakeTasks()
	m.addGate.get = ft.get
	if err := m.takeAddTurn(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	ft.set(1, KindAdd, task.Paused)
	short, c := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer c()
	if err := m.takeAddTurn(short, 2); err == nil {
		t.Fatal("a second add took the turn of a paused add")
	}
}

// The engine records an add as failed before its cleanup runs, and the cleanup rewrites the trust list of every server from the active servers: a waiting add must not take the turn
// until the cleanup has returned (review F1).
func TestServerAddWaitingAddCannotTakeTheTurnBeforeTheCleanupEnded(t *testing.T) {
	m := &Manager{}
	ft := newFakeTasks()
	m.addGate.get = ft.get
	ctx := context.Background()
	if err := m.takeAddTurn(ctx, 1); err != nil { // add A holds the turn
		t.Fatal(err)
	}
	ft.set(1, KindAdd, task.Failed) // recorded as failed; its OnFail has not run yet
	got := make(chan struct{})
	go func() {
		if err := m.takeAddTurn(ctx, 2); err == nil {
			close(got)
		}
	}()
	select {
	case <-got:
		t.Fatal("a waiting add took the turn of a failed add whose cleanup had not ended")
	case <-time.After(700 * time.Millisecond):
	}
	// The cleanup takes the turn itself (it is the holder) and gives it back when it returns.
	if err := m.takeAddTurn(ctx, 1); err != nil {
		t.Fatal(err)
	}
	never(t, 300*time.Millisecond, "the waiting add took the turn while the cleanup held it", func() bool {
		select {
		case <-got:
			return true
		default:
			return false
		}
	})
	m.releaseAddTurn(1)
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("the waiting add did not get the turn after the cleanup returned")
	}
}

// A failed add whose cleanup never gives the turn back does not block the others for ever.
func TestServerAddFailedHolderExpires(t *testing.T) {
	m := &Manager{}
	ft := newFakeTasks()
	m.addGate.get = ft.get
	if err := m.takeAddTurn(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	ft.mu.Lock()
	ft.t[1] = task.Task{ID: 1, Kind: KindAdd, State: task.Failed, UpdatedAt: time.Now().Add(-2 * addCleanupGrace)}
	ft.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.takeAddTurn(ctx, 2); err != nil {
		t.Fatalf("an old failed add keeps the turn: %v", err)
	}
}

// The trust step of a server.remove rewrites the rule list of every server from the active servers: while an add is between its preparation and its record it must wait, or it would
// drop the server that is being added, and it gives the turn back at once when it has run.
func TestRemoveTrustStepWaitsForAnAddInProgress(t *testing.T) {
	m := &Manager{}
	m.addGate.get = newFakeTasks().get
	ctx := context.Background()
	if err := m.takeAddTurn(ctx, 1); err != nil { // an add is between Prepare and Record
		t.Fatal(err)
	}
	ran := make(chan struct{})
	step := m.inAddTurn(func(context.Context, *task.Env) error { close(ran); return nil }, true)
	go func() { _ = step(ctx, &task.Env{Task: task.Task{ID: 2}}) }()
	select {
	case <-ran:
		t.Fatal("the trust step of a remove ran while an add was in progress")
	case <-time.After(700 * time.Millisecond):
	}
	m.releaseAddTurn(1)
	select {
	case <-ran:
	case <-time.After(3 * time.Second):
		t.Fatal("the trust step of a remove did not run after the add finished")
	}
	eventually(t, 2*time.Second, "the remove gives the turn back", func() bool { return m.gateHolder() == 0 })
}

// Every caller of the trust step of a removal gets the turn: server.remove and server.leave both run stepRemoveTrust as their step (review F2).
func TestRemoveTrustStepTakesTheTurnForEveryCaller(t *testing.T) {
	m := &Manager{}
	m.addGate.get = newFakeTasks().get
	ran := make(chan struct{})
	m.removeTrustNow = func(context.Context, *task.Env) error {
		if h := m.gateHolder(); h != 2 {
			t.Errorf("the body ran while task %d held the turn", h)
		}
		close(ran)
		return nil
	}
	ctx := context.Background()
	if err := m.takeAddTurn(ctx, 1); err != nil { // an add is between Prepare and Record
		t.Fatal(err)
	}
	go func() { _ = m.stepRemoveTrust(ctx, &task.Env{Task: task.Task{ID: 2, Kind: KindLeave}}) }()
	never(t, 600*time.Millisecond, "the trust step of a leave ran while an add was in progress", func() bool {
		select {
		case <-ran:
			return true
		default:
			return false
		}
	})
	m.releaseAddTurn(1)
	eventually(t, 3*time.Second, "the leave trust step runs after the add", func() bool {
		select {
		case <-ran:
			return true
		default:
			return false
		}
	})
	eventually(t, 2*time.Second, "the turn is given back", func() bool { return m.gateHolder() == 0 })
}

// storeTask is an add task as the store has it, with n steps over.
func storeTask(id int64, state task.State, n int) task.Task {
	steps := make([]task.StepState, 7)
	for i := range steps {
		steps[i] = task.StepState{State: task.StepPending}
		if i < n {
			steps[i].State = task.StepDone
		}
	}
	return task.Task{ID: id, Kind: KindAdd, State: state, Steps: steps, UpdatedAt: time.Now(), SubjectType: "server", SubjectID: fmt.Sprintf("srv-%d", id)}
}

// storeGate makes a gate whose tasks are the ones of a fake store.
func storeGate(ts ...task.Task) (*Manager, *sync.Mutex, *[]task.Task) {
	m := &Manager{}
	var mu sync.Mutex
	store := ts
	m.addGate.get = func(_ context.Context, id int64) (task.Task, error) {
		mu.Lock()
		defer mu.Unlock()
		for _, t := range store {
			if t.ID == id {
				return t, nil
			}
		}
		return task.Task{}, task.ErrNotFound
	}
	m.addGate.list = func(context.Context) ([]task.Task, error) {
		mu.Lock()
		defer mu.Unlock()
		return append([]task.Task(nil), store...), nil
	}
	return m, &mu, &store
}

// After a restart or a change of the leader the gate in memory is empty; an add that is past its preparation (its instance was created from an older peer list) still has its turn, and
// another add must wait for it, whatever its state is: pending (claimed again), running or paused (review F5).
func TestServerAddGateIsRebuiltFromTheStore(t *testing.T) {
	for _, st := range []task.State{task.Pending, task.Running, task.Paused} {
		t.Run(string(st), func(t *testing.T) {
			m, _, _ := storeGate(storeTask(7, st, 3), storeTask(8, task.Pending, 1))
			short, c := context.WithTimeout(context.Background(), 600*time.Millisecond)
			defer c()
			if err := m.takeAddTurn(short, 8); err == nil {
				t.Fatal("an add that had not prepared took the turn of an add that is past its preparation")
			}
			// The one that is past its preparation goes on at once.
			if err := m.takeAddTurn(context.Background(), 7); err != nil {
				t.Fatal(err)
			}
			if h := m.gateHolder(); h != 7 {
				t.Fatalf("holder %d, want 7", h)
			}
		})
	}
}

// Two adds that are past their preparation (tasks of the old overlapping behaviour) do not wait for each other for ever: the lower id goes first.
func TestServerAddGateTwoPastPreparationDoNotDeadlock(t *testing.T) {
	m, _, _ := storeGate(storeTask(7, task.Running, 3), storeTask(9, task.Running, 2))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := m.takeAddTurn(ctx, 7); err != nil {
		t.Fatalf("the lower one did not go on: %v", err)
	}
	short, c := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer c()
	if err := m.takeAddTurn(short, 9); err == nil {
		t.Fatal("the higher one took the turn while the lower one holds it")
	}
	m.releaseAddTurn(7)
	// 7 is recorded (6 steps over): nothing blocks 9 any more.
	m2, mu, store := storeGate(storeTask(7, task.Running, 3), storeTask(9, task.Running, 2))
	mu.Lock()
	(*store)[0] = storeTask(7, task.Done, 7)
	mu.Unlock()
	if err := m2.takeAddTurn(ctx, 9); err != nil {
		t.Fatal(err)
	}
}

// A recorded add (its record step is over) does not hold the turn.
func TestServerAddGateRecordedAddDoesNotHold(t *testing.T) {
	m, _, _ := storeGate(storeTask(7, task.Running, 6), storeTask(8, task.Pending, 1))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := m.takeAddTurn(ctx, 8); err != nil {
		t.Fatalf("an add that is recorded kept another one waiting: %v", err)
	}
}

// Waiting adds are served in the order of their task ids, whatever the order in which they asked (review F6).
func TestServerAddWaitersAreServedInTaskIdOrder(t *testing.T) {
	m := &Manager{}
	m.addGate.get = newFakeTasks().get
	ctx := context.Background()
	if err := m.takeAddTurn(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []int64
	var wg sync.WaitGroup
	for _, id := range []int64{9, 4, 6} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := m.takeAddTurn(ctx, id); err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			order = append(order, id)
			mu.Unlock()
			m.releaseAddTurn(id)
		}()
		// let each one register before the next asks
		eventually(t, 2*time.Second, "waiter registered", func() bool {
			m.addGate.mu.Lock()
			defer m.addGate.mu.Unlock()
			_, ok := m.addGate.waiting[id]
			return ok
		})
	}
	m.releaseAddTurn(1)
	wg.Wait()
	if len(order) != 3 || order[0] != 4 || order[1] != 6 || order[2] != 9 {
		t.Fatalf("served in the order %v, want [4 6 9]", order)
	}
}

// A waiting add says what it waits for (the detail of the task) and the log warns when the wait is long (review F6).
func TestServerAddWaiterSaysWhatItWaitsForAndWarns(t *testing.T) {
	old := addGateWarnAfter
	addGateWarnAfter = 100 * time.Millisecond
	defer func() { addGateWarnAfter = old }()
	var buf syncBuffer
	m := &Manager{Log: slog.New(slog.NewTextHandler(&buf, nil))}
	m.addGate.get = func(_ context.Context, id int64) (task.Task, error) { return storeTask(id, task.Running, 3), nil }
	ctx := context.Background()
	if err := m.takeAddTurn(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var told []string
	done := make(chan error, 1)
	go func() {
		done <- m.waitAddTurn(ctx, 2, func(by task.Task) {
			mu.Lock()
			told = append(told, fmt.Sprintf("Waiting for %s of %s", by.Kind, by.SubjectID))
			mu.Unlock()
		})
	}()
	eventually(t, 3*time.Second, "the warning", func() bool { return strings.Contains(buf.String(), "waited a long time") })
	mu.Lock()
	got := append([]string(nil), told...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "Waiting for server.add of srv-1" {
		t.Fatalf("detail %q", got)
	}
	m.releaseAddTurn(1)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A paused add holds the turn against other adds, but not against the trust step of a removal and the cleanup of a failed add: the add may wait for the very server that is removed, and
// the removal would wait for the add for ever (review of 0.4.1, M4). The paused add's server stays in the lists the removal writes.
func TestPausedAddDoesNotBlockTheRemovalOfTheServerItWaitsFor(t *testing.T) {
	m, mu, store := storeGate(storeTask(7, task.Paused, 2), storeTask(9, task.Running, 0))
	ctx := context.Background()
	if err := m.takeAddTurn(ctx, 7); err != nil { // the paused add holds the gate in memory
		t.Fatal(err)
	}
	short, c := context.WithTimeout(ctx, 600*time.Millisecond)
	if err := m.takeAddTurn(short, 9); err == nil {
		t.Fatal("another add took the turn of a paused add")
	}
	c()
	ran := make(chan struct{})
	m.removeTrustNow = func(context.Context, *task.Env) error { close(ran); return nil }
	done := make(chan error, 1)
	go func() { done <- m.stepRemoveTrust(ctx, &task.Env{Task: task.Task{ID: 12, Kind: KindRemove}}) }()
	select {
	case <-ran:
	case <-time.After(3 * time.Second):
		t.Fatal("the trust step of a removal waited for a paused add")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "the turn is given back", func() bool { return m.gateHolder() == 0 })
	keep, err := m.pausedAddServers(ctx, 12)
	if err != nil || len(keep) != 1 || keep[0] != "srv-7" {
		t.Fatalf("the servers of paused adds: %v %v", keep, err)
	}
	// the resumed add takes its turn again after the removal
	mu.Lock()
	(*store)[0].State = task.Running
	mu.Unlock()
	if err := m.takeAddTurn(ctx, 7); err != nil {
		t.Fatal(err)
	}
	// the cleanup of a failed add is not held back by another paused add either
	mu.Lock()
	(*store)[0].State = task.Paused // paused again, and it holds the gate
	mu.Unlock()
	if err := m.takeCleanupTurn(ctx, 20, nil); err != nil {
		t.Fatalf("the cleanup of a failed add waited for a paused add: %v", err)
	}
}
