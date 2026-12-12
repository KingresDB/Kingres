// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// fakeKeepRecords and fakeKeepSteps stand for the records and the steps that the housekeeping of a pass uses.
type fakeKeepRecords struct {
	mu       sync.Mutex
	sums     map[int64]livetransfer.Summary
	ended    map[int64]string
	moves    []string
	noMove   bool
	purged   int
	purgeErr error
}

func (f *fakeKeepRecords) Get(_ context.Context, id int64) (livetransfer.Summary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sums[id]
	if !ok {
		return s, livetransfer.ErrNotFound
	}
	return s, nil
}

func (f *fakeKeepRecords) Move(_ context.Context, id int64, from, to, detail string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noMove {
		return false, nil
	}
	s := f.sums[id]
	if s.State != from {
		return false, nil
	}
	s.State = to
	d := detail
	s.Detail = &d
	f.sums[id] = s
	f.moves = append(f.moves, from+">"+to+":"+detail)
	return true, nil
}

func (f *fakeKeepRecords) InStates(_ context.Context, states ...string) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []int64
	for id, s := range f.sums {
		for _, st := range states {
			if s.State == st && s.Direction == "in" {
				ids = append(ids, id)
			}
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}

func (f *fakeKeepRecords) Load(_ context.Context, id int64) (liveInRecord, error) {
	return liveInRecord{ID: id}, nil
}

func (f *fakeKeepRecords) List(context.Context) ([]livetransfer.Summary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []livetransfer.Summary
	for _, s := range f.sums {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeKeepRecords) EndedWithObjects(context.Context) (map[int64]string, error) {
	return f.ended, nil
}

func (f *fakeKeepRecords) PurgeEnded(context.Context, int) (int64, error) {
	f.purged++
	return 0, f.purgeErr
}

type fakeKeepSteps struct {
	mu        sync.Mutex
	dropped   []int64
	torn      []int64
	cleaned   []int64
	failTorn  map[int64]bool
	failClean map[int64]bool
	failDrop  bool
}

func (f *fakeKeepSteps) load(_ context.Context, id int64) (liveInRecord, string, error) {
	return liveInRecord{ID: id}, "kingres_transfer_x", nil
}

func (f *fakeKeepSteps) teardownSource(_ context.Context, _ liveInRecord, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDrop {
		return errors.New("source unreachable")
	}
	f.dropped = append(f.dropped, id)
	return nil
}

func (f *fakeKeepSteps) teardown(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.torn = append(f.torn, id)
	if f.failTorn[id] {
		return errors.New("still there")
	}
	return nil
}

func (f *fakeKeepSteps) cleanFinished(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleaned = append(f.cleaned, id)
	if f.failClean[id] {
		return errors.New("still there")
	}
	return nil
}

func keepRuntime(rec *fakeKeepRecords, stp *fakeKeepSteps) *liveInRuntime {
	return &liveInRuntime{keepRec: rec, keepStp: stp, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		runs: map[int64]context.CancelFunc{}, stats: map[int64]*liveInStats{}, rulesFn: func(context.Context) error { return nil }}
}

func ptr(n int64) *int64 { return &n }

func TestCapRetentionBreaksOnlyARunningTransferOverTheCap(t *testing.T) {
	rec := &fakeKeepRecords{sums: map[int64]livetransfer.Summary{
		1: {ID: 1, Direction: "in", State: livetransfer.StateStreaming},
		2: {ID: 2, Direction: "in", State: livetransfer.StateStreaming},
		3: {ID: 3, Direction: "in", State: livetransfer.StateStreaming},
	}}
	stp := &fakeKeepSteps{}
	rt := keepRuntime(rec, stp)
	var cancelled []int64
	for _, id := range []int64{1, 2} {
		id := id
		rt.runs[id] = func() { cancelled = append(cancelled, id) }
	}
	rt.stats[1] = &liveInStats{RetainedBytes: ptr(900)} // over the cap of 800
	rt.stats[2] = &liveInStats{RetainedBytes: ptr(500)} // above the half: a warning, not a stop
	rt.stats[3] = &liveInStats{RetainedBytes: ptr(5000)}
	// 3 is not running on this leader (no run): the cap does not touch what it does not run
	rt.capRetention(context.Background(), 800)
	if len(rec.moves) != 1 || rec.moves[0] != "streaming>broken:"+livetransfer.CodeRetentionCap {
		t.Fatalf("moves %v", rec.moves)
	}
	if len(stp.dropped) != 1 || stp.dropped[0] != 1 {
		t.Errorf("the slot of 1 must be dropped, and only that one: %v", stp.dropped)
	}
	if len(cancelled) != 1 || cancelled[0] != 1 || rt.runs[1] != nil || rt.runs[2] == nil {
		t.Errorf("only the run of 1 ends: %v", cancelled)
	}
}

func TestCapRetentionLeavesAnAbandonedTransferAlone(t *testing.T) {
	rec := &fakeKeepRecords{sums: map[int64]livetransfer.Summary{1: {ID: 1, Direction: "in", State: livetransfer.StateAbandoning}}, noMove: true}
	stp := &fakeKeepSteps{}
	rt := keepRuntime(rec, stp)
	rt.runs[1] = func() { t.Error("a transfer that did not move must keep its run") }
	rt.stats[1] = &liveInStats{RetainedBytes: ptr(900)}
	rt.capRetention(context.Background(), 800)
	if len(stp.dropped) != 0 {
		t.Errorf("a slot was dropped for a transfer that did not break: %v", stp.dropped)
	}
}

func TestCapRetentionKeepsTheBrokenStateWhenTheSlotCannotBeDroppedYet(t *testing.T) {
	rec := &fakeKeepRecords{sums: map[int64]livetransfer.Summary{1: {ID: 1, Direction: "in", State: livetransfer.StateStreaming}}}
	stp := &fakeKeepSteps{failDrop: true}
	rt := keepRuntime(rec, stp)
	rt.runs[1] = func() {}
	rt.stats[1] = &liveInStats{RetainedBytes: ptr(900)}
	rt.capRetention(context.Background(), 800)
	if rec.sums[1].State != livetransfer.StateBroken {
		t.Errorf("state %s: the transfer is broken even when the source does not answer", rec.sums[1].State)
	}
}

func TestCapIdleMeasuresAPausedTransferAndBreaksItOverTheCap(t *testing.T) {
	rec := &fakeKeepRecords{sums: map[int64]livetransfer.Summary{
		1: {ID: 1, Direction: "in", State: livetransfer.StatePaused},
		2: {ID: 2, Direction: "in", State: livetransfer.StatePaused},
		3: {ID: 3, Direction: "in", State: livetransfer.StateStreaming},
	}}
	stp := &fakeKeepSteps{}
	rt := keepRuntime(rec, stp)
	reads := map[int64]int{}
	rt.retainedOf = func(_ context.Context, r liveInRecord) (int64, bool) {
		reads[r.ID]++
		if r.ID == 1 {
			return 900, true
		}
		return 100, true
	}
	rt.capIdle(context.Background(), 800, false)
	if rec.sums[1].State != livetransfer.StateBroken || rec.sums[2].State != livetransfer.StatePaused || reads[3] != 0 {
		t.Fatalf("states %v %v, reads %v", rec.sums[1].State, rec.sums[2].State, reads)
	}
	if st := rt.stats[2]; st == nil || st.RetainedBytes == nil || *st.RetainedBytes != 100 {
		t.Errorf("the measure of a paused transfer is kept for the report and the alerts: %+v", rt.stats[2])
	}
	// at most one read a minute for each transfer
	rt.capIdle(context.Background(), 800, false)
	if reads[2] != 1 {
		t.Errorf("read %d times", reads[2])
	}
	// the setting liveTransfer.paused also covers the transfers that would run
	rt.capIdle(context.Background(), 800, true)
	if reads[3] != 1 {
		t.Errorf("a streaming transfer is idle while the setting is on: %v", reads)
	}
}

func TestCapIdleSkipsATransferThatRuns(t *testing.T) {
	rec := &fakeKeepRecords{sums: map[int64]livetransfer.Summary{1: {ID: 1, Direction: "in", State: livetransfer.StatePaused}}}
	rt := keepRuntime(rec, &fakeKeepSteps{})
	rt.runs[1] = func() {}
	rt.retainedOf = func(context.Context, liveInRecord) (int64, bool) {
		t.Error("measured a transfer that runs")
		return 0, false
	}
	rt.capIdle(context.Background(), 800, false)
}

func TestJanitorRemovesWhatEndedTransfersLeftAndCountsTheFailures(t *testing.T) {
	rec := &fakeKeepRecords{sums: map[int64]livetransfer.Summary{}, ended: map[int64]string{1: livetransfer.StateAbandoned, 2: livetransfer.StateFinished, 3: livetransfer.StateFailed}}
	stp := &fakeKeepSteps{failTorn: map[int64]bool{3: true}}
	rt := keepRuntime(rec, stp)
	rt.janitor(context.Background())
	if len(stp.cleaned) != 1 || stp.cleaned[0] != 2 {
		t.Errorf("a finished transfer is cleaned, not torn down: %v", stp.cleaned)
	}
	sort.Slice(stp.torn, func(i, j int) bool { return stp.torn[i] < stp.torn[j] })
	if len(stp.torn) != 2 || stp.torn[0] != 1 || stp.torn[1] != 3 {
		t.Errorf("torn down: %v", stp.torn)
	}
	if rt.passes[3] != 1 || rt.passes[1] != 0 || rt.passes[2] != 0 {
		t.Errorf("only the failure counts: %v", rt.passes)
	}
	rt.janitor(context.Background())
	if rt.passes[3] != 2 {
		t.Errorf("a second failed pass: %v", rt.passes)
	}
	// the objects are gone: the count goes
	rec.ended = map[int64]string{}
	rt.janitor(context.Background())
	if len(rt.passes) != 0 {
		t.Errorf("the counts of a transfer with nothing left are dropped: %v", rt.passes)
	}
}

func TestKeepPurgesEndedRecordsOnlyWhenRetentionIsSet(t *testing.T) {
	rec := &fakeKeepRecords{sums: map[int64]livetransfer.Summary{}}
	rt := keepRuntime(rec, &fakeKeepSteps{})
	rt.settings = settingsOf(20<<30, 0, false)
	rt.keep(context.Background())
	if rec.purged != 0 {
		t.Error("retentionDays 0 keeps every record")
	}
	rt.settings = settingsOf(20<<30, 30, false)
	rt.keep(context.Background())
	if rec.purged != 1 {
		t.Errorf("purged %d times", rec.purged)
	}
	rec.purgeErr = errors.New("password=secret")
	rt.keep(context.Background()) // a failed purge is a warning with a code, never a stop
}

func TestFactsOfIncomingTransfersForTheAlerts(t *testing.T) {
	now := time.Now()
	rec := &fakeKeepRecords{
		sums: map[int64]livetransfer.Summary{
			1: {ID: 1, Direction: "in", State: livetransfer.StateStreaming, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Minute)},
			2: {ID: 2, Direction: "out", State: livetransfer.StateStreaming},
			3: {ID: 3, Direction: "in", State: livetransfer.StateFinished},
			4: {ID: 4, Direction: "in", State: livetransfer.StateAbandoned},
			5: {ID: 5, Direction: "in", State: livetransfer.StatePaused},
		},
		ended: map[int64]string{4: livetransfer.StateAbandoned},
	}
	rt := keepRuntime(rec, &fakeKeepSteps{})
	rt.passes = map[int64]int{4: 3}
	st := rt.statsOf(1)
	st.LagBytes, st.RetainedBytes = ptr(lagWarnBytes+1), ptr(77)
	st.BehindSince = now.Add(-90 * time.Second)
	st.Changed = []string{"public.orders"}
	// 5 is paused with a small lag: it is measured as not behind, and its retained bytes are kept
	st5 := rt.statsOf(5)
	st5.LagBytes, st5.RetainedBytes = ptr(10), ptr(5)
	st5.BehindSince = now.Add(-time.Hour)
	got := rt.Facts(context.Background())
	byID := map[int64]livetransfer.TransferFacts{}
	for _, f := range got {
		byID[f.ID] = f
	}
	if len(got) != 3 || byID[2].ID != 0 || byID[3].ID != 0 {
		t.Fatalf("an outgoing transfer, and an ended one with nothing left, are not ours: %+v", got)
	}
	f1 := byID[1]
	if f1.RetainedBytes[0] != 77 || f1.LagSeconds[0] < 89 || len(f1.StructureChanged) != 1 || f1.StructureChanged[0] != (livetransfer.TableRef{Schema: "public", Name: "orders"}) || f1.CleanupLeft != 0 {
		t.Errorf("%+v", f1)
	}
	if f4 := byID[4]; f4.CleanupLeft != 1 || f4.CleanupPassCount != 3 || f4.RetainedBytes != nil {
		t.Errorf("a transfer that ended with objects left: %+v", f4)
	}
	if f5 := byID[5]; f5.LagSeconds[0] != 0 || f5.RetainedBytes[0] != 5 || !rt.statsOf(5).BehindSince.IsZero() {
		t.Errorf("a lag under the size is not behind, and the time since it was behind is reset: %+v", f5)
	}
}

func settingsOf(max int64, days int, paused bool) func(context.Context) (api.LiveTransferSettings, error) {
	return func(context.Context) (api.LiveTransferSettings, error) {
		return api.LiveTransferSettings{MaxRetainedWalBytes: max, RetentionDays: days, Paused: paused}, nil
	}
}

// The copy of a long table holds the slot back before the stream measures anything (review H2): a copying transfer is measured whether its goroutines run or not.
func TestCapIdleMeasuresATransferThatIsCopying(t *testing.T) {
	rec := &fakeKeepRecords{sums: map[int64]livetransfer.Summary{1: {ID: 1, Direction: "in", State: livetransfer.StateCopying}}}
	stp := &fakeKeepSteps{}
	rt := keepRuntime(rec, stp)
	cancelled := false
	rt.runs[1] = func() { cancelled = true }
	rt.retainedOf = func(context.Context, liveInRecord) (int64, bool) { return 900, true }
	rt.capIdle(context.Background(), 800, false)
	if rec.sums[1].State != livetransfer.StateBroken || !cancelled || len(stp.dropped) != 1 {
		t.Errorf("state %s cancelled %v dropped %v", rec.sums[1].State, cancelled, stp.dropped)
	}
}

func TestAccessRulesAreWrittenAgainOnEveryServerNowAndThenAndAFailureIsOnlyAWarning(t *testing.T) {
	rt := keepRuntime(&fakeKeepRecords{sums: map[int64]livetransfer.Summary{}}, &fakeKeepSteps{})
	calls := 0
	var fail error
	rt.rulesFn = func(context.Context) error { calls++; return fail }
	rt.reapplyRules(context.Background())
	rt.reapplyRules(context.Background())
	if calls != 1 {
		t.Fatalf("written %d times in one pass window", calls)
	}
	rt.lastRules = time.Now().Add(-rulesEvery - time.Second)
	fail = errors.New("a server is down")
	rt.reapplyRules(context.Background())
	if calls != 2 {
		t.Errorf("not written again after the interval: %d", calls)
	}
}
