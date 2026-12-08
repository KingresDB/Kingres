// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

type kStore struct {
	set     api.LiveTransferSettings
	rows    []livetransfer.TransferRow
	objects map[int64][]livetransfer.Object
	conns   []livetransfer.ConnectionFacts
	broken  map[int64]string
	failOn  string
}

func (s *kStore) Settings(context.Context) (api.LiveTransferSettings, error) { return s.set, nil }
func (s *kStore) Transfers(context.Context) ([]livetransfer.TransferRow, error) {
	if s.failOn == "transfers" {
		return nil, errors.New("down")
	}
	return s.rows, nil
}
func (s *kStore) Objects(_ context.Context, id int64) ([]livetransfer.Object, error) {
	return s.objects[id], nil
}
func (s *kStore) Connections(context.Context) ([]livetransfer.ConnectionFacts, error) {
	return s.conns, nil
}
func (s *kStore) Break(_ context.Context, id int64, code string) error {
	if s.broken == nil {
		s.broken = map[int64]string{}
	}
	s.broken[id] = code
	return nil
}

type kGroups struct {
	slots    []livetransfer.SlotInfo
	headroom []livetransfer.HeadroomFacts
	lag      map[int64]map[int]float64
	changed  map[int64][]livetransfer.TableRef
	hint     map[int64]bool
	dropped  []livetransfer.SlotRef
	failDrop bool
	failSlot bool
	failRead map[int64]bool // transfers whose structure and hint readings fail
}

func (g *kGroups) Slots(context.Context) ([]livetransfer.SlotInfo, error) {
	if g.failSlot {
		return nil, errors.New("group down")
	}
	return g.slots, nil
}
func (g *kGroups) Headroom(context.Context) ([]livetransfer.HeadroomFacts, error) {
	return g.headroom, nil
}
func (g *kGroups) Lag(_ context.Context, id int64) (map[int]float64, error) { return g.lag[id], nil }
func (g *kGroups) StructureChanged(_ context.Context, id int64) ([]livetransfer.TableRef, error) {
	if g.failRead[id] {
		return nil, errors.New("pg_dump waits")
	}
	return g.changed[id], nil
}
func (g *kGroups) HintStale(_ context.Context, id int64) (bool, error) {
	if g.failRead[id] {
		return false, errors.New("no primary")
	}
	return g.hint[id], nil
}
func (g *kGroups) DropSlot(_ context.Context, server, name string) error {
	if g.failDrop {
		return errors.New("cannot drop")
	}
	g.dropped = append(g.dropped, livetransfer.SlotRef{Server: server, Name: name})
	return nil
}

type kNeeds struct{ refs []livetransfer.SlotRef }

func (n kNeeds) RequiredSlots(context.Context) ([]livetransfer.SlotRef, error) { return n.refs, nil }

type kServers struct{ unsealed []string }

func (s kServers) UnsealedServers(context.Context) ([]string, error) { return s.unsealed, nil }

type kJanitor struct {
	left  map[int64]int
	calls int
}

func (j *kJanitor) Pass(_ context.Context, id int64) (int, error) {
	j.calls++
	return j.left[id], nil
}

type kSink struct{ open map[string]string }

func (s *kSink) Raise(_ context.Context, kind, sev, subject, _ string) error {
	s.open[kind+"|"+subject] = sev
	return nil
}
func (s *kSink) Clear(_ context.Context, kind, subject string) error {
	delete(s.open, kind+"|"+subject)
	return nil
}
func (s *kSink) Open(_ context.Context, kinds []string) ([]livetransfer.OpenAlert, error) {
	var out []livetransfer.OpenAlert
	for k := range s.open {
		for _, want := range kinds {
			if len(k) > len(want) && k[:len(want)] == want && k[len(want)] == '|' {
				out = append(out, livetransfer.OpenAlert{Kind: want, Subject: k[len(want)+1:]})
			}
		}
	}
	return out, nil
}

type keeperRig struct {
	store *kStore
	grp   *kGroups
	needs *kNeeds
	srv   *kServers
	jan   *kJanitor
	sink  *kSink
	clock time.Time
	k     *livetransfer.Keeper
}

func newKeeper() *keeperRig {
	r := &keeperRig{
		store: &kStore{set: livetransfer.Defaults(), objects: map[int64][]livetransfer.Object{}},
		grp:   &kGroups{lag: map[int64]map[int]float64{}, changed: map[int64][]livetransfer.TableRef{}, hint: map[int64]bool{}},
		needs: &kNeeds{}, srv: &kServers{}, jan: &kJanitor{left: map[int64]int{}}, sink: &kSink{open: map[string]string{}},
		clock: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
	}
	r.store.set.Enabled = true
	r.store.set.MaxRetainedWalBytes = 1000
	r.k = &livetransfer.Keeper{Store: r.store, Groups: r.grp, Needs: r.needs, Servers: r.srv, Janitor: r.jan, Sink: r.sink, Now: func() time.Time { return r.clock }}
	return r
}

func (r *keeperRig) streaming(id int64, group int, slot string) {
	r.store.rows = append(r.store.rows, livetransfer.TransferRow{ID: id, State: livetransfer.StateStreaming, StateSince: r.clock.Add(-time.Hour), CreatedAt: r.clock.Add(-time.Hour)})
	r.store.objects[id] = []livetransfer.Object{{Side: "source", Kind: "slot", Name: slot, Group: group, State: "created"}}
}

func TestAHealthyPassOpensNothing(t *testing.T) {
	r := newKeeper()
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.grp.slots = []livetransfer.SlotInfo{{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true, Active: true, RetainedBytes: 10}}
	res, err := r.k.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conditions) != 0 || len(res.Dropped) != 0 || len(res.Broken) != 0 || len(r.sink.open) != 0 {
		t.Errorf("%+v %v", res, r.sink.open)
	}
}

func TestTheCapDropsTheSlotAndBreaksTheTransfer(t *testing.T) {
	r := newKeeper()
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.grp.slots = []livetransfer.SlotInfo{{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true, Active: true, RetainedBytes: 1000}}
	res, err := r.k.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.grp.dropped) != 1 || r.store.broken[1] != livetransfer.CodeRetentionCap || len(res.Dropped) != 1 || res.Dropped[0].Code != livetransfer.CodeRetentionCap {
		t.Errorf("dropped %v broken %v res %+v", r.grp.dropped, r.store.broken, res)
	}
	if r.sink.open["liveTransferBroken|transfer:1"] != "critical" || r.sink.open["liveTransferSlotBehind|transfer:1|group:2"] != "critical" {
		t.Errorf("alerts %v", r.sink.open)
	}
}

func TestAHalfFullSlotOnlyWarns(t *testing.T) {
	r := newKeeper()
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.grp.slots = []livetransfer.SlotInfo{{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true, Active: true, RetainedBytes: 500}}
	if _, err := r.k.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.grp.dropped) != 0 || len(r.store.broken) != 0 || r.sink.open["liveTransferSlotBehind|transfer:1|group:2"] != "warning" {
		t.Errorf("dropped %v broken %v alerts %v", r.grp.dropped, r.store.broken, r.sink.open)
	}
}

func TestTheTablesyncSlotsCountUnderTheSameCap(t *testing.T) {
	r := newKeeper()
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.store.objects[1] = append(r.store.objects[1], livetransfer.Object{Side: "target", Kind: "subscription", Name: "sub", Group: 2, OID: 16500, State: "created"})
	r.grp.slots = []livetransfer.SlotInfo{
		{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true, Active: true, RetainedBytes: 10},
		{Server: "s1", Name: "pg_16500_sync_16384_7123456789012345678", Group: 2, Logical: true, Active: false, RetainedBytes: 2000},
	}
	if _, err := r.k.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.grp.dropped) != 1 || r.grp.dropped[0].Name != "pg_16500_sync_16384_7123456789012345678" || r.store.broken[1] != livetransfer.CodeRetentionCap {
		t.Errorf("dropped %v broken %v", r.grp.dropped, r.store.broken)
	}
}

func TestATargetThatNeverConnectsLosesTheSlot(t *testing.T) {
	r := newKeeper()
	r.store.set.MaxIdleSlotMinutes = 60
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.store.rows[0].State = livetransfer.StateWaitingTarget
	r.grp.slots = []livetransfer.SlotInfo{{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true, IdleSince: r.clock.Add(-61 * time.Minute)}}
	if _, err := r.k.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.grp.dropped) != 1 || r.store.broken[1] != livetransfer.CodeTargetNeverCame {
		t.Errorf("dropped %v broken %v", r.grp.dropped, r.store.broken)
	}
}

func TestALostSlotBreaksALiveTransferAndIsNotMadeAgain(t *testing.T) {
	r := newKeeper()
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.grp.slots = nil
	if _, err := r.k.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.store.broken[1] != livetransfer.CodeSlotLost || len(r.grp.dropped) != 0 {
		t.Errorf("broken %v dropped %v", r.store.broken, r.grp.dropped)
	}
}

func TestAFailedDropLeavesTheTransferForTheNextPass(t *testing.T) {
	r := newKeeper()
	r.grp.failDrop = true
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.grp.slots = []livetransfer.SlotInfo{{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true, Active: true, RetainedBytes: 5000}}
	if _, err := r.k.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.store.broken) != 0 {
		t.Errorf("a transfer was broken although its slot is still there: %v", r.store.broken)
	}
	if r.sink.open["liveTransferSlotBehind|transfer:1|group:2"] != "critical" {
		t.Errorf("the slot that still holds WAL must be alerted: %v", r.sink.open)
	}
}

func TestTheClusterSlotsAndTheSlotsOfNobody(t *testing.T) {
	r := newKeeper()
	r.needs.refs = []livetransfer.SlotRef{{Server: "s1", Name: "standby_2"}, {Server: "s1", Name: "standby_3"}}
	r.store.set.SlotGraceSeconds = 300
	r.grp.slots = []livetransfer.SlotInfo{
		{Server: "s1", Name: "standby_2"},
		{Server: "s1", Name: "ks_move_9", Logical: true},
		{Server: "s1", Name: "users_own", Logical: true, RetainedBytes: 5000},
		{Server: "s1", Name: "pg_99999_sync_1_2", Logical: true},
	}
	r.grp.headroom = []livetransfer.HeadroomFacts{{Server: "s1", FreeSlots: 0, FreeSenders: 1, NeedSlots: 2, NeedSenders: 2}}
	r.srv.unsealed = []string{"s2"}
	ctx := context.Background()
	if _, err := r.k.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.sink.open["clusterSlotMissing|server:s1|slot:standby_3"]; ok {
		t.Error("a slot that is missing for less than the grace is not reported yet")
	}
	for _, want := range []string{"slotHeadroomLow|server:s1", "foreignSlotRetainsWal|server:s1|slot:users_own", "transferSlotUntracked|server:s1|slot:pg_99999_sync_1_2", "liveTransferSecretUnsealed|server:s2"} {
		if _, ok := r.sink.open[want]; !ok {
			t.Errorf("missing alert %s in %v", want, r.sink.open)
		}
	}
	if len(r.grp.dropped) != 0 {
		t.Errorf("a slot of nobody is never dropped: %v", r.grp.dropped)
	}
	r.clock = r.clock.Add(301 * time.Second)
	if _, err := r.k.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if r.sink.open["clusterSlotMissing|server:s1|slot:standby_3"] != "critical" {
		t.Errorf("after the grace: %v", r.sink.open)
	}
	// The slot comes back: the alert closes and the clock of the slot starts again.
	r.grp.slots = append(r.grp.slots, livetransfer.SlotInfo{Server: "s1", Name: "standby_3"})
	if _, err := r.k.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.sink.open["clusterSlotMissing|server:s1|slot:standby_3"]; ok {
		t.Errorf("the alert of a slot that is back stays open: %v", r.sink.open)
	}
}

func TestTheJanitorCountsPassesAndTheAlertComesAtThree(t *testing.T) {
	r := newKeeper()
	r.store.rows = []livetransfer.TransferRow{{ID: 4, State: livetransfer.StateFailed, Left: 2}}
	r.jan.left[4] = 2
	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		if _, err := r.k.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		_, open := r.sink.open["liveTransferCleanupLeft|transfer:4"]
		if open != (i == 3) {
			t.Errorf("pass %d: open %v", i, open)
		}
	}
	r.jan.left[4] = 0
	r.store.rows[0].Left = 2 // the record is read before the pass; the janitor now succeeds
	if _, err := r.k.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, open := r.sink.open["liveTransferCleanupLeft|transfer:4"]; open {
		t.Error("the alert stays after the janitor removed everything")
	}
}

func TestAFailedReadChangesNoAlert(t *testing.T) {
	r := newKeeper()
	r.sink.open["liveTransferBroken|transfer:7"] = "critical"
	r.grp.failSlot = true
	r.streaming(1, 2, "kingres_xfer_1_g2")
	if _, err := r.k.Pass(context.Background()); err == nil {
		t.Fatal("the failed read must be reported")
	}
	if r.sink.open["liveTransferBroken|transfer:7"] != "critical" {
		t.Error("an alert was closed by a pass that could not read the groups")
	}
	r.grp.failSlot = false
	r.store.failOn = "transfers"
	if _, err := r.k.Pass(context.Background()); err == nil {
		t.Error("the failed read of the records must be reported")
	}
}

func TestWithTheFeatureOffAndNothingRunningThePassClosesTheAlerts(t *testing.T) {
	r := newKeeper()
	r.store.set.Enabled = false
	r.sink.open["liveTransferBehind|transfer:3"] = "warning"
	r.srv.unsealed = []string{"s1"} // not read while the feature is off
	if _, err := r.k.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.sink.open) != 0 {
		t.Errorf("alerts %v", r.sink.open)
	}
}

func TestLagStructureAndHintReachTheAlerts(t *testing.T) {
	r := newKeeper()
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.grp.slots = []livetransfer.SlotInfo{{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true, Active: true}}
	r.grp.lag[1] = map[int]float64{2: 400}
	r.grp.changed[1] = []livetransfer.TableRef{{Schema: "public", Name: "t"}}
	r.grp.hint[1] = true
	if _, err := r.k.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"liveTransferBehind|transfer:1|group:2", "liveTransferStructureChanged|transfer:1|tableschema:public|tablename:t", "liveTransferConnectionHint|transfer:1"} {
		if _, ok := r.sink.open[want]; !ok {
			t.Errorf("missing %s in %v", want, r.sink.open)
		}
	}
}

func TestAnInactiveSlotIsCountedFromTheFirstPassThatSawIt(t *testing.T) {
	r := newKeeper()
	r.store.set.MaxIdleSlotMinutes = 60
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.grp.slots = []livetransfer.SlotInfo{{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true}} // the reader does not know the idle time
	ctx := context.Background()
	if _, err := r.k.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	r.clock = r.clock.Add(59 * time.Minute)
	if _, err := r.k.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.grp.dropped) != 0 {
		t.Fatalf("dropped too early: %v", r.grp.dropped)
	}
	r.clock = r.clock.Add(2 * time.Minute)
	if _, err := r.k.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.grp.dropped) != 1 || r.store.broken[1] != livetransfer.CodeTargetNeverCame {
		t.Errorf("dropped %v broken %v", r.grp.dropped, r.store.broken)
	}
}

func TestAnActiveSlotForgetsItsIdleTime(t *testing.T) {
	r := newKeeper()
	r.store.set.MaxIdleSlotMinutes = 60
	r.streaming(1, 2, "kingres_xfer_1_g2")
	ctx := context.Background()
	slot := livetransfer.SlotInfo{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true}
	r.grp.slots = []livetransfer.SlotInfo{slot}
	_, _ = r.k.Pass(ctx)
	r.clock = r.clock.Add(50 * time.Minute)
	slot.Active = true
	r.grp.slots = []livetransfer.SlotInfo{slot}
	_, _ = r.k.Pass(ctx)
	r.clock = r.clock.Add(50 * time.Minute)
	slot.Active = false
	r.grp.slots = []livetransfer.SlotInfo{slot}
	_, _ = r.k.Pass(ctx)
	if len(r.grp.dropped) != 0 {
		t.Errorf("the idle clock was not reset by the activity: %v", r.grp.dropped)
	}
}

func TestAWaitingTransferIsCountedFromTheMomentItBegan(t *testing.T) {
	r := newKeeper()
	r.store.set.MaxIdleSlotMinutes = 60
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.store.rows[0].State = livetransfer.StateWaitingTarget
	r.store.rows[0].StateSince = r.clock.Add(-61 * time.Minute) // a new leader has not seen the slot before
	r.grp.slots = []livetransfer.SlotInfo{{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true}}
	if _, err := r.k.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.grp.dropped) != 1 || r.store.broken[1] != livetransfer.CodeTargetNeverCame {
		t.Errorf("dropped %v broken %v", r.grp.dropped, r.store.broken)
	}
}

func TestTheKeeperAuditsWhatItDoesAndCountsIt(t *testing.T) {
	r := newKeeper()
	type ev struct {
		action string
		d      map[string]any
	}
	var events []ev
	r.k.Audit = func(_ context.Context, a string, d map[string]any) { events = append(events, ev{a, d}) }
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.grp.slots = []livetransfer.SlotInfo{{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true, Active: true, RetainedBytes: 2000}}
	r.store.rows = append(r.store.rows, livetransfer.TransferRow{ID: 4, State: livetransfer.StateFailed, Left: 1})
	r.jan.left[4] = 0
	if _, err := r.k.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range events {
		actions = append(actions, e.action)
		for k, v := range e.d {
			if s, ok := v.(string); ok && (k == "password" || k == "secret" || len(s) > 200) {
				t.Errorf("the event carries %s", k)
			}
		}
	}
	want := []string{"liveTransfer.slotDropped", "liveTransfer.broken", "liveTransfer.cleanup"}
	if len(actions) != 3 || actions[0] != want[0] || actions[1] != want[1] || actions[2] != want[2] {
		t.Errorf("events %v, want %v", actions, want)
	}
	var out strings.Builder
	r.k.Metrics.WriteText(&out)
	for _, line := range []string{
		"kingres_live_transfer_slots_dropped_total 1",
		"kingres_live_transfer_broken_total 1",
		"kingres_live_transfer_janitor_passes_total 1",
		"kingres_live_transfer_keeper_passes_total 1",
		"kingres_live_transfers{direction=\"out\",state=\"broken\"} 1",
		"kingres_live_transfer_retained_wal_bytes{transfer=\"1\",group=\"2\"} 2000",
	} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("missing %q in %s", line, out.String())
		}
	}
}

func TestTheMetricsAreAbsentBeforeTheFirstPassAndAFailedPassIsCounted(t *testing.T) {
	r := newKeeper()
	var out strings.Builder
	r.k.Metrics.WriteText(&out)
	if out.Len() != 0 {
		t.Errorf("series before a pass: %s", out.String())
	}
	r.grp.failSlot = true
	r.streaming(1, 2, "x")
	if _, err := r.k.Pass(context.Background()); err == nil {
		t.Fatal("no error")
	}
	r.grp.failSlot = false
	r.store.rows = nil
	if _, err := r.k.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.k.Metrics.WriteText(&out)
	if !strings.Contains(out.String(), "kingres_live_transfer_errors_total 1") {
		t.Errorf("%s", out.String())
	}
}

// A structure or hint reading that fails for one transfer is not measured for it and costs the other transfers nothing: the retention cap of the second still
// drops its slot and the alerts of the pass are still set (review N3).
func TestAFailingStructureReadingOfOneTransferDoesNotEndThePass(t *testing.T) {
	r := newKeeper()
	r.streaming(1, 2, "kingres_xfer_1_g2")
	r.streaming(2, 2, "kingres_xfer_2_g2")
	r.store.set.MaxRetainedWalBytes = 1000
	r.grp.slots = []livetransfer.SlotInfo{
		{Server: "s1", Name: "kingres_xfer_1_g2", Group: 2, Logical: true, Active: true},
		{Server: "s1", Name: "kingres_xfer_2_g2", Group: 2, Logical: true, Active: true, RetainedBytes: 5000},
	}
	r.grp.failRead = map[int64]bool{1: true}
	r.grp.changed[2] = []livetransfer.TableRef{{Schema: "public", Name: "t"}}
	res, err := r.k.Pass(context.Background())
	if err != nil {
		t.Fatalf("one transfer's reading ended the pass: %v", err)
	}
	if len(res.Dropped) != 1 || r.store.broken[2] == "" {
		t.Errorf("the second transfer was not looked after: %+v %v", res, r.store.broken)
	}
	if _, ok := r.sink.open["liveTransferStructureChanged|transfer:2|tableschema:public|tablename:t"]; !ok {
		t.Errorf("alerts %v", r.sink.open)
	}
}
