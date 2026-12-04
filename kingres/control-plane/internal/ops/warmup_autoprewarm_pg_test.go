// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// stopFake is the servers' side of the stop: the line each instance answers.
type stopFake struct {
	mu    sync.Mutex
	lines map[string]wire.AutoPrewarmStopResponse
	err   map[string]error
	calls []wire.AutoPrewarmStopRequest
}

func (f *stopFake) StopAutoPrewarm(_ context.Context, server string, req wire.AutoPrewarmStopRequest) (wire.AutoPrewarmStopResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	if e := f.err[server]; e != nil {
		return wire.AutoPrewarmStopResponse{}, e
	}
	return f.lines[server], nil
}

func TestGetAutoPrewarmAnswersFromTheStoredProbe(t *testing.T) {
	r := newMemRig(t, 1, 8192, 0)
	ctx := context.Background()
	st, err := r.o.AutoPrewarmState(ctx)
	if err != nil || st.ObservedAt != nil || len(st.Servers) != 0 || st.LibraryInList {
		t.Fatalf("before any probe: %+v %v", st, err)
	}
	iv, mw := 300, 12
	on := true
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	p := warmup.StoredProbe{ObservedAt: at, Servers: []warmup.StoredProbeServer{
		{ServerID: "s1", Reachable: true, Instances: []warmup.StoredProbeInstance{
			{InstanceID: 1, Role: "primary", Reachable: true, AutoPrewarm: &wire.WarmAutoPrewarm{Loaded: true, Worker: true, Database: "shop", Enabled: &on, IntervalSeconds: &iv, MaxWorkerProcesses: &mw, PreloadLibraries: []string{"kingres_shard", "pg_prewarm"}, RestartPending: true}},
			{InstanceID: 2, Role: "standby", Reachable: true, AutoPrewarm: &wire.WarmAutoPrewarm{Loaded: true, Enabled: &on, IntervalSeconds: &iv, MaxWorkerProcesses: &mw, PreloadLibraries: []string{"pg_prewarm"}}},
			{InstanceID: 3, Role: "standby", Reachable: false}}},
		{ServerID: "s2", Instances: []warmup.StoredProbeInstance{}}}}
	if err := r.o.Warmup().StoreProbe(ctx, p); err != nil {
		t.Fatal(err)
	}
	st, err = r.o.AutoPrewarmState(ctx)
	if err != nil || st.ObservedAt == nil || !st.ObservedAt.Equal(at) || !st.LibraryInList || len(st.Servers) != 2 {
		t.Fatalf("state %+v %v", st, err)
	}
	s1 := st.Servers[0]
	if !s1.Loaded || !s1.RestartPending || s1.WorkerSlotsAvailable == nil || *s1.WorkerSlotsAvailable != 12 || s1.WorkerSlotsNeeded == nil || *s1.WorkerSlotsNeeded < 10 ||
		s1.AutoPrewarm == nil || !*s1.AutoPrewarm || s1.AutoPrewarmIntervalSeconds == nil || *s1.AutoPrewarmIntervalSeconds != 300 {
		t.Errorf("server %+v", s1)
	}
	if len(s1.Instances) != 3 || s1.Instances[0].State != "loading" || s1.Instances[0].Database == nil || *s1.Instances[0].Database != "shop" || s1.Instances[1].State != "idle" || s1.Instances[2].State != "unknown" {
		t.Errorf("instances %+v", s1.Instances)
	}
	if s2 := st.Servers[1]; s2.Loaded || len(s2.Instances) != 0 {
		t.Errorf("a server that could not be read: %+v", s2)
	}
}

func stopReq(reason string, confirm bool, targets ...AutoPrewarmStopTarget) AutoPrewarmStopRequest {
	r := AutoPrewarmStopRequest{Reason: reason, Confirm: confirm}
	if targets != nil {
		r.Instances = &targets
	}
	return r
}

func TestTheStopIsCheckedAndAnsweredPerInstance(t *testing.T) {
	r := newMemRig(t, 1, 8192, 0)
	ctx := context.Background()
	f := &stopFake{lines: map[string]wire.AutoPrewarmStopResponse{"s1": {Instances: []wire.AutoPrewarmStopLine{
		{InstanceID: 1, Outcome: "stopped", WorkersEnded: 1, LeaderSignaled: true}, {InstanceID: 2, Outcome: "noLoadRunning"}, {InstanceID: 3, Outcome: "failed", Reason: "no autoprewarm leader process was found"}}}}}
	r.o.WarmAutoPrewarm = f
	// A reason and the confirmation are required, and nothing is sent without them.
	for _, req := range []AutoPrewarmStopRequest{stopReq("", true), stopReq("why", false), stopReq("", false)} {
		_, err := r.o.StopAutoPrewarm(ctx, req)
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.ValidationFailed {
			t.Errorf("request %+v: %v", req, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("a server was asked without a valid request: %v", f.calls)
	}
	// A server that is not in the cluster is refused.
	if _, err := r.o.StopAutoPrewarm(ctx, stopReq("why", true, AutoPrewarmStopTarget{ServerID: "nowhere", InstanceID: 1})); err == nil {
		t.Error("an unknown server was accepted")
	}
	res, err := r.o.StopAutoPrewarm(ctx, stopReq("the disk is busy", true))
	if err != nil || len(res.Items) != 3 {
		t.Fatalf("result %+v %v", res, err)
	}
	if res.Items[0].Outcome != "stopped" || res.Items[0].WorkersEnded != 1 || res.Items[2].Reason == nil || *res.Items[2].Reason == "" {
		t.Errorf("items %+v", res.Items)
	}
	if w, s := res.Workers(); w != 1 || s != 1 {
		t.Errorf("workers %d signalled %d", w, s)
	}
	if len(f.calls) != 1 || len(f.calls[0].InstanceIDs) != 0 || f.calls[0].WaitSeconds != warmup.Default().AutoPrewarm.StopWaitSeconds {
		t.Errorf("the call to the server: %+v", f.calls)
	}
	// Named instances reach the server as ids.
	f.calls = nil
	if _, err := r.o.StopAutoPrewarm(ctx, stopReq("why", true, AutoPrewarmStopTarget{ServerID: "s1", InstanceID: 2})); err != nil || len(f.calls) != 1 || len(f.calls[0].InstanceIDs) != 1 || f.calls[0].InstanceIDs[0] != 2 {
		t.Errorf("named: %v %+v", err, f.calls)
	}
	// A server that cannot be reached is a line, not the failure of the action.
	f.err = map[string]error{"s1": errors.New("down")}
	res, err = r.o.StopAutoPrewarm(ctx, stopReq("why", true))
	if err != nil || len(res.Items) != 1 || res.Items[0].Outcome != "unreachable" {
		t.Errorf("unreachable: %+v %v", res, err)
	}
	// Nothing to stop anywhere is 409 autoprewarm_not_available.
	f.err = nil
	f.lines["s1"] = wire.AutoPrewarmStopResponse{Instances: []wire.AutoPrewarmStopLine{{InstanceID: 1, Outcome: "notLoaded"}}}
	_, err = r.o.StopAutoPrewarm(ctx, stopReq("why", true))
	wantMemCode(t, err, problem.AutoPrewarmNotAvailable)
}
