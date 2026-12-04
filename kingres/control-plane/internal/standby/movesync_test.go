// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"log/slog"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

func moveSyncAgent(t *testing.T) (*Agent, *clock.Fake) {
	t.Helper()
	clk := clock.NewFake(time.Unix(0, 0))
	l, err := openLocalState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{Clock: clk, Log: slog.New(slog.DiscardHandler), local: l, SlotLimit: 4 << 30, frozen: map[int32]time.Duration{}, gone: map[string]time.Duration{},
		primaries: map[int32]*PrimaryStatus{}, kick: make(chan struct{}, 1)}
	if _, err := l.replace(PlanRequest{Version: 1, Standbys: []Entry{{ID: 9, Group: 3, Server: "s1", InstanceID: 101, Ready: true}}}); err != nil {
		t.Fatal(err)
	}
	a.primaries[3] = &PrimaryStatus{Group: 3, SynchronousStandbyNames: "ANY 1 (" + AppName(9) + ")", Streaming: []int64{9}, FlushLsn: "1/00000010",
		Slots: []SlotStatus{{ID: 9, RetainedBytes: 12345, Active: true}}}
	return a, clk
}

// The call finds the standby by the server it runs on and the directory of its instance, and reads what the primary sees of it.
func TestMoveSyncReadsTheStandbyAsThePrimarySeesIt(t *testing.T) {
	a, _ := moveSyncAgent(t)
	got := a.MoveSync(wire.WalSyncRequest{Group: 3, Server: "s1", Instance: 101, Action: wire.WalSyncState})
	if !got.Found || got.StandbyID != 9 || !got.Listed || !got.Streaming || got.Released || got.RetainedBytes != 12345 || got.FlushBytes != 1<<32+0x10 || got.SlotLimitBytes != 4<<30 {
		t.Fatalf("answer: %+v", got)
	}
	for name, req := range map[string]wire.WalSyncRequest{
		"another instance": {Group: 3, Server: "s1", Instance: 102, Action: wire.WalSyncState},
		"another server":   {Group: 3, Server: "s2", Instance: 101, Action: wire.WalSyncState},
		"another group":    {Group: 4, Server: "s1", Instance: 101, Action: wire.WalSyncState},
	} {
		if a.MoveSync(req).Found {
			t.Errorf("%s: the standby was found", name)
		}
	}
}

// A release keeps the standby out of the list the primary renders, until it lapses or is restored; a state read changes nothing.
func TestAReleaseKeepsTheStandbyOutOfTheListUntilItLapsesOrIsRestored(t *testing.T) {
	a, clk := moveSyncAgent(t)
	req := wire.WalSyncRequest{Group: 3, Server: "s1", Instance: 101, Action: wire.WalSyncRelease, TTLMs: 60000}
	if got := a.MoveSync(req); !got.Released {
		t.Fatalf("release: %+v", got)
	}
	if !a.isReleased(9) {
		t.Fatal("the release is not in force")
	}
	if got := a.MoveSync(wire.WalSyncRequest{Group: 3, Server: "s1", Instance: 101, Action: wire.WalSyncState}); !got.Released {
		t.Fatal("a state read ended the release")
	}
	clk.Advance(59 * time.Second)
	if !a.isReleased(9) {
		t.Fatal("the release lapsed early")
	}
	clk.Advance(2 * time.Second)
	if a.isReleased(9) {
		t.Fatal("a release that nobody renews must lapse")
	}
	a.MoveSync(req)
	req.Action = wire.WalSyncRestore
	if got := a.MoveSync(req); got.Released || a.isReleased(9) {
		t.Fatalf("restore: %+v", got)
	}
	// An absurd ttl is cut to the maximum.
	req.Action, req.TTLMs = wire.WalSyncRelease, int64(100*time.Hour/time.Millisecond)
	a.MoveSync(req)
	clk.Advance(MaxRelease + time.Second)
	if a.isReleased(9) {
		t.Fatal("a release longer than MaxRelease must be cut")
	}
}

// With the standby released the rule sees no planned standby and empties the list at once, without the grace period; restored, the standby is named
// again as soon as it streams.
func TestAReleasedStandbyEmptiesTheListAtOnce(t *testing.T) {
	var ss SyncState
	in := SyncInput{Now: time.Second, Planned: nil, Streaming: map[string]bool{"kingres_standby_9": true}, Applied: "ANY 1 (kingres_standby_9)", Grace: 30 * time.Second}
	if d := ss.Decide(in); d.Set == nil || *d.Set != "" {
		t.Fatalf("a group whose only standby is released must have an empty list now: %+v", d)
	}
	in.Planned, in.Applied = []string{"kingres_standby_9"}, ""
	if d := ss.Decide(in); d.Set == nil || *d.Set != "ANY 1 (kingres_standby_9)" {
		t.Fatalf("the restored standby must be named when it streams: %+v", d)
	}
	// A frozen group never changes its list, released or not.
	in.Frozen, in.Planned, in.Applied = true, nil, "ANY 1 (kingres_standby_9)"
	if d := ss.Decide(in); d.Set != nil {
		t.Fatalf("a frozen group changed its list: %+v", d)
	}
}

func TestParseLSN(t *testing.T) {
	for in, want := range map[string]int64{"0/0": 0, "0/10": 16, "1/0": 1 << 32, "A/FF": 10<<32 + 255, "": 0, "x": 0, "1/zz": 0} {
		if got := parseLSN(in); got != want {
			t.Errorf("parseLSN(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestTheCallValidatesItsBody(t *testing.T) {
	a, _ := moveSyncAgent(t)
	for _, body := range []string{``, `{}`, `{"group":3,"server":"s1","instance":101,"action":"drop"}`, `{"group":3,"server":"","instance":101,"action":"state"}`, `{"group":3,"server":"s1","instance":0,"action":"state"}`} {
		if _, err := a.HandleCall(t.Context(), CallMoveSync, []byte(body)); err == nil {
			t.Errorf("body %q was accepted", body)
		}
	}
	if res, err := a.HandleCall(t.Context(), CallMoveSync, []byte(`{"group":3,"server":"s1","instance":101,"action":"state"}`)); err != nil || !res.(wire.WalSyncAnswer).Found {
		t.Fatalf("a valid body: %v %v", res, err)
	}
}

// A released standby is not planned for the list, except in a frozen group; a server declared gone is not planned either.
func TestAReleasedStandbyIsNotPlannedForTheListExceptInAFrozenGroup(t *testing.T) {
	a, _ := moveSyncAgent(t)
	e := Entry{ID: 9, Group: 3, Server: "s1"}
	if !a.plannedForList(e, nil, false) {
		t.Fatal("a standby that is neither released nor gone is planned")
	}
	a.Release(9, time.Minute)
	if a.plannedForList(e, nil, false) {
		t.Fatal("a released standby must not be planned")
	}
	if !a.plannedForList(e, nil, true) {
		t.Fatal("a frozen group keeps its list: a release does not apply")
	}
	a.Restore(9)
	if !a.plannedForList(e, nil, false) {
		t.Fatal("a restored standby is planned again")
	}
	if a.plannedForList(e, map[string]bool{"s1": true}, false) {
		t.Fatal("a standby of a server declared gone is not planned")
	}
}

// A base backup from a primary that is moving its WAL is refused with the code of the guard; the leader repeats the creation when the move has ended.
func TestABaseBackupFromAMovingPrimaryIsRefused(t *testing.T) {
	a := &Agent{MovingSource: func(context.Context, Entry) error {
		return fmt.Errorf("%w: the primary is moving its WAL", instance.ErrWalMoveInProgress)
	}}
	err := a.refuseMovingSource(t.Context(), Entry{Group: 3})
	var ce *internalapi.CallError
	if !errors.As(mapErr(err), &ce) || ce.Status != http.StatusConflict || ce.Code != "wal_move_in_progress" {
		t.Fatalf("mapped: %v", mapErr(err))
	}
	a.MovingSource = func(context.Context, Entry) error { return nil }
	if err := a.refuseMovingSource(t.Context(), Entry{Group: 3}); err != nil {
		t.Fatalf("a primary that is not moving was refused: %v", err)
	}
}
