// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task

import (
	"context"
	"strings"
	"testing"
)

// Review of 0.5.1 (finding 3): the note of a kind is part of the message of a task that was canceled between its steps.
func TestACanceledTaskSaysWhatItsKindLeavesBehind(t *testing.T) {
	var e *Engine
	var id int64
	d := Definition{Kind: "x.note", CancelNote: "Start it again to finish.", Steps: []Step{
		{Name: "one", Run: func(ctx context.Context, _ *Env) error { return e.Cancel(ctx, id) }},
		{Name: "two", Run: func(context.Context, *Env) error { t.Error("the step after the cancel ran"); return nil }},
	}}
	var err error
	e, err = NewEngine(NewMemStore(), []Definition{d}, Options{Holder: "h"})
	if err != nil {
		t.Fatal(err)
	}
	tk, err := e.Submit(context.Background(), "x.note", Subject{Type: "database", ID: "a"}, struct{}{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	id = tk.ID
	_ = e.RunNow(context.Background(), tk.ID, nil)
	got, _ := e.Get(context.Background(), tk.ID)
	if got.State != Failed || got.Error == nil || got.Error.Code != CodeCanceled || !strings.Contains(got.Error.Message, "Start it again to finish.") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}
