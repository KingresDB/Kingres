// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func TestARebalanceTaskCarriesTheProgressOfItsRun(t *testing.T) {
	rb := &fakeRebalancer{statusVal: api.RebalanceStatus{State: "running", TaskID: i64(60),
		Progress: &api.RebalanceProgress{MovesTotal: 5, MovesDone: 3, Percent: 62.5}}}
	s := &Server{deps: Deps{Rebalance: rb}}
	task := api.Task{ID: 60, Kind: "rebalance", State: "running", Progress: api.TaskProgress{Percent: 33}}
	if got := s.oneProgress(t.Context(), task, nil); got.Progress.Percent != 62.5 {
		t.Errorf("percent %v, want the 62.5 of the run (the task counted 33 for its steps)", got.Progress.Percent)
	}
	rb.statusVal.Progress.Percent = 100
	if got := s.oneProgress(t.Context(), task, nil); got.Progress.Percent != 99 {
		t.Errorf("a running task must not read 100: %v", got.Progress.Percent)
	}
	other := api.Task{ID: 61, Kind: "rebalance", State: "running", Progress: api.TaskProgress{Percent: 11}}
	if got := s.oneProgress(t.Context(), other, nil); got.Progress.Percent != 11 {
		t.Errorf("another task keeps its own percent: %v", got.Progress.Percent)
	}
	done := api.Task{ID: 60, Kind: "rebalance", State: "done", Progress: api.TaskProgress{Percent: 100}}
	if got := s.oneProgress(t.Context(), done, nil); got.Progress.Percent != 100 {
		t.Errorf("a finished task keeps 100: %v", got.Progress.Percent)
	}
}
