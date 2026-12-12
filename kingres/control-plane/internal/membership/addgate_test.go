// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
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
