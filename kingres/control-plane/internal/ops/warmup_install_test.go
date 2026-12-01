// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The codes of the server side of the install become the problem codes of the contract; any other failure is a plain error.
func TestInstallProblemMapsTheCodes(t *testing.T) {
	var ee *extError
	if err := installProblem("s1", "extension_untrusted", "the schema is not trusted"); !errors.As(err, &ee) || ee.code != problem.ExtensionUntrusted {
		t.Errorf("untrusted: %v", err)
	}
	if err := installProblem("s1", "extension_missing", "no package"); !errors.As(err, &ee) || ee.code != problem.ExtensionMissing {
		t.Errorf("missing: %v", err)
	}
	if err := installProblem("s1", "failed", "boom"); errors.As(err, &ee) {
		t.Errorf("a plain failure became a coded one: %v", err)
	}
}

type fakeInstaller struct {
	mu    sync.Mutex
	calls []string
	reply func(server string, req wire.WarmInstallRequest) wire.WarmInstallResponse
}

func (f *fakeInstaller) Install(_ context.Context, server string, req wire.WarmInstallRequest) (wire.WarmInstallResponse, error) {
	f.mu.Lock()
	f.calls = append(f.calls, server+":"+req.Phase)
	f.mu.Unlock()
	return f.reply(server, req), nil
}

type auditLog struct {
	mu sync.Mutex
	ev []audit.Event
}

func (a *auditLog) add(_ context.Context, e audit.Event) {
	a.mu.Lock()
	a.ev = append(a.ev, e)
	a.mu.Unlock()
}

func warmTask(t *testing.T) task.Task {
	t.Helper()
	raw, _ := json.Marshal(warmupInstallInput{Database: "shop", Servers: []string{"s1", "s2"}, Actor: "alice"})
	return task.Task{ID: 41, Kind: KindWarmupInstall, CreatedBy: "alice", Input: raw}
}

// (a) The audit events: one warmupExtensionInstalled for each extension and instance that the switch created, none for an installation that was there
// (it was not made by the switch), and one warmupExtensionRemoved for each one that an undo dropped; the actor is the role that switched the database on.
func TestTheInstallWritesItsAuditEvents(t *testing.T) {
	var log auditLog
	inst := &fakeInstaller{reply: func(server string, req wire.WarmInstallRequest) wire.WarmInstallResponse {
		switch req.Phase {
		case "create":
			return wire.WarmInstallResponse{Installed: []wire.WarmInstalled{
				{InstanceID: 1, Database: "shop", Extension: "pg_prewarm", Schema: "kingres_warmup", Version: "1.2", CreatedBySwitch: true},
				{InstanceID: 1, Database: "postgres", Extension: "pg_buffercache", Schema: "kingres_warmup", Version: "1.6", CreatedBySwitch: server == "s1"}}}
		case "undo":
			return wire.WarmInstallResponse{Installed: []wire.WarmInstalled{{InstanceID: 1, Database: "shop", Extension: "pg_prewarm", Schema: "kingres_warmup", Removed: server == "s2"}}}
		}
		return wire.WarmInstallResponse{}
	}}
	o := &Ops{ServerHost: "s1", WarmInstaller: inst, Audit: log.add, Log: slog.New(slog.DiscardHandler)}
	tk := warmTask(t)
	env := &task.Env{Task: tk}
	for _, s := range []string{"s1", "s2"} {
		_ = o.stepWarmInstall(context.Background(), env, s, "create") // the record of the row needs the system database: its error is not what is tested
	}
	got := map[string]int{}
	for _, e := range log.ev {
		got[e.Action+":"+e.Details["server"].(string)+":"+e.Details["extension"].(string)]++
		if e.Actor != "alice" || e.Source != "system" || e.ResourceType != "database" || e.ResourceID != "shop" || e.TaskID == nil || *e.TaskID != 41 || e.Outcome != audit.OutcomeSuccess {
			t.Errorf("event %+v", e)
		}
	}
	want := map[string]int{"warmupExtensionInstalled:s1:pg_prewarm": 1, "warmupExtensionInstalled:s1:pg_buffercache": 1, "warmupExtensionInstalled:s2:pg_prewarm": 1}
	if len(got) != len(want) {
		t.Errorf("events %v, want %v (an extension that was there is not an event)", got, want)
	}
	for k := range want {
		if got[k] != 1 {
			t.Errorf("missing %s in %v", k, got)
		}
	}
	log.ev = nil
	o.warmInstallUndo(context.Background(), tk)
	if len(log.ev) != 1 || log.ev[0].Action != "warmupExtensionRemoved" || log.ev[0].Details["server"] != "s2" {
		t.Errorf("undo events %+v", log.ev)
	}
	// Without a sink nothing breaks.
	(&Ops{WarmInstaller: inst}).warmInstallUndo(context.Background(), tk)
}

// (c) A task of the phase is created and claimed in one step: the engine's poll loop never sees it pending, so it never runs it on its own; the task is
// run once, in a goroutine of its own.
func TestStartTaskHeldClaimsAtTheSameTimeAsItCreatesTheTask(t *testing.T) {
	var runs atomic.Int64
	def := task.Definition{Kind: "held.test", Steps: []task.Step{{Name: "work", Run: func(context.Context, *task.Env) error {
		runs.Add(1)
		time.Sleep(20 * time.Millisecond)
		return nil
	}}}}
	e, err := task.NewEngine(task.NewMemStore(), []task.Definition{def}, task.Options{Holder: "h", Poll: time.Millisecond, Lease: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.Run(ctx) // a poller that claims every pending task it sees
	o := &Ops{Log: slog.New(slog.DiscardHandler)}
	o.SetEngine(e)
	for i := 0; i < 50; i++ {
		tk, err := o.StartTaskHeld(ctx, "held.test", "warmup", fmt.Sprint("n", i), nil, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if tk.State != task.Running {
			t.Fatalf("task %d came back %s: it was not claimed by the call that made it", i, tk.State)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for runs.Load() < 50 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if runs.Load() != 50 {
		t.Errorf("50 tasks ran %d times (a task that the poller and the goroutine both took would run twice)", runs.Load())
	}
	if _, err := (&Ops{}).StartTaskHeld(ctx, "held.test", "warmup", "x", nil, "a"); err == nil {
		t.Error("a start without an engine was accepted")
	}
}
