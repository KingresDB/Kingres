// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func liveTopo() api.ReplicationTopology {
	return api.ReplicationTopology{Groups: []api.ShardGroup{
		{ID: 1, Primary: &api.ReplicationMember{ServerID: "s1"}, Slots: []api.ReplicationSlot{
			{Name: "kingres_standby_7", Type: "physical", Active: true, RetainedWalBytes: 10},
			{Name: "kingres_xfer_3_g1", Type: "logical", Active: false, RetainedWalBytes: 99},
		}},
		{ID: 2, Primary: &api.ReplicationMember{ServerID: "s2"}, Slots: []api.ReplicationSlot{{Name: "users_own", Type: "logical", Active: true}}},
		{ID: 3}, // no primary: nothing to read
		{ID: 4, Primary: &api.ReplicationMember{ServerID: "s1"}, Slots: []api.ReplicationSlot{{Name: "kingres_xfer_3_g4", Type: "logical"}}},
	}}
}

func readersOver(topo api.ReplicationTopology, sbs []ha.Standby) *liveReaders {
	return &liveReaders{
		topology: func(context.Context) (api.ReplicationTopology, error) { return topo, nil },
		standbys: func(context.Context) ([]ha.Standby, error) { return sbs, nil },
	}
}

func TestTheSlotsComeFromTheTopologyOfThePrimaries(t *testing.T) {
	got, err := readersOver(liveTopo(), nil).Slots(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []livetransfer.SlotInfo{
		{Server: "s1", Name: "kingres_standby_7", Group: 1, Active: true, RetainedBytes: 10},
		{Server: "s1", Name: "kingres_xfer_3_g1", Group: 1, Logical: true, RetainedBytes: 99},
		{Server: "s2", Name: "users_own", Group: 2, Logical: true, Active: true},
		{Server: "s1", Name: "kingres_xfer_3_g4", Group: 4, Logical: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("slots %+v\nwant %+v", got, want)
	}
}

func TestOnlyAStandbyThatRunsOrStreamsNeedsItsSlot(t *testing.T) {
	sbs := []ha.Standby{
		{ID: 7, Group: 1, State: "running"},
		{ID: 8, Group: 2, Streaming: true},
		{ID: 9, Group: 1, State: "creating"}, // not made yet
		{ID: 10, Group: 3, State: "running"}, // its group has no primary now
	}
	got, err := readersOver(liveTopo(), sbs).RequiredSlots(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []livetransfer.SlotRef{{Server: "s1", Name: "kingres_standby_7"}, {Server: "s2", Name: "kingres_standby_8"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("required %+v, want %+v", got, want)
	}
}

func TestAReaderThatFailsFailsTheCall(t *testing.T) {
	r := &liveReaders{topology: func(context.Context) (api.ReplicationTopology, error) {
		return api.ReplicationTopology{}, errors.New("down")
	},
		standbys: func(context.Context) ([]ha.Standby, error) { return nil, nil }}
	if _, err := r.Slots(context.Background()); err == nil {
		t.Error("Slots hid the error")
	}
	if _, err := r.RequiredSlots(context.Background()); err == nil {
		t.Error("RequiredSlots hid the error")
	}
	if err := r.DropSlot(context.Background(), "s1", "x"); err == nil {
		t.Error("DropSlot hid the error")
	}
}

func TestADropFindsTheGroupThatHoldsTheSlotAndNothingElse(t *testing.T) {
	topo := liveTopo()
	if g, ok := groupOfSlot(topo, "s1", "kingres_xfer_3_g4"); !ok || g != 4 {
		t.Errorf("%d %v", g, ok)
	}
	if g, ok := groupOfSlot(topo, "s1", "kingres_xfer_3_g1"); !ok || g != 1 {
		t.Errorf("%d %v", g, ok)
	}
	if _, ok := groupOfSlot(topo, "s2", "kingres_xfer_3_g1"); ok {
		t.Error("a slot of another server was found")
	}
	if _, ok := groupOfSlot(topo, "s1", "not_there"); ok {
		t.Error("a slot that is not listed was found")
	}
	// the keeper only drops what it has just seen: a slot that is not in the topology is refused before any connection is made
	r := readersOver(topo, nil)
	r.dial = nil // a dial would panic
	if err := r.DropSlot(context.Background(), "s1", "not_there"); err == nil {
		t.Error("an unknown slot was dropped")
	}
}

func TestTheUnmeasuredReadersSayNothing(t *testing.T) {
	r := readersOver(api.ReplicationTopology{}, nil)
	if ch, err := r.StructureChanged(context.Background(), 1); ch != nil || err != nil {
		t.Errorf("%v %v", ch, err)
	}
	if h, err := r.HintStale(context.Background(), 1); h || err != nil {
		t.Errorf("%v %v", h, err)
	}
	if u, err := r.UnsealedServers(context.Background()); u != nil || err != nil {
		t.Errorf("%v %v", u, err)
	}
}

func TestTheTopologyIsReadOncePerPeriod(t *testing.T) {
	calls := 0
	read := func(context.Context) (api.ReplicationTopology, error) { calls++; return liveTopo(), nil }
	f := cachedTopology(read, 50*time.Millisecond)
	for i := 0; i < 5; i++ {
		if _, err := f(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Errorf("%d reads inside one period", calls)
	}
	time.Sleep(70 * time.Millisecond)
	_, _ = f(context.Background())
	if calls != 2 {
		t.Errorf("%d reads after the period", calls)
	}
	// a failed read is not cached
	fail := true
	g := cachedTopology(func(context.Context) (api.ReplicationTopology, error) {
		if fail {
			return api.ReplicationTopology{}, errors.New("x")
		}
		return liveTopo(), nil
	}, time.Hour)
	if _, err := g(context.Background()); err == nil {
		t.Fatal("no error")
	}
	fail = false
	if _, err := g(context.Background()); err != nil {
		t.Errorf("the failure was cached: %v", err)
	}
}

type keeperStoreFake struct {
	set  api.LiveTransferSettings
	rows []livetransfer.TransferRow
	err  error
}

func (k keeperStoreFake) Settings(context.Context) (api.LiveTransferSettings, error) {
	return k.set, k.err
}
func (k keeperStoreFake) Transfers(context.Context) ([]livetransfer.TransferRow, error) {
	return k.rows, nil
}
func (keeperStoreFake) Objects(context.Context, int64) ([]livetransfer.Object, error) {
	return nil, nil
}
func (keeperStoreFake) Connections(context.Context) ([]livetransfer.ConnectionFacts, error) {
	return nil, nil
}
func (keeperStoreFake) Break(context.Context, int64, string) error { return nil }

func TestTheKeeperJobRunsWhileTheSwitchIsOnOrATransferIsActive(t *testing.T) {
	on := keeperStoreFake{set: api.LiveTransferSettings{Enabled: true}}
	off := keeperStoreFake{}
	active := keeperStoreFake{rows: []livetransfer.TransferRow{{ID: 1, State: livetransfer.StateStreaming}}}
	for name, c := range map[string]struct {
		s    keeperStoreFake
		want bool
	}{"on": {on, true}, "off": {off, false}, "off with a transfer": {active, true}} {
		got, err := liveKeeperWanted(context.Background(), c.s)
		if err != nil || got != c.want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if _, err := liveKeeperWanted(context.Background(), keeperStoreFake{err: errors.New("unreadable")}); err == nil {
		t.Error("a gate that cannot be read must say so (the scheduler then starts the job)")
	}
}

func TestTheCutsSurviveTheRoundTripAndAnEmptyValueIsAnError(t *testing.T) {
	got, err := parseCuts([]byte(`{"0": "0/16B3748", "3": "1/2A"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].String() != "0/16B3748" || got[3].String() != "1/2A" {
		t.Errorf("%v", got)
	}
	var keys []int
	for k := range got {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	if !reflect.DeepEqual(keys, []int{0, 3}) {
		t.Errorf("%v", keys)
	}
	for _, bad := range []string{"", "null", "{}", `{"x": "0/1"}`, `{"1": "zz"}`, "[1]"} {
		if _, err := parseCuts([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestTheStepsOfAPushSayThatTheirMappingIsNotBuilt(t *testing.T) {
	_, err := (liveFactory{}).Open(context.Background(), 1)
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.UnsupportedOp {
		t.Errorf("%v", err)
	}
}

// A transfer that was abandoned while paused is not remembered for ever: a pass that no longer finds it paused drops its reason.
func TestPauseWatchPrunesTransfersThatAreGone(t *testing.T) {
	w := &pauseWatch{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	w.begin()
	w.notOpen(log, 1, errors.New("no key"))
	w.notOpen(log, 2, errors.New("no key"))
	w.prune()
	if len(w.seen) != 2 {
		t.Fatalf("seen = %v", w.seen)
	}
	w.begin()
	w.notOpen(log, 2, errors.New("no key")) // transfer 1 was abandoned and is not listed any more
	w.prune()
	if _, ok := w.seen[1]; ok || len(w.seen) != 1 {
		t.Fatalf("seen = %v, want only transfer 2", w.seen)
	}
}
