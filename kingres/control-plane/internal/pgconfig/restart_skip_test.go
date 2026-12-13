// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The step of the restart task that meets an instance under a move of its WAL does not fail and does not restart it; it says so in the detail of the task, so
// that the operator sees why the instance still shows a pending restart (phase 20, design section 17).
func TestTheRestartStepSaysThatAnInstanceUnderAMoveWasLeftAlone(t *testing.T) {
	var restarts int
	l := &Leader{Self: "s1", GatherTimeout: time.Second}
	l.Call = func(_ context.Context, _, method, path string, in, out any) error {
		switch method + " " + path {
		case CallState:
			b, _ := json.Marshal(StateResponse{Instances: []InstanceInfo{{ID: 7, Running: true, Pending: []string{"shared_buffers"}}}})
			return json.Unmarshal(b, out)
		case CallRestart:
			restarts++
			b, _ := json.Marshal(RestartResponse{Skipped: "wal_move_in_progress"})
			return json.Unmarshal(b, out)
		}
		t.Errorf("an unexpected call %s %s", method, path)
		return nil
	}
	eng, err := task.NewEngine(task.NewMemStore(), []task.Definition{{Kind: KindRestart, Dynamic: l.restartSteps}}, task.Options{Holder: "t"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tk, err := eng.Submit(ctx, KindRestart, task.Subject{Type: SubjectType, ID: SubjectRestart}, restartInput{Actor: "root", Order: []restartEntry{{Server: "s2", Instance: 7, Role: "primary"}}}, "root")
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunNow(ctx, tk.ID, nil); err != nil {
		t.Fatal(err)
	}
	got, err := eng.Get(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "done" {
		t.Fatalf("the task ended %q: %v", got.State, got.Error)
	}
	if restarts != 1 {
		t.Fatalf("%d restart calls", restarts)
	}
	if !strings.Contains(got.Detail, "Instance 7 on server s2 was not restarted") || !strings.Contains(got.Detail, "WAL is being moved") {
		t.Errorf("the detail does not say that the instance was left alone: %q", got.Detail)
	}
}

// C18: a restart that goes through says which instance it is on and how far the plan is, so that the task is not silent while a long stop and start runs.
func TestTheRestartStepReportsWhichInstanceIsRestarting(t *testing.T) {
	l := &Leader{Self: "s1", GatherTimeout: time.Second}
	l.Call = func(_ context.Context, _, method, path string, in, out any) error {
		switch method + " " + path {
		case CallState:
			b, _ := json.Marshal(StateResponse{Instances: []InstanceInfo{{ID: 7, Running: true, Pending: []string{"shared_buffers"}}, {ID: 8, Running: true, Pending: []string{"shared_buffers"}}}})
			return json.Unmarshal(b, out)
		case CallRestart:
			return json.Unmarshal([]byte(`{}`), out)
		}
		return nil
	}
	eng, err := task.NewEngine(task.NewMemStore(), []task.Definition{{Kind: KindRestart, Dynamic: l.restartSteps}}, task.Options{Holder: "t"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tk, err := eng.Submit(ctx, KindRestart, task.Subject{Type: SubjectType, ID: SubjectRestart}, restartInput{Actor: "root", Order: []restartEntry{{Server: "s2", Instance: 7, Role: "primary"}, {Server: "s2", Instance: 8, Role: "standby"}}}, "root")
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunNow(ctx, tk.ID, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := eng.Get(ctx, tk.ID)
	if !strings.Contains(got.Detail, "Restarting instance 8 on server s2 (2 of 2)") {
		t.Errorf("the detail does not name the instance: %q", got.Detail)
	}
}
