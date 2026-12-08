// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

type fakeStore struct {
	target  bool
	active  int
	rows    map[int64]livetransfer.Summary
	next    int64
	ins     []liveStartRecord
	insErr  error
	moves   []string
	moveOK  func(from, to string) bool
	recheck liveRecheck
}

func (f *fakeStore) List(context.Context) ([]livetransfer.Summary, error) { return nil, nil }
func (f *fakeStore) Get(_ context.Context, id int64) (livetransfer.Summary, error) {
	s, ok := f.rows[id]
	if !ok {
		return s, livetransfer.ErrNotFound
	}
	return s, nil
}
func (f *fakeStore) IsTarget(context.Context, int64) (bool, error) { return f.target, nil }
func (f *fakeStore) Active(context.Context) (int, error)           { return f.active, nil }
func (f *fakeStore) Insert(_ context.Context, r liveStartRecord) (int64, error) {
	if f.insErr != nil {
		return 0, f.insErr
	}
	f.next++
	f.ins = append(f.ins, r)
	if f.rows == nil {
		f.rows = map[int64]livetransfer.Summary{}
	}
	f.rows[f.next] = livetransfer.Summary{ID: f.next, State: livetransfer.StateReady, Database: r.Database}
	return f.next, nil
}
func (f *fakeStore) Move(_ context.Context, id int64, from, to, detail string) (bool, error) {
	f.moves = append(f.moves, from+">"+to+":"+detail)
	if f.moveOK != nil && !f.moveOK(from, to) {
		return false, nil
	}
	s := f.rows[id]
	if s.State != from {
		return false, nil
	}
	s.State = to
	f.rows[id] = s
	return true, nil
}
func (f *fakeStore) Recheck(context.Context, int64) (liveRecheck, error) { return f.recheck, nil }

type fakeStartWorld struct {
	c     liveCluster
	again *liveCluster // the second reading, when it differs
	reads int
	base  liveBaseline
	pin   liveBaseline
}

func (w *fakeStartWorld) Cluster(context.Context, string) (liveCluster, error) {
	w.reads++
	if w.reads > 1 && w.again != nil {
		return *w.again, nil
	}
	return w.c, nil
}
func (w *fakeStartWorld) Pinned(context.Context, string, livePin) (liveCluster, error) {
	return w.c, nil
}
func (w *fakeStartWorld) Observe(c context.Context, d string, l liveCluster) (liveBaseline, error) {
	return w.Baseline(c, d, l)
}
func (w *fakeStartWorld) Baseline(context.Context, string, liveCluster) (liveBaseline, error) {
	return w.base, nil
}

type fakeReport struct {
	rep livetransfer.Report
	err error
	got livetransfer.StartRequest
}

func (f *fakeReport) Report(_ context.Context, r livetransfer.StartRequest) (livetransfer.Report, error) {
	f.got = r
	return f.rep, f.err
}

func clusterOf(db string) liveCluster {
	return liveCluster{Tables: []livetransfer.Table{{Schema: "public", Name: "orders", Kind: livetransfer.KindHash}}, Groups: []livetransfer.GroupPlan{{Group: 0}, {Group: 1}}, MapGroup: 0}
}

type svcEnv struct {
	svc    *liveOutService
	st     *fakeStore
	w      *fakeStartWorld
	feed   *fakeReport
	tasks  []string
	taskIn []livetransfer.TaskInput
	taskEr error
}

func newSvcEnv() *svcEnv {
	e := &svcEnv{st: &fakeStore{target: true}, w: &fakeStartWorld{c: clusterOf("app")}, feed: &fakeReport{rep: livetransfer.Report{Digest: "d1", CanStart: true}}}
	e.svc = &liveOutService{store: e.st, world: e.w, feed: e.feed,
		settings: func(context.Context) (api.LiveTransferSettings, error) {
			return api.LiveTransferSettings{Enabled: true, MaxActive: 2, MaxOutDays: 7}, nil
		},
		submit: func(_ context.Context, kind string, id int64, in livetransfer.TaskInput, _ string) error {
			e.tasks = append(e.tasks, kind)
			e.taskIn = append(e.taskIn, in)
			return e.taskEr
		}}
	return e
}

var startReq = livetransfer.StartRequest{Database: "app", ConnectionID: 4, Acknowledge: []string{"trusted_target"}}

func TestStartRecordsThePinTheBaselineAndSubmitsThePrepareTask(t *testing.T) {
	e := newSvcEnv()
	e.w.base = liveBaseline{Structure: map[string]string{"public.orders": "x"}}
	s, err := e.svc.Start(context.Background(), livetransfer.Actor{Name: "alice", OID: 7}, startReq)
	if err != nil || s.ID != 1 {
		t.Fatalf("%v %+v", err, s)
	}
	r := e.st.ins[0]
	if r.Pin.MapGroup != 0 || !reflect.DeepEqual(r.Pin.Groups, []int{0, 1}) || len(r.Pin.Tables) != 1 || r.Baseline.Structure["public.orders"] != "x" || r.MaxOutDays != 7 || r.By.OID != 7 {
		t.Errorf("record %+v", r)
	}
	if !reflect.DeepEqual(e.tasks, []string{livetransfer.KindOutPrepare}) || e.taskIn[0].TransferID != 1 {
		t.Errorf("tasks %v %+v", e.tasks, e.taskIn)
	}
}

func TestStartRefusesInTheOrderOfTheDesign(t *testing.T) {
	ctx := context.Background()
	by := livetransfer.Actor{Name: "a"}
	// (1) a connection that is not a target comes before anything is read of the cluster.
	e := newSvcEnv()
	e.st.target = false
	if _, err := e.svc.Start(ctx, by, startReq); !errors.Is(err, livetransfer.ErrNoConnection) || e.w.reads != 0 {
		t.Errorf("connection: %v reads %d", err, e.w.reads)
	}
	// (2) a table that cannot be placed is refused before the report is built.
	e = newSvcEnv()
	e.w.c.Tables = nil
	if _, err := e.svc.Start(ctx, by, startReq); err == nil || e.feed.got.Database != "" {
		t.Errorf("no tables: %v", err)
	}
	// (3) a stale digest, then a login that cannot be used, then a blocker.
	e = newSvcEnv()
	e.feed.err = livetransfer.ErrStale
	if _, err := e.svc.Start(ctx, by, startReq); !errors.Is(err, livetransfer.ErrStale) {
		t.Errorf("stale: %v", err)
	}
	e = newSvcEnv()
	e.feed.err = &ErrTargetNotReady{Code: "login_failed"}
	_, err := e.svc.Start(ctx, by, startReq)
	var pf *livetransfer.PreflightError
	if !errors.As(err, &pf) || len(pf.Report.Items) != 1 || pf.Report.Items[0].ID != livetransfer.ItemTargetVersion || !strings.Contains(pf.Report.Items[0].Detail, "login_failed") {
		t.Errorf("not ready: %v", err)
	}
	e = newSvcEnv()
	e.feed.rep.CanStart = false
	if _, err := e.svc.Start(ctx, by, startReq); !errors.As(err, &pf) || len(e.st.ins) != 0 {
		t.Errorf("blocker: %v", err)
	}
	// (5) the number of active transfers says which limit it is.
	e = newSvcEnv()
	e.st.active = 2
	_, err = e.svc.Start(ctx, by, startReq)
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.TransferInProgress || !strings.Contains(p.Detail, "maxActive") || len(e.st.ins) != 0 {
		t.Errorf("max active: %v", err)
	}
	// (6) the unique index of one active transfer per database has the last word.
	e = newSvcEnv()
	e.st.insErr = livetransfer.ErrActive
	if _, err := e.svc.Start(ctx, by, startReq); !errors.Is(err, livetransfer.ErrActive) || len(e.tasks) != 0 {
		t.Errorf("active: %v", err)
	}
}

func TestStartRefusesAClusterThatChangedBetweenTheReportAndThePin(t *testing.T) {
	e := newSvcEnv()
	other := clusterOf("app")
	other.Tables = append(other.Tables, livetransfer.Table{Schema: "public", Name: "late", Kind: livetransfer.KindReference})
	e.w.again = &other
	if _, err := e.svc.Start(context.Background(), livetransfer.Actor{}, startReq); !errors.Is(err, livetransfer.ErrStale) || len(e.st.ins) != 0 {
		t.Errorf("%v", err)
	}
}

func TestAStartWhoseTaskIsNotSubmittedEndsFailedWithNothingMade(t *testing.T) {
	e := newSvcEnv()
	e.taskEr = errors.New("engine down")
	if _, err := e.svc.Start(context.Background(), livetransfer.Actor{}, startReq); err == nil {
		t.Fatal("no error")
	}
	if !reflect.DeepEqual(e.st.moves, []string{"ready>failed:task_not_started"}) {
		t.Errorf("moves %v", e.st.moves)
	}
}

func TestAbandonMovesFromAnyActiveStateAndSubmitsTheTaskWithItsOptions(t *testing.T) {
	for _, from := range []string{livetransfer.StateReady, livetransfer.StatePreparing, livetransfer.StateCopying, livetransfer.StateStreaming, livetransfer.StatePaused, livetransfer.StateBroken} {
		e := newSvcEnv()
		e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: from}}
		s, err := e.svc.Abandon(context.Background(), 5, livetransfer.AbandonRequest{RemoveTargetTables: true, DropUntrackedSlots: []string{"pg_1_sync_2_3"}})
		if err != nil || s.State != livetransfer.StateAbandoning {
			t.Fatalf("%s: %v %+v", from, err, s)
		}
		if !reflect.DeepEqual(e.tasks, []string{livetransfer.KindAbandon}) || !e.taskIn[0].RemoveTargetTables || !reflect.DeepEqual(e.taskIn[0].DropUntrackedSlots, []string{"pg_1_sync_2_3"}) {
			t.Errorf("%s: task %v %+v", from, e.tasks, e.taskIn)
		}
	}
}

func TestAbandonRefusesAnEndedOrAbandoningTransferAndAMissingOne(t *testing.T) {
	for _, st := range []string{livetransfer.StateFinished, livetransfer.StateAbandoned, livetransfer.StateFailed, livetransfer.StateExpired} {
		e := newSvcEnv()
		e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: st}}
		if _, err := e.svc.Abandon(context.Background(), 5, livetransfer.AbandonRequest{}); !errors.Is(err, livetransfer.ErrEnded) || len(e.tasks) != 0 {
			t.Errorf("%s: %v", st, err)
		}
	}
	e := newSvcEnv()
	if _, err := e.svc.Abandon(context.Background(), 9, livetransfer.AbandonRequest{}); !errors.Is(err, livetransfer.ErrNotFound) {
		t.Errorf("%v", err)
	}
}

func TestAbandonGivesTheStateBackWhenNoTaskCanBeSubmitted(t *testing.T) {
	e := newSvcEnv()
	e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: livetransfer.StateStreaming}}
	e.taskEr = errors.New("engine down")
	if _, err := e.svc.Abandon(context.Background(), 5, livetransfer.AbandonRequest{}); err == nil {
		t.Fatal("no error")
	}
	if e.st.rows[5].State != livetransfer.StateStreaming {
		t.Errorf("the transfer was left %s with no task to tear it down", e.st.rows[5].State)
	}
}

func TestAbandonReadsTheStateOnceMoreWhenItChangedUnderTheCall(t *testing.T) {
	e := newSvcEnv()
	e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: livetransfer.StateCopying}}
	n := 0
	e.st.moveOK = func(from, to string) bool { n++; return n > 1 }
	if _, err := e.svc.Abandon(context.Background(), 5, livetransfer.AbandonRequest{}); err != nil || len(e.tasks) != 1 {
		t.Errorf("%v %v", err, e.tasks)
	}
	e = newSvcEnv()
	e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: livetransfer.StateCopying}}
	e.st.moveOK = func(from, to string) bool { return false }
	_, err := e.svc.Abandon(context.Background(), 5, livetransfer.AbandonRequest{})
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.Conflict || len(e.tasks) != 0 {
		t.Errorf("%v", err)
	}
}

func TestRotateSecretOnlyForACopyingOrStreamingTransfer(t *testing.T) {
	for _, st := range []string{livetransfer.StateReady, livetransfer.StatePreparing, livetransfer.StatePaused, livetransfer.StateAbandoning, livetransfer.StateFinished} {
		e := newSvcEnv()
		e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: st}}
		e.svc.open = func(context.Context, int64) (*livetransfer.OutRun, error) { t.Fatal("opened a run"); return nil, nil }
		if _, err := e.svc.RotateSecret(context.Background(), 5); !errors.Is(err, livetransfer.ErrNotRotatable) {
			t.Errorf("%s: %v", st, err)
		}
	}
	e := newSvcEnv()
	if _, err := e.svc.RotateSecret(context.Background(), 5); !errors.Is(err, livetransfer.ErrNotFound) {
		t.Errorf("%v", err)
	}
	// a run that cannot be opened is the error of the call, and the state is not touched
	e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: livetransfer.StateStreaming}}
	boom := errors.New("no secret")
	e.svc.open = func(context.Context, int64) (*livetransfer.OutRun, error) { return nil, boom }
	if _, err := e.svc.RotateSecret(context.Background(), 5); !errors.Is(err, boom) {
		t.Errorf("%v", err)
	}
}

func recheckEnv(t *testing.T) *svcEnv {
	e := newSvcEnv()
	pin := clusterOf("app").Pin()
	e.st.recheck = liveRecheck{Database: "app", ConnectionID: 4, State: livetransfer.StateReady, Digest: "d1", Acknowledge: []string{"trusted_target"}, Pin: &pin,
		Baseline: &liveBaseline{Structure: map[string]string{"public.orders": "x"}, Endpoints: map[string][]string{"0": {"a:1"}}}}
	e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: livetransfer.StateReady}}
	e.w.base = liveBaseline{Structure: map[string]string{"public.orders": "x"}, Endpoints: map[string][]string{"0": {"a:1"}}}
	return e
}

func TestRecheckPassesWhenNothingChanged(t *testing.T) {
	e := recheckEnv(t)
	if err := e.svc.Recheck(context.Background(), 5); err != nil || len(e.st.moves) != 0 {
		t.Errorf("%v %v", err, e.st.moves)
	}
	if e.feed.got.Digest != "d1" || e.feed.got.ConnectionID != 4 {
		t.Errorf("the stored request was not used: %+v", e.feed.got)
	}
}

func TestRecheckFailsTheTransferAsStaleOnAChangeOfDigestStructureOrInstances(t *testing.T) {
	// the message says which fact made the report stale (codes and names of this cluster only)
	type stale struct {
		mod  func(e *svcEnv)
		said string
	}
	blocked := livetransfer.Report{Items: []livetransfer.Item{{ID: livetransfer.ItemWALHeadroom, Severity: livetransfer.Blocker}, {ID: livetransfer.ItemSlots, Severity: livetransfer.Blocker},
		{ID: livetransfer.ItemNoFailoverSlots, Severity: livetransfer.Note}}}
	cases := map[string]stale{
		"digest":      {func(e *svcEnv) { e.feed.err = livetransfer.ErrStale }, "report:"},
		"blocker":     {func(e *svcEnv) { e.feed.rep = blocked }, "blocked: slots_insufficient, wal_headroom)"},
		"structure":   {func(e *svcEnv) { e.w.base.Structure["public.orders"] = "y" }, "structure: public.orders)"},
		"instances":   {func(e *svcEnv) { e.w.base.Endpoints["0"] = []string{"a:1", "b:1"} }, "instances of group: 0)"},
		"no pin":      {func(e *svcEnv) { e.st.recheck.Pin = nil }, "no_pin"},
		"no baseline": {func(e *svcEnv) { e.st.recheck.Baseline = nil }, "no_baseline"},
	}
	for name, c := range cases {
		e := recheckEnv(t)
		c.mod(e)
		err := e.svc.Recheck(context.Background(), 5)
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.PreflightStale {
			t.Errorf("%s: %v", name, err)
		} else if !strings.Contains(p.Detail, c.said) {
			t.Errorf("%s: the answer %q does not say %q", name, p.Detail, c.said)
		}
		if !reflect.DeepEqual(e.st.moves, []string{"ready>failed:preflight_stale"}) {
			t.Errorf("%s: moves %v", name, e.st.moves)
		}
	}
}

func TestRecheckOfATransferThatIsNotWaitingIsRefused(t *testing.T) {
	e := recheckEnv(t)
	e.st.recheck.State = livetransfer.StateStreaming
	if err := e.svc.Recheck(context.Background(), 5); err == nil || len(e.st.moves) != 0 {
		t.Errorf("%v %v", err, e.st.moves)
	}
}

func TestTheFeedRefusesToBeBuiltWithoutItsParts(t *testing.T) {
	full := func() liveFeed {
		return liveFeed{world: feedWorld{}, conns: &fakeUse{}, guard: &transferconn.Guard{}, dial: func(context.Context, int, string) (liveSQL, error) { return nil, nil },
			settings:  func(context.Context) (api.LiveTransferSettings, error) { return api.LiveTransferSettings{}, nil },
			container: func() bool { return false }, rebalance: func(context.Context) (bool, error) { return false, nil }}
	}
	if err := full().validate(); err != nil {
		t.Fatalf("a whole feed was refused: %v", err)
	}
	for name, mod := range map[string]func(f *liveFeed){
		"container":       func(f *liveFeed) { f.container = nil },
		"rebalance":       func(f *liveFeed) { f.rebalance = nil },
		"world":           func(f *liveFeed) { f.world = nil },
		"conns":           func(f *liveFeed) { f.conns = nil },
		"dial":            func(f *liveFeed) { f.dial = nil },
		"settings":        func(f *liveFeed) { f.settings = nil },
		"probe and guard": func(f *liveFeed) { f.guard = nil },
	} {
		f := full()
		mod(&f)
		if f.validate() == nil {
			t.Errorf("%s: a feed without it was accepted", name)
		}
	}
	// a probe of its own stands in for the guard
	f := full()
	f.guard = nil
	f.probe = func(context.Context, transferconn.Connection, transferconn.Secrets, time.Duration) transferconn.ProbeResult {
		return transferconn.ProbeResult{}
	}
	if err := f.validate(); err != nil {
		t.Errorf("a probe without a guard: %v", err)
	}
}

// A repeated abandon of a transfer that is abandoning goes on (the teardown is idempotent); while a task runs it is busy and nothing changes (reviews N2, N4).
func TestARepeatedAbandonResubmitsTheTaskAndABusyOneChangesNothing(t *testing.T) {
	e := newSvcEnv()
	e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: livetransfer.StateAbandoning}}
	if _, err := e.svc.Abandon(context.Background(), 5, livetransfer.AbandonRequest{RemoveTargetTables: true}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.tasks, []string{livetransfer.KindAbandon}) || !e.taskIn[0].RemoveTargetTables || len(e.st.moves) != 0 {
		t.Errorf("tasks %v moves %v", e.tasks, e.st.moves)
	}
	e = newSvcEnv()
	e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: livetransfer.StatePreparing}}
	e.taskEr = livetransfer.ErrBusy
	if _, err := e.svc.Abandon(context.Background(), 5, livetransfer.AbandonRequest{}); !errors.Is(err, livetransfer.ErrBusy) {
		t.Errorf("%v", err)
	}
	if e.st.rows[5].State != livetransfer.StatePreparing {
		t.Errorf("the state is %s after a busy abandon", e.st.rows[5].State)
	}
	e = newSvcEnv()
	e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: livetransfer.StateAbandoning}}
	e.taskEr = livetransfer.ErrBusy
	if _, err := e.svc.Abandon(context.Background(), 5, livetransfer.AbandonRequest{}); !errors.Is(err, livetransfer.ErrBusy) {
		t.Errorf("%v", err)
	}
}

func TestAPrepareThatFailsEndsTheTransferAsFailedAndOnlyWhilePreparing(t *testing.T) {
	for _, from := range []string{livetransfer.StateReady, livetransfer.StatePreparing} {
		e := newSvcEnv()
		e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: from}}
		e.svc.PrepareFailed(context.Background(), 5, livetransfer.StepPreparePush, errors.New("42P01"))
		if e.st.rows[5].State != livetransfer.StateFailed || !reflect.DeepEqual(e.st.moves, []string{from + ">failed:prepare_failed: prepare.push"}) {
			t.Errorf("%s: %v %v", from, e.st.rows[5].State, e.st.moves)
		}
	}
	for _, from := range []string{livetransfer.StateAbandoning, livetransfer.StateCopying, livetransfer.StateStreaming} {
		e := newSvcEnv()
		e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: from}}
		e.svc.PrepareFailed(context.Background(), 5, livetransfer.StepPreparePush, errors.New("x"))
		if e.st.rows[5].State != from || len(e.st.moves) != 0 {
			t.Errorf("%s: moved %v", from, e.st.moves)
		}
	}
}

func TestARotationThatMeetsASecretATargetOrAGroupErrorIsRefusedWithAReason(t *testing.T) {
	var r *livetransfer.RefusedError
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"secret": {fmt.Errorf("%w: x", livetransfer.ErrCredentialMissing), "credential_missing"},
		"target": {&livetransfer.TargetError{Code: "28P01"}, "28P01"},
		"group":  {errors.New("group 1: sqlstate 42501"), "group 1"},
	} {
		got := rotationRefusal(c.err)
		if !errors.As(got, &r) || !strings.Contains(r.Reason, c.want) {
			t.Errorf("%s: %v", name, got)
		}
	}
	for _, keep := range []error{livetransfer.ErrNotRotatable, livetransfer.ErrTargetUnreachable, livetransfer.ErrOldRoleRemoved, livetransfer.ErrOldRoleStays, errors.New("something else")} {
		if got := rotationRefusal(keep); got != keep {
			t.Errorf("%v became %v", keep, got)
		}
	}
	e := newSvcEnv()
	e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: livetransfer.StateStreaming}}
	e.svc.open = func(context.Context, int64) (*livetransfer.OutRun, error) {
		return nil, livetransfer.ErrCredentialBinding
	}
	if _, err := e.svc.RotateSecret(context.Background(), 5); !errors.As(err, &r) {
		t.Errorf("%v", err)
	}
}

// Two starts that pass the count together: the insert counts again under a lock and the loser is refused like the first check would have (review N12).
func TestAStartThatLosesTheCountInTheInsertIsRefusedAsMaxActive(t *testing.T) {
	e := newSvcEnv()
	e.st.insErr = &maxActiveError{Active: 2}
	_, err := e.svc.Start(context.Background(), livetransfer.Actor{}, startReq)
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.TransferInProgress || len(e.tasks) != 0 {
		t.Errorf("%v", err)
	}
	e = newSvcEnv()
	if _, err := e.svc.Start(context.Background(), livetransfer.Actor{}, startReq); err != nil || e.st.ins[0].MaxActive != 2 {
		t.Errorf("%v %+v", err, e.st.ins)
	}
}

// F5: a failed prepare tells the person what it made on the target and did not remove.
func TestAFailedPrepareNamesWhatStaysOnTheTarget(t *testing.T) {
	e := newSvcEnv()
	e.st.rows = map[int64]livetransfer.Summary{5: {ID: 5, State: livetransfer.StatePreparing}}
	e.svc.PrepareFailed(context.Background(), 5, livetransfer.StepPreparePush, &livetransfer.PrepareLeftError{Err: errors.New("42P01"), Left: []string{"table public.a", "sequence public.s"}})
	want := "preparing>failed:prepare_failed: prepare.push; made on the target and not removed: table public.a, sequence public.s"
	if !reflect.DeepEqual(e.st.moves, []string{want}) {
		t.Errorf("%v", e.st.moves)
	}
}

// The clear of the mark after a hand rotation is bounded and a failure is reported, not swallowed.
func TestClearRotatedMarkIsBoundedAndReportsAFailure(t *testing.T) {
	old := unmarkTimeout
	unmarkTimeout = 50 * time.Millisecond
	defer func() { unmarkTimeout = old }()
	s := &liveOutService{unmarkRotated: func(ctx context.Context, _ int64) error {
		<-ctx.Done() // a hung database: only the deadline ends it
		return ctx.Err()
	}}
	start := time.Now()
	if err := s.clearRotatedMark(context.Background(), 5); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %s", d)
	}
}

// The recheck of the prepare compares the primaries of the groups, not their standbys: a standby that is not running while every server starts again does not end a
// transfer that a secret had paused, a primary that moved does.
func TestRecheckIgnoresAStandbyThatIsNotRunningButNotAMovedPrimary(t *testing.T) {
	withPrimaries := func(e *svcEnv, now map[string][]string, nowPrimary map[string]string) {
		e.st.recheck.Baseline.Endpoints = map[string][]string{"0": {"a:1", "b:1"}}
		e.st.recheck.Baseline.Primaries = map[string]string{"0": "a:1"}
		e.w.base.Endpoints, e.w.base.Primaries = now, nowPrimary
	}
	e := recheckEnv(t)
	withPrimaries(e, map[string][]string{"0": {"a:1"}}, map[string]string{"0": "a:1"})
	if err := e.svc.Recheck(context.Background(), 5); err != nil || len(e.st.moves) != 0 {
		t.Fatalf("a standby that is not running ended the transfer: %v %v", err, e.st.moves)
	}
	e = recheckEnv(t)
	withPrimaries(e, map[string][]string{"0": {"b:1"}}, map[string]string{"0": "b:1"})
	err := e.svc.Recheck(context.Background(), 5)
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.PreflightStale || !strings.Contains(p.Detail, "instances of group: 0)") {
		t.Fatalf("a moved primary: %v", err)
	}
}
