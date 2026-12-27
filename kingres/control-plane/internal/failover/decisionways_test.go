// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

func TestAPauseForDataLossNamesCancellingFirst(t *testing.T) {
	of := func(in Input, promote string) task.Task {
		b, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		return task.Task{ID: 12, State: task.Running, Input: b, Steps: []task.StepState{
			{Name: "Group 1: " + StepStop, State: task.StepDone},
			{Name: "Group 1: " + StepPromote, State: promote},
		}}
	}
	got := decisionWaysOut(of(Input{Mode: ModeHard, Groups: []int32{1}}, task.StepPending), 1, "s2")
	cancel, accept := strings.Index(got, "kingres-cli task cancel 12"), strings.Index(got, "allowDataLoss")
	if cancel < 0 || accept < cancel || !strings.Contains(got, "shard group 1 on s2") {
		t.Fatalf("cancelling is not named first: %q", got)
	}
	for name, tk := range map[string]task.Task{
		"the map group":     of(Input{Mode: ModeHard, Groups: []int32{0, 1}}, task.StepPending),
		"a live map server": of(Input{Mode: ModeHard, Groups: []int32{1}, MapLive: true}, task.StepPending),
		"a promotion began": of(Input{Mode: ModeHard, Groups: []int32{1}}, task.StepDone),
	} {
		if got := decisionWaysOut(tk, 1, "s2"); strings.Contains(got, "cancel") || !strings.Contains(got, "allowDataLoss") {
			t.Errorf("%s: %q", name, got)
		}
	}
}
