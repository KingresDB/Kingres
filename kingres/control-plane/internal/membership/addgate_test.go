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

// Two server.add tasks that run at the same time must not overlap from the preparation to the record (found in 0.4.0: both created their instance from a peer list that held
// the other new server in neither, and each node ended up trusting itself and one peer).
func TestServerAddTasksTakeTurns(t *testing.T) {
	m := &Manager{}
	var mu sync.Mutex
	working := 0
	maxWorking := 0
	m.addGate.live = func(context.Context, int64) bool { return true }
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
	if maxWorking != 1 {
		t.Fatalf("%d adds worked at once", maxWorking)
	}
	if m.addGate.holder != 0 {
		t.Fatalf("task %d still holds the turn after the record", m.addGate.holder)
	}
}

// A task that holds the turn and ends (failed, canceled or paused) does not keep the others waiting.
func TestServerAddTurnOfAnEndedTaskIsTaken(t *testing.T) {
	m := &Manager{}
	m.addGate.live = func(_ context.Context, id int64) bool { return id != 1 }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.takeAddTurn(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := m.takeAddTurn(ctx, 2); err != nil {
		t.Fatalf("the second add did not get the turn of the ended first one: %v", err)
	}
	// A task that is alive keeps it until the context of the waiting one ends.
	m.addGate.live = func(context.Context, int64) bool { return true }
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

// The trust step of a server.remove rewrites the rule list of every server from the active servers: while an add is between its preparation and its record it must wait, or it would
// drop the server that is being added, and it gives the turn back at once when it has run.
func TestRemoveTrustStepWaitsForAnAddInProgress(t *testing.T) {
	m := &Manager{}
	m.addGate.live = func(context.Context, int64) bool { return true }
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
	time.Sleep(50 * time.Millisecond)
	m.addGate.mu.Lock()
	defer m.addGate.mu.Unlock()
	if m.addGate.holder != 0 {
		t.Fatalf("the remove still holds the turn (%d)", m.addGate.holder)
	}
}
