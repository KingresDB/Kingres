// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover/journal"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

// epochHeldRig is a server whose primary of the map group has no hand-over marker and waits for a newer epoch.
func epochHeldRig(t *testing.T, answers map[string]any) (*resolveRig, *bool) {
	r := newResolveRig(t, answers)
	held := true
	r.m.heldBack = func() bool { return false }
	r.m.epochHeld = func() bool { return held }
	return r, &held
}

// The claim that followed the end of a hold was voided and nothing else asks again: the held server does, with growing waits, until the group is its own.
func TestAnEpochHeldMapPrimaryAsksAgain(t *testing.T) {
	ctx := context.Background()
	in := mapBootstrapStatus{Standby: "in_recovery"}
	r, held := epochHeldRig(t, map[string]any{"s2": in, "s3": in})
	now := time.Unix(1000, 0)
	r.m.watchOnce(ctx, now)
	if r.endedNow() != 1 {
		t.Fatal("not asked")
	}
	r.m.watchOnce(ctx, now.Add(heldBackEvery/2))
	if r.endedNow() != 1 {
		t.Fatal("asked again before its wait")
	}
	r.m.watchOnce(ctx, now.Add(heldBackEvery))
	r.m.watchOnce(ctx, now.Add(2*heldBackEvery))
	if r.endedNow() != 2 {
		t.Fatalf("the wait did not grow: %d", r.endedNow())
	}
	r.m.watchOnce(ctx, now.Add(3*heldBackEvery))
	if r.endedNow() != 3 {
		t.Fatalf("not asked after the longer wait: %d", r.endedNow())
	}
	for i := range 20 {
		r.m.watchOnce(ctx, now.Add(time.Hour+time.Duration(i)*retakeMostWait))
	}
	if r.m.retakeWait != retakeMostWait {
		t.Fatalf("the longest wait: %v", r.m.retakeWait)
	}
	*held = false
	r.m.watchOnce(ctx, now.Add(2*time.Hour))
	if r.m.retakeWait != 0 || r.endedNow() != 23 {
		t.Fatalf("a primary that is not held is left alone: %v %d", r.m.retakeWait, r.endedNow())
	}
}

// The same proof as for a hold with its marker, and every server has to answer: an owner that promoted, a silent server and an active bootstrap keep the hold.
func TestAnEpochHeldMapPrimaryStaysHeld(t *testing.T) {
	ctx := context.Background()
	in := mapBootstrapStatus{Standby: "in_recovery"}
	for name, answers := range map[string]map[string]any{
		"promoted":   {"s2": mapBootstrapStatus{Standby: "primary"}, "s3": in},
		"unknown":    {"s2": mapBootstrapStatus{Standby: "unknown"}, "s3": in},
		"silent":     {"s2": in, "s3": errors.New("down")},
		"bootstrap":  {"s2": mapBootstrapStatus{Active: true, Standby: "in_recovery"}, "s3": in},
		"no standby": {"s2": mapBootstrapStatus{Standby: "none"}, "s3": mapBootstrapStatus{Standby: "none"}},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := epochHeldRig(t, answers)
			r.cand = "s2" // a record that is left over does not narrow who has to answer
			r.m.watchOnce(ctx, time.Unix(1000, 0))
			if r.endedNow() != 0 {
				t.Fatal("asked for the group")
			}
		})
	}
	r, _ := epochHeldRig(t, map[string]any{"s2": in, "s3": in})
	if _, err := r.m.journal.Begin("b1", "s1", 3, "manual", "alice", false); err != nil {
		t.Fatal(err)
	}
	r.m.watchOnce(ctx, time.Unix(1000, 0))
	if r.endedNow() != 0 {
		t.Fatal("asked for the group during an own bootstrap")
	}
}

// A give-up whose client is gone finishes: the lease is let go of and the answer is that of a finished call.
func TestAGiveUpOutlivesItsClient(t *testing.T) {
	m, js := abandonRig(t)
	released := false
	m.releaseFence = func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		released = true
		return nil
	}
	if _, err := js.Begin("b1", "s1", 3, "manual", "alice", false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ans, err := m.abandonLocalFull(ctx, "test")
	if err != nil || !ans.Abandoned || !released {
		t.Fatalf("%+v %v released %v", ans, err, released)
	}
}

// The epoch is read before the first server is asked and is what the end of the hold names; a hold stays when it cannot be read.
func TestTheHoldEndsWithTheEpochReadBeforeTheQuestions(t *testing.T) {
	ctx := context.Background()
	in := mapBootstrapStatus{Standby: "in_recovery"}
	r, _ := epochHeldRig(t, map[string]any{"s2": in, "s3": in})
	asked, call := 0, r.m.callPeer
	r.m.callPeer = func(ctx context.Context, server, method, path string, a, b any) error {
		asked++
		return call(ctx, server, method, path, a, b)
	}
	r.m.topEpoch = func(context.Context) (int64, string, error) {
		if asked != 0 {
			t.Error("the epoch was read after a server was asked")
		}
		return 5, "s2", nil
	}
	r.m.watchOnce(ctx, time.Unix(1000, 0))
	if r.proven != (lease.EpochRecord{Epoch: 5, Owner: "s2"}) || r.endedNow() != 1 {
		t.Fatalf("%+v %d", r.proven, r.endedNow())
	}
	r.m.topEpoch = func(context.Context) (int64, string, error) { return 0, "", errors.New("no majority") }
	r.m.watchOnce(ctx, time.Unix(5000, 0))
	if r.endedNow() != 1 {
		t.Fatal("the hold was ended without the epoch")
	}
}

type heldView struct {
	marked bool
	groups []int32
}

func (v heldView) HandOverMarked(int32) bool { return v.marked }
func (v heldView) Held() (out []lease.HeldPrimary) {
	for _, g := range v.groups {
		out = append(out, lease.HeldPrimary{Group: g, Reason: "r"})
	}
	return out
}

func TestOnlyTheEpochsHold(t *testing.T) {
	for name, c := range map[string]struct {
		v    heldView
		want bool
	}{
		"held by epochs": {heldView{false, []int32{0}}, true},
		"with a marker":  {heldView{true, []int32{0}}, false},
		"another group":  {heldView{false, []int32{1}}, false},
		"not held":       {heldView{}, false},
	} {
		if got := epochsAlone(c.v); got != c.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

// pendingDirs is an instance of a standby whose promotion was asked and may still come; it records what is done to it.
type pendingDirs struct {
	did     []string
	stopErr error
}

func (p *pendingDirs) Unpromoted() []lease.Unpromoted             { return nil }
func (p *pendingDirs) Busy(int32) bool                            { return false }
func (p *pendingDirs) Lock(context.Context) (func(), error)       { return func() {}, nil }
func (p *pendingDirs) Running(context.Context, int) (bool, error) { return true, nil }
func (p *pendingDirs) Stop(context.Context, int) error {
	p.did = append(p.did, "stop")
	return p.stopErr
}
func (p *pendingDirs) StandbySignal(int) bool           { return true }
func (p *pendingDirs) MakeStandby(int) error            { p.did = append(p.did, "standby"); return nil }
func (p *pendingDirs) Start(context.Context, int) error { p.did = append(p.did, "start"); return nil }

// The wiring of a map failover: a give-up ends a pg_promote that may still be pending by stopping the instance, and forgets the adoption of the
// lease first; the fault of a test leaves the lease as it was.
func TestTheWiringOfAGiveUp(t *testing.T) {
	ctx := context.Background()
	fail := false
	mgr := newTestLeaseManager(t)
	m, err := newMapFailover(tempDir(t), nil, "s1", slog.New(slog.DiscardHandler), &failoverDeps{d: &haDeps{LeaseMgr: mgr}}, nil, nil, nil, nil, func(point string) error {
		if fail && point == "abandonRelease" {
			return errors.New("injected")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	dirs := &pendingDirs{}
	m.reverter = dirs
	if _, err := m.journal.Begin("b1", "s0", 3, "manual", "alice", false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.journal.SetPin(journal.Pin{Instance: 100}); err != nil {
		t.Fatal(err)
	}
	if ok, err := m.inRecovery(ctx); err != nil || !ok || strings.Join(dirs.did, " ") != "stop standby start" {
		t.Fatalf("%t %v %v", ok, err, dirs.did)
	}
	adopted := func() bool { _, _, ok := mgr.Adopted(0); return ok }
	if err := mgr.Adopt(0, lease.AdoptHolder); err != nil {
		t.Fatal(err)
	}
	fail = true
	m.dropAdoption()
	if err := m.releaseOwnLease(ctx); err == nil || !adopted() {
		t.Fatalf("the injected fault: %v, adopted %t", err, adopted())
	}
	fail = false
	m.dropAdoption()
	if adopted() {
		t.Fatal("the adoption is still there")
	}
}

// A standby that cannot be shown to be one is not given up, and the answer says why and what to do.
func TestAGiveUpThatCannotStopTheStandbySaysWhy(t *testing.T) {
	m, js := abandonRig(t)
	m.inRecovery = func(context.Context) (bool, error) { return false, errors.New("pg_ctl stop: timed out") }
	if _, err := js.Begin("b1", "s1", 3, "manual", "alice", false); err != nil {
		t.Fatal(err)
	}
	if _, err := js.SetPin(journal.Pin{Instance: 100}); err != nil {
		t.Fatal(err)
	}
	if err := js.PromotionIntent(); err != nil {
		t.Fatal(err)
	}
	_, err := m.abandonLocalFull(context.Background(), "test")
	if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "until the call is repeated") || !js.Active() {
		t.Fatalf("%v", err)
	}
}

// newTestLeaseManager is a lease manager of one server.
func newTestLeaseManager(t *testing.T) *lease.Manager {
	t.Helper()
	dir := tempDir(t)
	g, err := lease.NewGrantor(clock.NewReal(), time.Second, dir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := lease.New(lease.Config{Self: "s1", Clock: clock.NewReal(), Duration: 10 * time.Second, Renew: time.Second, Margin: time.Second, Grantor: g, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The epoch that was read arrives in the request to end a hold, from the held server, from the repair of the leader, and foPeers gives the one it was given.
func TestTheProvenEpochReachesTheResumeRequest(t *testing.T) {
	ctx := context.Background()
	calls := newCallTable()
	var got []failover.ResumeRequest
	calls.Register(callFailoverResume, func(_ context.Context, _ string, body []byte) (any, error) {
		var r failover.ResumeRequest
		err := json.Unmarshal(body, &r)
		got = append(got, r)
		return struct{}{}, err
	})
	calls.Register("POST /failover/unquiesce", func(context.Context, string, []byte) (any, error) { return struct{}{}, nil })
	peers := &foPeers{self: "s1", calls: calls, top: func(_ context.Context, g int32) (lease.EpochRecord, error) {
		return lease.EpochRecord{Epoch: int64(10 + g), Owner: "s3"}, nil
	}}
	if e, o, err := peers.TopEpoch(ctx, 2); err != nil || e != 12 || o != "s3" {
		t.Fatalf("%d %q %v", e, o, err)
	}
	if _, _, err := (&foPeers{}).TopEpoch(ctx, 2); err == nil {
		t.Fatal("an epoch without a lease manager")
	}
	m, _ := abandonRig(t)
	m.self, m.peers = "s1", peers
	if err := m.endTheHold(ctx, lease.EpochRecord{Epoch: 5, Owner: "s2"}, []string{"s2"}, []string{"s3"}); err != nil {
		t.Fatal(err)
	}
	if err := (&repairPorts{mf: m}).Resume(ctx, "s1", 1, 4, failover.GroupEpoch{Epoch: 8, Owner: "s2"}, []string{"s2"}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ProvenEpoch != 5 || got[0].ProvenOwner != "s2" || got[1].ProvenEpoch != 8 || got[1].ProvenOwner != "s2" {
		t.Fatalf("%+v", got)
	}
}
