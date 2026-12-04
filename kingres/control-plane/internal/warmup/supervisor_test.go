// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// A clock that only Sleep moves, a gate that answers from a script, and a slicer that answers from a script.
type fake struct {
	now      time.Time
	slept    time.Duration
	gate     []Decision // the answers in turn; the last one stays
	gateN    int
	slices   []wire.WarmSliceResponse
	sliceErr []error
	sliceN   int
	reqs     []wire.WarmSliceRequest
	stops    []wire.WarmStopRequest
}

func newFake() *fake { return &fake{now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)} }

func (f *fake) settings() Settings {
	s := Default()
	s.Enabled = true
	s.Manual.Enabled = true
	return s
}

func (f *fake) Check(_ context.Context, _ Target) Decision {
	d := Decision{Proceed: true}
	if len(f.gate) > 0 {
		i := min(f.gateN, len(f.gate)-1)
		d = f.gate[i]
		f.gateN++
	}
	d.Settings = f.settings()
	return d
}

func (f *fake) Slice(_ context.Context, _ string, req wire.WarmSliceRequest) (wire.WarmSliceResponse, error) {
	f.reqs = append(f.reqs, req)
	i := f.sliceN
	f.sliceN++
	if i < len(f.sliceErr) && f.sliceErr[i] != nil {
		return wire.WarmSliceResponse{}, f.sliceErr[i]
	}
	if i >= len(f.slices) {
		return wire.WarmSliceResponse{Outcome: "done"}, nil
	}
	return f.slices[i], nil
}

func (f *fake) Stop(_ context.Context, _ string, req wire.WarmStopRequest) error {
	f.stops = append(f.stops, req)
	return nil
}

func (f *fake) sv() *Supervisor {
	return &Supervisor{Gate: f, Slicer: f, Now: func() time.Time { return f.now },
		Sleep: func(_ context.Context, d time.Duration) { f.now = f.now.Add(d); f.slept += d }}
}

func job(ids ...int64) Job {
	j := Job{Server: "s1", InstanceID: 1, Port: 5432, Role: "primary", Token: "run:1", RunID: 1, Part: PartManual}
	for _, id := range ids {
		j.Pending = append(j.Pending, Pending{ID: id, Database: "d", Schema: "public", Table: "t"})
	}
	return j
}

func TestWorkGoesOnFromTheCursorAndDropsTheFinishedPolicies(t *testing.T) {
	f := newFake()
	f.slices = []wire.WarmSliceResponse{
		{Outcome: "gaveWay", PolicyID: 2, Cursor: wire.WarmCursor{PolicyID: 2, Ordinal: 3, Block: 77}, Chunks: 4, BlocksPassed: 400},
		{Outcome: "done", Chunks: 2, BlocksPassed: 100},
	}
	var reports []SliceReport
	o := f.sv().Work(context.Background(), job(1, 2, 3), Callbacks{OnSlice: func(_ context.Context, r SliceReport) error { reports = append(reports, r); return nil }})
	if o.State != WorkDone || len(o.Pending) != 0 {
		t.Fatalf("outcome %+v", o)
	}
	if len(f.reqs) != 2 || len(f.reqs[0].Databases[0].Policies) != 3 || f.reqs[0].Cursor != nil {
		t.Fatalf("first request %+v", f.reqs[0])
	}
	// Policy 1 was finished, policy 2 stopped at its cursor, policy 3 is untouched: the second slice starts at policy 2 with that cursor.
	r2 := f.reqs[1]
	if len(r2.Databases[0].Policies) != 2 || r2.Databases[0].Policies[0].PolicyID != 2 || r2.Cursor == nil || r2.Cursor.Ordinal != 3 || r2.Cursor.Block != 77 {
		t.Fatalf("second request %+v", r2)
	}
	if len(reports) != 2 || len(reports[0].Pending) != 2 || reports[0].Resp.BlocksPassed != 400 {
		t.Fatalf("reports %+v", reports)
	}
	if r2.DeadlineMillis != 1000 || r2.Limits.ReadLimitBytesPerSecond != 64<<20 || r2.Limits.ChunkBlocks != 1024 || r2.Limits.LockTimeoutMs != 100 || r2.Limits.MaxReplayDelayMillis != 200 {
		t.Errorf("limits %+v deadline %d", r2.Limits, r2.DeadlineMillis)
	}
}

func TestTheServersReadLimitOverrideIsSent(t *testing.T) {
	f := newFake()
	j := job(1)
	j.ReadLimitMegabytes = 8
	f.sv().Work(context.Background(), j, Callbacks{})
	if f.reqs[0].Limits.ReadLimitBytesPerSecond != 8<<20 {
		t.Errorf("limit %d", f.reqs[0].Limits.ReadLimitBytesPerSecond)
	}
}

// Rule 5: a refused lock parks the whole table with a doubling back-off, the loop goes on with the others, and five refusals in a row skip it.
func TestALockedTableIsParkedBackedOffAndSkippedAfterFive(t *testing.T) {
	f := newFake()
	locked := func(id int64) wire.WarmSliceResponse {
		return wire.WarmSliceResponse{Outcome: "locked", PolicyID: id, Cursor: wire.WarmCursor{PolicyID: id, Ordinal: 1, Block: 10}, Chunks: 1, ChunksLocked: 1}
	}
	f.slices = []wire.WarmSliceResponse{locked(1), {Outcome: "done"}}
	o := f.sv().Work(context.Background(), job(1, 2), Callbacks{})
	// The first slice stops in policy 1 (locked); the second slice is for policy 2 alone, and finishes it. Then only the parked policy is left: the loop
	// waits for the end of its back-off (1 s) and tries it again, with its cursor.
	if o.State != WorkDone {
		t.Fatalf("outcome %+v", o)
	}
	if len(f.reqs) < 3 || len(f.reqs[1].Databases[0].Policies) != 1 || f.reqs[1].Databases[0].Policies[0].PolicyID != 2 {
		t.Fatalf("requests %+v", f.reqs)
	}
	if last := f.reqs[2]; last.Databases[0].Policies[0].PolicyID != 1 || last.Cursor == nil || last.Cursor.Block != 10 {
		t.Fatalf("the parked policy comes back with its cursor: %+v", last)
	}
	if f.slept < time.Second {
		t.Errorf("the back-off was not waited for: %v", f.slept)
	}

	// Five refusals in a row: skipped for the rest of the pass and counted; the back-offs double (1, 2, 4, 8 s).
	f = newFake()
	f.slices = []wire.WarmSliceResponse{locked(1), locked(1), locked(1), locked(1), locked(1)}
	o = f.sv().Work(context.Background(), job(1), Callbacks{})
	if o.State != WorkDone || o.SkippedLocked != 1 || f.sliceN != 5 {
		t.Fatalf("outcome %+v after %d slices", o, f.sliceN)
	}
	if f.slept < 15*time.Second || f.slept > 16*time.Second+5*time.Second {
		t.Errorf("back-offs 1+2+4+8 s: slept %v", f.slept)
	}
}

func TestAWaitReportsItsReasonAndSendsNoSlice(t *testing.T) {
	f := newFake()
	f.gate = []Decision{{Reason: "task:rebalance"}, {Reason: "task:rebalance"}, {Reason: "outsideTheHours"}, {Proceed: true}}
	var reasons []string
	o := f.sv().Work(context.Background(), job(1), Callbacks{OnWait: func(_ context.Context, r string) { reasons = append(reasons, r) }})
	if o.State != WorkDone || f.sliceN != 1 {
		t.Fatalf("outcome %+v slices %d", o, f.sliceN)
	}
	want := []string{"task:rebalance", "outsideTheHours", ""}
	if len(reasons) != len(want) {
		t.Fatalf("reasons %v", reasons)
	}
	for i := range want {
		if reasons[i] != want[i] {
			t.Errorf("reason %d: %q want %q", i, reasons[i], want[i])
		}
	}
	if f.slept != 3*time.Second {
		t.Errorf("slept %v", f.slept)
	}
}

// After maxWaitMinutes of one reason the instance is skipped; a run's own pause and the pause of all warming do not run that clock.
func TestTheWaitIsBoundedExceptForAPause(t *testing.T) {
	f := newFake()
	f.gate = []Decision{{Reason: "task:rebalance"}}
	o := f.sv().Work(context.Background(), job(1), Callbacks{})
	if o.State != WorkSkipped || o.Reason != "task:rebalance" || f.sliceN != 0 {
		t.Fatalf("outcome %+v", o)
	}
	if f.slept < 30*time.Minute || f.slept > 31*time.Minute {
		t.Errorf("skipped after %v, limits.maxWaitMinutes is 30", f.slept)
	}
	for _, r := range []string{ReasonRunPaused, ReasonPausedAll} {
		f = newFake()
		f.gate = make([]Decision, 0)
		for i := 0; i < 120*60; i++ { // two hours of one-second polls
			f.gate = append(f.gate, Decision{Reason: r})
		}
		f.gate = append(f.gate, Decision{Proceed: true})
		o = f.sv().Work(context.Background(), job(1), Callbacks{})
		if o.State != WorkDone {
			t.Fatalf("%s: a pause is bounded by its own limit, not by maxWaitMinutes: %+v", r, o)
		}
	}
}

func TestACancelDecisionEndsTheWorkAtOnce(t *testing.T) {
	f := newFake()
	f.gate = []Decision{{Cancel: true, Reason: ReasonSwitchedOff}}
	o := f.sv().Work(context.Background(), job(1), Callbacks{})
	if o.State != WorkCanceled || o.Reason != ReasonSwitchedOff || f.sliceN != 0 {
		t.Fatalf("outcome %+v", o)
	}
}

func TestACeilingHalvesTheChunkDownToTheFloor(t *testing.T) {
	f := newFake()
	to := wire.WarmSliceResponse{Outcome: "timeout", PolicyID: 1, Cursor: wire.WarmCursor{PolicyID: 1, Block: 5}, Chunks: 1, ChunksTimeout: 1}
	f.slices = []wire.WarmSliceResponse{to, to, to, to, to, to, to, {Outcome: "done"}}
	f.sv().Work(context.Background(), job(1), Callbacks{})
	got := []int64{}
	for _, r := range f.reqs {
		got = append(got, r.Limits.ChunkBlocks)
	}
	want := []int64{1024, 512, 256, 128, 64, 32, 32, 32}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("chunk blocks %v want %v", got, want)
		}
	}
}

func TestTheServerGivingWayKeepsTheCursorAndRecordsNothing(t *testing.T) {
	f := newFake()
	f.slices = []wire.WarmSliceResponse{{Outcome: "gaveWay", Stop: "bucketMove", Cursor: wire.WarmCursor{}}, {Outcome: "done"}}
	n := 0
	var reasons []string
	o := f.sv().Work(context.Background(), job(1), Callbacks{OnSlice: func(context.Context, SliceReport) error { n++; return nil }, OnWait: func(_ context.Context, r string) { reasons = append(reasons, r) }})
	if o.State != WorkDone || n != 1 || len(reasons) != 2 || reasons[0] != "bucketMove" {
		t.Fatalf("outcome %+v recorded %d reasons %v", o, n, reasons)
	}
}

func TestAPolicyThatCannotBeWarmedIsDroppedWithItsCodeAndTheOthersGoOn(t *testing.T) {
	f := newFake()
	f.slices = []wire.WarmSliceResponse{{Outcome: "failed", Code: "table_not_warmable", PolicyID: 1}, {Outcome: "done"}}
	o := f.sv().Work(context.Background(), job(1, 2), Callbacks{})
	if o.State != WorkFailed || o.Code != "table_not_warmable" {
		t.Fatalf("outcome %+v", o)
	}
	if len(f.reqs) != 2 || len(f.reqs[1].Databases[0].Policies) != 1 || f.reqs[1].Databases[0].Policies[0].PolicyID != 2 {
		t.Fatalf("the other policy was not worked: %+v", f.reqs)
	}
}

func TestTwoFailedSlicesInARowEndTheInstance(t *testing.T) {
	f := newFake()
	bad := wire.WarmSliceResponse{Outcome: "failed", Code: "failed", PolicyID: 1}
	f.slices = []wire.WarmSliceResponse{bad, bad, {Outcome: "done"}}
	o := f.sv().Work(context.Background(), job(1), Callbacks{})
	if o.State != WorkFailed || o.Code != "failed" || f.sliceN != 2 {
		t.Fatalf("outcome %+v after %d slices", o, f.sliceN)
	}
	// One failure is retried (the connection is opened again).
	f = newFake()
	f.slices = []wire.WarmSliceResponse{bad, {Outcome: "done"}}
	if o = f.sv().Work(context.Background(), job(1), Callbacks{}); o.State != WorkDone {
		t.Fatalf("one failure: %+v", o)
	}
}

func TestAnUnreachableServerIsAWaitNotAFailure(t *testing.T) {
	f := newFake()
	f.sliceErr = []error{errors.New("down"), errors.New("down"), nil}
	var reasons []string
	o := f.sv().Work(context.Background(), job(1), Callbacks{OnWait: func(_ context.Context, r string) { reasons = append(reasons, r) }})
	if o.State != WorkDone || len(reasons) < 2 || reasons[0] != "serverUnreachable" {
		t.Fatalf("outcome %+v reasons %v", o, reasons)
	}
}

func TestABusyInstanceWaitsAndAChangedPlanIsRetriedAFewTimes(t *testing.T) {
	f := newFake()
	f.slices = []wire.WarmSliceResponse{{Code: "warmup_busy", Outcome: "failed"}, {Outcome: "done"}}
	if o := f.sv().Work(context.Background(), job(1), Callbacks{}); o.State != WorkDone || f.sliceN != 2 {
		t.Fatalf("busy: %+v", o)
	}
	f = newFake()
	ch := wire.WarmSliceResponse{Outcome: "changed", PolicyID: 1, Cursor: wire.WarmCursor{PolicyID: 1, Ordinal: 2}}
	f.slices = []wire.WarmSliceResponse{ch, ch, ch, ch, ch, ch, ch}
	o := f.sv().Work(context.Background(), job(1), Callbacks{})
	if o.State != WorkFailed || o.Code != "plan_unstable" {
		t.Fatalf("a plan that never settles: %+v", o)
	}
}

func TestACanceledContextInterruptsAndKeepsTheList(t *testing.T) {
	f := newFake()
	ctx, cancel := context.WithCancel(context.Background())
	sv := f.sv()
	sv.Sleep = func(ctx context.Context, d time.Duration) { cancel() }
	f.gate = []Decision{{Reason: "task:rebalance"}}
	o := sv.Work(ctx, job(1, 2), Callbacks{})
	if o.State != WorkInterrupted || len(o.Pending) != 2 {
		t.Fatalf("outcome %+v", o)
	}
}

func TestARecordThatFailsEndsTheWork(t *testing.T) {
	f := newFake()
	f.slices = []wire.WarmSliceResponse{{Outcome: "gaveWay", PolicyID: 1, Cursor: wire.WarmCursor{PolicyID: 1}}}
	o := f.sv().Work(context.Background(), job(1), Callbacks{OnSlice: func(context.Context, SliceReport) error { return errors.New("no system database") }})
	if o.State != WorkFailed || o.Code != "record_failed" || o.Err == nil {
		t.Fatalf("outcome %+v", o)
	}
}

func TestPoliciesOfOneDatabaseAreGroupedInOrder(t *testing.T) {
	refs := refsOfPending([]Pending{{ID: 1, Database: "a"}, {ID: 2, Database: "a"}, {ID: 3, Database: "b"}, {ID: 4, Database: "a"}})
	if len(refs) != 3 || len(refs[0].Policies) != 2 || refs[1].Name != "b" || refs[2].Name != "a" || refs[2].Policies[0].PolicyID != 4 {
		t.Fatalf("refs %+v", refs)
	}
}
