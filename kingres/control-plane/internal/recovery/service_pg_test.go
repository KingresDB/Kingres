// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package recovery_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/recovery"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

type conns struct{ in *pgtest.Instance }

func (c conns) ServiceConn(ctx context.Context, db string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, c.in.DSN(db))
}

func newEnv(t *testing.T) (*recovery.Service, *pgx.Conn) {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	return &recovery.Service{Conns: conns{in}}, sys
}

func exec(t *testing.T, c *pgx.Conn, q string, args ...any) {
	t.Helper()
	if _, err := c.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func TestEpisodesOpenAndCloseAndAreUniquePerGroup(t *testing.T) {
	svc, sys := newEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	step := func(i int, have, want int) {
		if err := recovery.Observe(ctx, sys, 1, have, want, base.Add(time.Duration(i)*10*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	step(0, 2, 2) // whole: nothing
	step(1, 1, 2) // opens
	step(2, 0, 2) // lowers the minimum
	step(3, 1, 2)
	step(4, 2, 2) // closes
	step(5, 2, 2)
	step(6, 0, 2) // a second episode
	page, err := svc.Episodes(ctx, 1, false, 10, "")
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("%v %+v", err, page)
	}
	newest, first := page.Items[0], page.Items[1]
	if !newest.Open || newest.EndedAt != nil || newest.MinStreaming != 0 {
		t.Errorf("newest %+v", newest)
	}
	if first.Open || first.MinStreaming != 0 || first.LastStreaming != 2 || first.DegradedSeconds != 30 || first.Requested != 2 {
		t.Errorf("first %+v", first)
	}
	if open, _ := svc.Episodes(ctx, -1, true, 10, ""); len(open.Items) != 1 {
		t.Errorf("open episodes %d", len(open.Items))
	}
	// two open episodes for one group cannot exist
	if _, err := sys.Exec(ctx, `INSERT INTO kingres_cp.redundancy_episode (group_id, started_at, requested, min_streaming, last_streaming, last_seen_at) VALUES (1, now(), 1, 0, 0, now())`); err == nil {
		t.Error("a second open episode was accepted")
	}
	// another group is independent; a group that does not answer is simply not passed in
	step(7, 2, 2)
	if err := recovery.Observe(ctx, sys, 2, 0, 1, base); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	svc.Now = func() time.Time { return base.Add(80 * time.Second) }
	svc.Metrics(&buf)
	for _, want := range []string{`kingres_group_redundancy_degraded_seconds{group="2"} 80`, `kingres_group_redundancy_episodes_total{group="1"} 2`, `kingres_group_redundancy_last_episode_seconds{group="1"}`} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("metrics lack %q:\n%s", want, buf.String())
		}
	}
}

func TestFailoverRecoveryReportFromRecords(t *testing.T) {
	svc, sys := newEnv(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	det := t0.Add(-40 * time.Second)
	exec(t, sys, `INSERT INTO kingres_cp.failover_run (task_id, kind, trigger, mode, server_id, started_at, finished_at, outcome, options) VALUES (7, 'failover', 'automatic', 'hard', 'a', $1, $2, 'completed', jsonb_build_object('detectedAt', $3::timestamptz))`,
		t0, t0.Add(45*time.Second), det)
	exec(t, sys, `INSERT INTO kingres_cp.failover_group (task_id, group_id, seq, state, old_server, new_server, started_at, promoted_at, finished_at) VALUES (7, 1, 1, 'done', 'a', 'b', $1, $2, $3)`,
		t0, t0.Add(3*time.Second), t0.Add(44*time.Second))
	exec(t, sys, `INSERT INTO kingres_cp.failover_event (task_id, seq, at, group_id, step, kind) VALUES (7, 1, $1, 1, 'writes', 'writesResumed')`, t0.Add(10*time.Second))
	// the redundancy: short from the promotion, back after 90 seconds
	exec(t, sys, `INSERT INTO kingres_cp.redundancy_episode (group_id, started_at, ended_at, requested, min_streaming, last_streaming, last_seen_at) VALUES (1, $1, $2, 1, 0, 1, $2)`,
		t0.Add(4*time.Second), t0.Add(94*time.Second))
	// an earlier, unrelated episode does not belong to this failover
	exec(t, sys, `INSERT INTO kingres_cp.redundancy_episode (group_id, started_at, ended_at, requested, min_streaming, last_streaming, last_seen_at) VALUES (1, $1, $2, 1, 0, 1, $2)`,
		t0.Add(-5*time.Hour), t0.Add(-5*time.Hour+time.Minute))
	svc.Now = func() time.Time { return t0.Add(time.Hour) }

	_, err := svc.Record(ctx, "alice", recovery.ObservationRequest{SubjectType: recovery.SubjectFailover, SubjectID: "7", ShardGroupID: ptrInt32(1), Result: ptrStr("pass"), Kind: recovery.KindClientWrite, ObservedAt: t0.Add(96 * time.Second), Detail: "transfer confirmed"})
	if err != nil {
		t.Fatal(err)
	}
	// a read before the failover started says nothing about the recovery; a read without a result is not a success
	if _, err := svc.Record(ctx, "alice", recovery.ObservationRequest{SubjectType: recovery.SubjectFailover, SubjectID: "7", ShardGroupID: ptrInt32(1), Result: ptrStr("pass"), Kind: recovery.KindClientRead, ObservedAt: t0.Add(-time.Minute)}); !isProblem(err, problem.Unprocessable) {
		t.Errorf("a read before the failover started: %v", err)
	}
	if _, err := svc.Record(ctx, "alice", recovery.ObservationRequest{SubjectType: recovery.SubjectFailover, SubjectID: "7", ShardGroupID: ptrInt32(1), Kind: recovery.KindClientRead, ObservedAt: t0.Add(time.Second)}); !isProblem(err, problem.Unprocessable) {
		t.Errorf("a read without a result: %v", err)
	}
	rep, err := svc.FailoverRecovery(ctx, 7)
	if err != nil || len(rep.Groups) != 1 {
		t.Fatalf("%v %+v", err, rep)
	}
	g := rep.Groups[0]
	if g.Reference.Kind != recovery.MDetected || g.Redundancy.EpisodeID == nil || g.Redundancy.RestoredAt == nil || g.Redundancy.Open {
		t.Fatalf("%+v", g)
	}
	for k, want := range map[string]float64{"toPromoted": 43, "toWritesResumed": 50, "toTaskFinished": 84, "toFirstClientWrite": 136, "toRedundancyRestored": 134} {
		if g.Durations[k] == nil || *g.Durations[k] != want {
			t.Errorf("%s: %v want %v", k, g.Durations[k], want)
		}
	}
	if g.Durations["toFirstClientRead"] != nil {
		t.Error("a client read nobody recorded was invented")
	}
	if len(g.Observations) != 1 || g.Observations[0].Source != "external" || g.Observations[0].RecordedBy != "alice" {
		t.Errorf("observations %+v", g.Observations)
	}
	if _, err := svc.FailoverRecovery(ctx, 99); !isProblem(err, problem.NotFound) {
		t.Errorf("unknown report: %v", err)
	}
}

func ptrInt32(v int32) *int32 { return &v }
func ptrStr(v string) *string { return &v }

func isProblem(err error, code problem.Code) bool {
	var p *problem.Problem
	return errors.As(err, &p) && p.Code == code
}

func TestRestoreDrillStatusAndObservations(t *testing.T) {
	svc, sys := newEnv(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	svc.Now = func() time.Time { return t0.Add(time.Hour) }
	exec(t, sys, `INSERT INTO kingres_cp.backup_restore (kind, target, state, started_at, finished_at, result, actor) VALUES ('database', '{"type":"time","time":"2026-12-22T09:00:00Z"}', 'completed', $1, $2,
		'{"restoredAt":"2026-12-22T10:05:00Z","restorePoint":"2026-12-22T09:00:00Z","backup":"b1"}', 'alice')`, t0, t0.Add(5*time.Minute))
	exec(t, sys, `INSERT INTO kingres_cp.backup_restore (kind, target, state, actor) VALUES ('cluster', '{"type":"latest"}', 'planned', 'alice')`)
	d, err := svc.Drill(ctx, 1)
	if err != nil || d.Status != recovery.DrillCompletedUnchecked || d.RequestedRecoveryPoint["type"] != "time" || d.RestoredTo != "2026-12-22T09:00:00Z" || len(d.Unknown) != 2 {
		t.Fatalf("%v %+v", err, d)
	}
	if d.Backup == nil || d.Backup.Label != "b1" || d.Backup.State != "notVerified" {
		t.Errorf("backup %+v", d.Backup)
	}
	pass, fail := "pass", "fail"
	rec := func(req recovery.ObservationRequest) {
		t.Helper()
		req.SubjectType, req.SubjectID, req.ObservedAt = recovery.SubjectRestore, "1", t0.Add(10*time.Minute)
		if _, err := svc.Record(ctx, "bob", req); err != nil {
			t.Fatal(err)
		}
	}
	rec(recovery.ObservationRequest{Kind: recovery.KindLastConfirmedTransaction, Name: "op-4812", Detail: "the last operation acknowledged before the loss"})
	if d, _ = svc.Drill(ctx, 1); d.Status != recovery.DrillCompletedUnchecked {
		t.Errorf("a last confirmed transaction alone must not pass the drill: %+v", d)
	}
	// a check before the restore finished, and a check of a restore that has not completed, are refused
	if _, err := svc.Record(ctx, "bob", recovery.ObservationRequest{SubjectType: recovery.SubjectRestore, SubjectID: "1", Kind: recovery.KindDataCheck, Result: &pass, ObservedAt: t0.Add(time.Minute)}); !isProblem(err, problem.Unprocessable) {
		t.Errorf("an early check: %v", err)
	}
	if _, err := svc.Record(ctx, "bob", recovery.ObservationRequest{SubjectType: recovery.SubjectRestore, SubjectID: "2", Kind: recovery.KindDataCheck, Result: &pass, ObservedAt: t0.Add(time.Minute)}); !isProblem(err, problem.Unprocessable) {
		t.Errorf("a check of a planned restore: %v", err)
	}
	rec(recovery.ObservationRequest{Kind: recovery.KindDataCheck, Name: "reconcile", Result: &pass})
	if d, _ = svc.Drill(ctx, 1); d.Status != recovery.DrillPassed || d.LastConfirmedTransaction == nil || len(d.Checks) != 1 || len(d.Unknown) != 0 {
		t.Errorf("%+v", d)
	}
	// the clock tolerance: 20 s before the end of the restore is accepted, 40 s is not
	if _, err := svc.Record(ctx, "bob", recovery.ObservationRequest{SubjectType: recovery.SubjectRestore, SubjectID: "1", Kind: recovery.KindDataCheck, Name: "tol", Result: &pass, ObservedAt: t0.Add(5*time.Minute - 20*time.Second)}); err != nil {
		t.Errorf("a check inside the clock tolerance: %v", err)
	}
	if _, err := svc.Record(ctx, "bob", recovery.ObservationRequest{SubjectType: recovery.SubjectRestore, SubjectID: "1", Kind: recovery.KindDataCheck, Name: "tol2", Result: &pass, ObservedAt: t0.Add(5*time.Minute - 40*time.Second)}); !isProblem(err, problem.Unprocessable) {
		t.Errorf("a check outside the clock tolerance: %v", err)
	}
	// the order of recording decides: a failure recorded after a pass that carries a LATER time makes the drill failed
	rec(recovery.ObservationRequest{Kind: recovery.KindDataCheck, Name: "ordering", Result: &pass})
	if _, err := svc.Record(ctx, "bob", recovery.ObservationRequest{SubjectType: recovery.SubjectRestore, SubjectID: "1", Kind: recovery.KindDataCheck, Name: "ordering", Result: &fail, ObservedAt: t0.Add(8 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if d, _ = svc.Drill(ctx, 1); d.Status != recovery.DrillFailed {
		t.Errorf("a later-recorded failure with an earlier time: %+v", d)
	}
	rec(recovery.ObservationRequest{Kind: recovery.KindApplicationCheck, Name: "orders-balance", Result: &fail})
	if d, _ = svc.Drill(ctx, 1); d.Status != recovery.DrillFailed {
		t.Errorf("a failed check: %+v", d)
	}
	if d, _ = svc.Drill(ctx, 2); d.Status != recovery.DrillUntested {
		t.Errorf("a planned restore: %+v", d)
	}
	page, err := svc.Drills(ctx, 10, "")
	if err != nil || len(page.Items) != 2 || page.Items[0].RestoreID != 2 {
		t.Fatalf("%v %+v", err, page)
	}
	if _, err := svc.Drill(ctx, 9); !isProblem(err, problem.NotFound) {
		t.Errorf("unknown restore: %v", err)
	}
}

func TestObservationsAreAppendOnlyAndBounded(t *testing.T) {
	svc, sys := newEnv(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	svc.Now = func() time.Time { return t0 }
	req := recovery.ObservationRequest{SubjectType: recovery.SubjectRestore, SubjectID: "1", Kind: recovery.KindClientRead, Result: ptrStr("pass"), ObservedAt: t0}
	if _, err := svc.Record(ctx, "bob", req); !isProblem(err, problem.NotFound) {
		t.Errorf("a restore that does not exist: %v", err)
	}
	exec(t, sys, `INSERT INTO kingres_cp.backup_restore (kind, target, state, actor) VALUES ('table', '{}', 'planned', 'alice')`)
	// another spelling of the id is refused, so it cannot open a second cap or hide rows
	for _, id := range []string{"01", "+1", "001"} {
		bad := req
		bad.SubjectID = id
		if _, err := svc.Record(ctx, "bob", bad); !isProblem(err, problem.Unprocessable) {
			t.Errorf("subject id %q: %v", id, err)
		}
	}
	if _, err := sys.Exec(ctx, `INSERT INTO kingres_cp.recovery_observation (subject_type, subject_id, kind, result, observed_at) VALUES ('restore', '01', 'clientRead', 'pass', now())`); err == nil {
		t.Error("the table accepted a subject id that is not canonical")
	}
	for i := 0; i < recovery.MaxObservationsPerSubject-1; i++ {
		if _, err := svc.Record(ctx, "bob", req); err != nil {
			t.Fatal(err)
		}
	}
	// five requests race for the last place: exactly one takes it
	var wg sync.WaitGroup
	var won int32
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := svc.Record(ctx, "bob", req); err == nil {
				atomic.AddInt32(&won, 1)
			}
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Errorf("%d requests took the last place", won)
	}
	var n int
	if err := sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.recovery_observation`).Scan(&n); err != nil || n != recovery.MaxObservationsPerSubject {
		t.Errorf("%d rows, %v", n, err)
	}
	if _, err := sys.Exec(ctx, `TRUNCATE kingres_cp.recovery_observation`); err == nil {
		t.Error("the table was truncated")
	}
	if _, err := sys.Exec(ctx, `UPDATE kingres_cp.recovery_observation SET detail = 'x'`); err == nil {
		t.Error("an observation was changed")
	}
	if _, err := sys.Exec(ctx, `DELETE FROM kingres_cp.recovery_observation`); err == nil {
		t.Error("an observation was removed")
	}
	gr := int32(5)
	exec(t, sys, `INSERT INTO kingres_cp.failover_run (task_id, kind, trigger) VALUES (3, 'failover', 'manual')`)
	if _, err := svc.Record(ctx, "bob", recovery.ObservationRequest{SubjectType: recovery.SubjectFailover, SubjectID: "3", ShardGroupID: &gr, Result: ptrStr("pass"), Kind: recovery.KindClientRead, ObservedAt: t0}); err == nil {
		t.Error("an observation for a group the failover did not have was accepted")
	}
}

func TestAnEpisodeEndsWhenNothingIsRequestedOrTheGroupLeavesAndIsNeverAttributedToAFailover(t *testing.T) {
	svc, sys := newEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	// group 1 is short, then the replica count goes to 0
	if err := recovery.Observe(ctx, sys, 1, 0, 2, base); err != nil {
		t.Fatal(err)
	}
	if err := recovery.Observe(ctx, sys, 1, 0, 0, base.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	// group 2 is short, then leaves the cluster
	if err := recovery.Observe(ctx, sys, 2, 0, 1, base); err != nil {
		t.Fatal(err)
	}
	// a group missing from one round only keeps its episode; two rounds in a row end it
	var gone recovery.GoneTracker
	if err := gone.Close(ctx, sys, []int32{1}, base.Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	if open, _ := svc.Episodes(ctx, 2, true, 10, ""); len(open.Items) != 1 {
		t.Fatal("a group missing for one round lost its episode")
	}
	if err := gone.Close(ctx, sys, []int32{1, 2}, base.Add(25*time.Second)); err != nil { // back again: the count starts over
		t.Fatal(err)
	}
	if err := gone.Close(ctx, sys, []int32{1}, base.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if open, _ := svc.Episodes(ctx, 2, true, 10, ""); len(open.Items) != 1 {
		t.Fatal("the count of missing rounds did not start over")
	}
	if err := gone.Close(ctx, sys, []int32{1}, base.Add(40*time.Second)); err != nil {
		t.Fatal(err)
	}
	page, _ := svc.Episodes(ctx, -1, true, 10, "")
	if len(page.Items) != 0 {
		t.Fatalf("open episodes remain: %+v", page.Items)
	}
	all, _ := svc.Episodes(ctx, -1, false, 10, "")
	reasons := map[int32]string{}
	for _, e := range all.Items {
		reasons[e.ShardGroupID] = *e.EndReason
	}
	if reasons[1] != "notRequested" || reasons[2] != "groupGone" {
		t.Errorf("reasons %v", reasons)
	}
	// a failover an hour later finds no episode to attribute
	exec(t, sys, `INSERT INTO kingres_cp.failover_run (task_id, kind, trigger, started_at, finished_at, outcome) VALUES (9, 'failover', 'manual', $1, $2, 'completed')`, base.Add(time.Hour), base.Add(time.Hour+time.Minute))
	exec(t, sys, `INSERT INTO kingres_cp.failover_group (task_id, group_id, seq, state) VALUES (9, 1, 1, 'done')`)
	svc.Now = func() time.Time { return base.Add(2 * time.Hour) }
	rep, err := svc.FailoverRecovery(ctx, 9)
	if err != nil || rep.Groups[0].Redundancy.Known {
		t.Fatalf("%v %+v", err, rep.Groups[0].Redundancy)
	}
	var buf bytes.Buffer
	svc.Metrics(&buf)
	if strings.Contains(buf.String(), "degraded_seconds{group=\"1\"} 0") == false {
		t.Errorf("the gauge of a group with no open episode is 0:\n%s", buf.String())
	}
}

func TestTheEpisodeThatContainsTheFailoverStartIsTheOneChosenAndAnEndAfterAGapIsAnUpperBound(t *testing.T) {
	svc, sys := newEnv(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	exec(t, sys, `INSERT INTO kingres_cp.failover_run (task_id, kind, trigger, started_at, finished_at, outcome) VALUES (5, 'failover', 'manual', $1, $2, 'completed')`, t0, t0.Add(time.Minute))
	exec(t, sys, `INSERT INTO kingres_cp.failover_group (task_id, group_id, seq, state, finished_at) VALUES (5, 1, 1, 'done', $1)`, t0.Add(time.Minute))
	// an old, unrelated episode that closed long before; one that contains the start; one that began later
	exec(t, sys, `INSERT INTO kingres_cp.redundancy_episode (group_id, started_at, ended_at, requested, min_streaming, last_streaming, last_seen_at, end_reason) VALUES
		(1, $1, $2, 1, 0, 1, $2, 'whole'), (1, $3, $4, 1, 0, 1, $4, 'whole'), (1, $5, $6, 1, 0, 1, $6, 'whole')`,
		t0.Add(-3*time.Hour), t0.Add(-2*time.Hour), t0.Add(-5*time.Minute), t0.Add(2*time.Minute), t0.Add(10*time.Second), t0.Add(50*time.Second))
	svc.Now = func() time.Time { return t0.Add(time.Hour) }
	rep, err := svc.FailoverRecovery(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	r := rep.Groups[0].Redundancy
	if r.DegradedSince == nil || !r.DegradedSince.Equal(t0.Add(-5*time.Minute)) || !r.PreExisting {
		t.Errorf("the episode that contains the start was not chosen: %+v", r)
	}
	// an end seen after a gap (a leader change) is marked
	base := t0.Add(24 * time.Hour)
	if err := recovery.Observe(ctx, sys, 3, 0, 1, base); err != nil {
		t.Fatal(err)
	}
	if err := recovery.Observe(ctx, sys, 3, 1, 1, base.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	page, _ := svc.Episodes(ctx, 3, false, 5, "")
	if len(page.Items) != 1 || !page.Items[0].EndUncertain || *page.Items[0].EndReason != "whole" {
		t.Errorf("%+v", page.Items)
	}
}
