// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// standbyOnlyService is the service connector of a server whose instances are all standbys: it knows no writable instance and must never be asked for a
// connection (the 0.5.0 step asked for the home instance and was refused with 25006 for ever).
type standbyOnlyService struct{ conns int }

func (s *standbyOnlyService) ServiceConn(context.Context, string) (*pgx.Conn, error) {
	s.conns++
	return nil, errors.New("cannot execute CREATE DATABASE in a read-only transaction (SQLSTATE 25006)")
}
func (s *standbyOnlyService) HasWritable() bool { return false }
func (s *standbyOnlyService) EachWritable(context.Context, string, func(*pgx.Conn) error) error {
	s.conns++
	return errors.New("no writable instance")
}

// A server that runs only standbys has nothing to create or drop: the database comes by replication, and no connection is made.
func TestDatabaseCreateAndDropSkipAServerWithOnlyStandbys(t *testing.T) {
	svc := &standbyOnlyService{}
	o := &Ops{Log: slog.New(slog.DiscardHandler), Service: svc}
	create, _ := json.Marshal(createParams{Name: "appdb", Owner: "alice", Encoding: "UTF8"})
	if err := o.ApplyLocal(context.Background(), ApplyDatabaseCreate, create); err != nil {
		t.Fatalf("create: %v", err)
	}
	drop, _ := json.Marshal(dropParams{Name: "appdb"})
	if err := o.ApplyLocal(context.Background(), ApplyDatabaseDrop, drop); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if svc.conns != 0 {
		t.Fatalf("%d connections were made to a server that runs no primary", svc.conns)
	}
}

// A cancel ends a database create or drop that waits for a server that refuses: the step is interruptible and the kind lets a cancel in, so the task ends
// canceled and the lock of the operation is released.
func TestCancelEndsAPerServerStepThatKeepsBeingRefused(t *testing.T) {
	oldPause := otherErrorPause
	otherErrorPause = 5 * time.Millisecond
	defer func() { otherErrorPause = oldPause }()
	o := &Ops{Log: slog.New(slog.DiscardHandler)}
	for _, kind := range []string{KindDatabaseCreate, KindDatabaseDrop} {
		var def task.Definition
		for _, d := range o.baseDefinitions() {
			if d.Kind == kind {
				def = d
			}
		}
		if def.Cancellable == nil {
			t.Fatalf("%s: a cancel is not let in", kind)
		}
		steps, err := def.Dynamic(json.RawMessage(`{"name":"appdb","servers":["s3"]}`))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, s := range steps {
			if s.Interruptible {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%s: %d interruptible steps, want the one of server s3", kind, n)
		}
	}
	// The same step shape, run by the engine: a server that refuses with 25006 for ever.
	refuse := errors.New("ERROR: cannot execute CREATE DATABASE in a read-only transaction (SQLSTATE 25006)")
	d := task.Definition{Kind: "x.fanout", Cancellable: func(task.Task) bool { return true },
		Dynamic: func(json.RawMessage) ([]task.Step, error) {
			return o.perServer([]string{"s3"}, "Create the database on server %s", func(context.Context, *task.Env, string) error { return refuse }), nil
		}}
	e, err := task.NewEngine(task.NewMemStore(), []task.Definition{d}, task.Options{Holder: "h", CancelPoll: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	tk, err := e.Submit(context.Background(), "x.fanout", task.Subject{Type: "database", ID: "appdb"}, struct{}{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.RunNow(context.Background(), tk.ID, nil) }()
	time.Sleep(100 * time.Millisecond)
	if err := e.Cancel(context.Background(), tk.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the task kept running after the cancel")
	}
	got, _ := e.Get(context.Background(), tk.ID)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != task.CodeCanceled {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

// Review of 0.5.1 (finding 2): a server without instance management (no manager, an external single instance) knows no instances, which is not the same as
// running only standbys: its service connection is the database it has, so a create or drop is applied there as before.
func TestAServerWithoutInstanceManagementIsNotAServerWithOnlyStandbys(t *testing.T) {
	disabled := &cluster.Service{}
	if disabled.Enabled() || disabled.HasWritable() {
		t.Fatal("the zero service must be disabled and list no writable instance")
	}
	o := &Ops{Log: slog.New(slog.DiscardHandler), Service: disabled}
	if o.noPrimaryHere() {
		t.Fatal("a server without instance management was taken for one that runs only standbys: its database create and drop would do nothing and report success")
	}
	// a connector that knows its instances and has no primary is still skipped
	if !(&Ops{Service: &standbyOnlyService{}}).noPrimaryHere() {
		t.Fatal("a server that runs only standbys must be skipped")
	}
}

// Review of 0.5.1 (finding 3): a database drop may be canceled only until the publication of the ledger has ended; a create may be canceled at any point and
// says what is left. A cancel is not let in after the chain-retired events are out.
func TestADropIsCancellableOnlyBeforeTheLedgerIsRetired(t *testing.T) {
	steps := func(first string) task.Task {
		return task.Task{Steps: []task.StepState{{Name: stepLedgerRetireName, State: first}, {Name: "Drop the database on server s3", State: task.StepPending}}}
	}
	for state, want := range map[string]bool{task.StepPending: true, task.StepSkipped: true, task.StepRunning: false, task.StepDone: false} {
		if got := dropCancellable(steps(state)); got != want {
			t.Errorf("retire step %s: cancellable %v, want %v", state, got, want)
		}
	}
	o := &Ops{Log: slog.New(slog.DiscardHandler)}
	for _, d := range o.baseDefinitions() {
		switch d.Kind {
		case KindDatabaseCreate, KindDatabaseDrop:
			if d.CancelNote == "" {
				t.Errorf("%s: the cancel message does not say what is left", d.Kind)
			}
		case KindNetworkApply:
			if d.Cancellable != nil {
				t.Errorf("%s: no guard was meant (a cancel is taken at the next step boundary, as before 0.5.1)", d.Kind)
			}
		}
	}
	if d := o.replicateDefinition(); d.Cancellable != nil {
		t.Error("the replicate task has no guard: its per-server steps are not interrupted")
	}
	if d := o.ledgerUpgradeDefinition(); d.Cancellable != nil {
		t.Error("the ledger upgrade has no guard: its per-server steps are not interrupted")
	}
}
