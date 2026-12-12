// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package rebalance

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// A drain that waits for the server to empty (or for its standbys to leave) must end its wait when the task is cancelled: before, the cancel was looked at
// between the steps, so the task stayed running until the wait ran into its bound of 30 minutes (found on the 0.4.0 image, C01).
func TestWaitingStepsOfARebalanceAreInterruptible(t *testing.T) {
	s := &Service{}
	var def task.Definition
	for _, d := range s.Definitions() {
		if d.Kind == Kind {
			def = d
		}
	}
	if def.Cancellable == nil {
		t.Fatal("the rebalance has no guard of the cancel, so the engine cannot interrupt a step")
	}
	want := map[string]bool{StepDrainEmpty: true, StepDrainStandbys: true}
	for _, st := range def.Steps {
		if st.Interruptible != want[st.Name] {
			t.Errorf("step %q: Interruptible = %v, want %v", st.Name, st.Interruptible, want[st.Name])
		}
	}
}

func TestRebalanceCancellableUntilTheRemovalStarts(t *testing.T) {
	steps := func(endState string) []task.StepState {
		return []task.StepState{{Name: StepDrainEmpty, State: task.StepDone}, {Name: StepDrainEnd, State: endState}}
	}
	if !rebalanceCancellable(task.Task{Steps: steps(task.StepPending)}) {
		t.Error("a drain that has not started its last step must be cancellable")
	}
	if rebalanceCancellable(task.Task{Steps: steps(task.StepDone)}) {
		t.Error("a drain whose removal was handed over must not be cancellable")
	}
}
