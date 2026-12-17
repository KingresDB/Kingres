// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Issue 86: a bootstrap of the map group that was given up leaves a report (outcome cancelled, group 0 failed, the events of the journal), recording it twice
// changes nothing, and the alerts failoverNeedsDecision that nothing waits for are ended while the one of a promoted map group without a task row stays.
func TestAGivenUpMapBootstrapLeavesAReportAndStaleDecisionAlertsEnd(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	s := &Service{Conns: pgConns{in}}
	r := &Runner{}
	at := MapAttempt{JournalID: "j1", OldServer: "s1", Trigger: "automatic", RequestedBy: "system", TermBefore: 4, StartedAt: time.Now().Add(-time.Minute), AbandonedAt: time.Now(),
		Reason: "given up by alice: stuck", Candidate: "s2", Verdict: VerdictPossible, Message: "the last check is too old",
		Events: []MapEvent{{At: time.Now().Add(-30 * time.Second), Step: "B4 read and pin", Kind: "pinned", Detail: map[string]any{"verdict": "possible"}}, {At: time.Now(), Step: "abandon", Kind: "abandoned"}}}
	id, err := r.RecordMapAttempt(ctx, conn, at)
	if err != nil || id == 0 {
		t.Fatalf("record: %d %v", id, err)
	}
	if again, err := r.RecordMapAttempt(ctx, conn, at); err != nil || again != id {
		t.Fatalf("a second record: %d %v (want %d)", again, err, id)
	}
	page, err := s.Reports(ctx, 10, "")
	if err != nil || len(page.Items) != 1 || page.Items[0].Outcome != "cancelled" || page.Items[0].ID != id || page.Items[0].Trigger != "automatic" {
		t.Fatalf("reports: %+v %v", page, err)
	}
	rep, err := s.Report(ctx, id)
	if err != nil || len(rep.Groups) != 1 || rep.Groups[0].ShardGroupID != 0 || len(rep.Events) != 2 {
		t.Fatalf("report: %+v %v", rep, err)
	}
	// The alerts.
	for _, a := range []struct{ subject, ago string }{{"server:s1|group:0", "2 minutes"}, {"group:0", "2 minutes"}, {"group:0" + MapRowMissingSubject, "2 minutes"}, {"server:s9|group:0", "5 seconds"}} {
		if _, err := conn.Exec(ctx, `INSERT INTO kingres_cp.alert (severity, kind, subject, message, raised_at) VALUES ('critical', 'failoverNeedsDecision', $1, 'x', now() - $2::interval)`, a.subject, a.ago); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.ClearStaleDecisionAlerts(ctx)
	if err != nil || n != 2 {
		t.Fatalf("cleared %d %v", n, err)
	}
	var open []string
	rows, err := conn.Query(ctx, `SELECT subject FROM kingres_cp.alert WHERE kind = 'failoverNeedsDecision' AND cleared_at IS NULL ORDER BY subject`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var sub string
		_ = rows.Scan(&sub)
		open = append(open, sub)
	}
	rows.Close()
	if len(open) != 2 || open[0] != "group:0"+MapRowMissingSubject || open[1] != "server:s9|group:0" {
		t.Fatalf("open alerts: %v", open)
	}
}

// Review findings: two deliveries of the report of one bootstrap at the same time (a retry after a timeout and the leader's own) leave one report, and the
// sweep of stale alerts ends nothing while a failover task is unfinished and ends the alert of a missing task row once it is a day old.
func TestAMapAttemptRecordedTwiceAtOnceIsOneReportAndTheSweepChecksTasks(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	r := &Runner{}
	at := MapAttempt{JournalID: "jrace", OldServer: "s1", Trigger: "automatic", RequestedBy: "system", Reason: "x", Candidate: "s2", Verdict: VerdictPossible}
	ids := make(chan int64, 8)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		c := in.Connect(t, "kingres_system")
		go func() {
			id, err := r.RecordMapAttempt(ctx, c, at)
			ids <- id
			errs <- err
		}()
	}
	var first int64
	for i := 0; i < 8; i++ {
		id, err := <-ids, <-errs
		if err != nil || id == 0 || (first != 0 && id != first) {
			t.Fatalf("record %d: %d %v (first %d)", i, id, err, first)
		}
		first = id
	}
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.failover_run WHERE options->>'journalId' = 'jrace'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d reports: %v", n, err)
	}
	s := &Service{Conns: pgConns{in}}
	for _, a := range []struct{ subject, ago string }{{"group:0", "2 minutes"}, {"group:0" + MapRowMissingSubject, "25 hours"}} {
		if _, err := conn.Exec(ctx, `INSERT INTO kingres_cp.alert (severity, kind, subject, message, raised_at) VALUES ('critical', 'failoverNeedsDecision', $1, 'x', now() - $2::interval)`, a.subject, a.ago); err != nil {
			t.Fatal(err)
		}
	}
	// An unfinished failover task keeps every alert, whatever the caller said.
	if _, err := conn.Exec(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, progress, created_by) VALUES ($1, 'paused', $2, 's1', '{}', '{}', 'x')`, KindFailover, SubjectType); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ClearStaleDecisionAlerts(ctx); err != nil || n != 0 {
		t.Fatalf("cleared %d with an unfinished task: %v", n, err)
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.task SET state = 'failed' WHERE state = 'paused'`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ClearStaleDecisionAlerts(ctx); err != nil || n != 2 {
		t.Fatalf("cleared %d: %v", n, err)
	}
}

// Retest of 0.5.1: a warning failoverBlocked of a failover that ended on another server is ended by the sweep of the leader, when no
// failover task is unfinished and the alert is a minute old; the alerts of the loop of the automatic failover are left alone, and so is the alert "group:0" of a bootstrap of
// the map group (review of 0.5.2: its journal is on another server, which may still be blocked).
func TestTheSweepEndsFailoverBlockedAlertsThatNothingWaitsFor(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	s := &Service{Conns: pgConns{in}}
	for _, a := range []struct{ subject, ago string }{{"group:0", "2 minutes"}, {"server:s1|group:2", "2 minutes"}, {"server:s9|group:0", "5 seconds"}, {"group:3", "2 minutes"}, {"server:s1|auto", "2 minutes"}} {
		if _, err := conn.Exec(ctx, `INSERT INTO kingres_cp.alert (severity, kind, subject, message, raised_at) VALUES ('warning', 'failoverBlocked', $1, 'x', now() - $2::interval)`, a.subject, a.ago); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, progress, created_by) VALUES ($1, 'paused', $2, 's1', '{}', '{}', 'x')`, KindFailover, SubjectType); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ClearStaleDecisionAlerts(ctx); err != nil || n != 0 {
		t.Fatalf("cleared %d with an unfinished task: %v", n, err)
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.task SET state = 'failed' WHERE state = 'paused'`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ClearStaleDecisionAlerts(ctx); err != nil || n != 1 {
		t.Fatalf("cleared %d: %v", n, err)
	}
	var open []string
	rows, err := conn.Query(ctx, `SELECT subject FROM kingres_cp.alert WHERE kind = 'failoverBlocked' AND cleared_at IS NULL ORDER BY subject`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var sub string
		_ = rows.Scan(&sub)
		open = append(open, sub)
	}
	rows.Close()
	if len(open) != 4 || open[0] != "group:0" || open[1] != "group:3" || open[2] != "server:s1|auto" || open[3] != "server:s9|group:0" {
		t.Fatalf("open alerts: %v", open)
	}
}

// Review of 0.5.2 (L5): a task of the same server made later and not finished owns the alert of the old task.
func TestHasNewerTaskSeesAnUnfinishedLaterTaskOfTheSameServer(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	s := &Service{Conns: pgConns{in}}
	var oldID, newID int64
	for _, p := range []struct {
		id    *int64
		state string
	}{{&oldID, "failed"}, {&newID, "paused"}} {
		if err := conn.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, progress, created_by) VALUES ($1, $2, $3, 's1', '{}', '{}', 'x') RETURNING id`,
			KindFailover, p.state, SubjectType).Scan(p.id); err != nil {
			t.Fatal(err)
		}
	}
	if !s.hasNewerTask(ctx, task.Task{ID: oldID, SubjectType: SubjectType, SubjectID: "s1"}) {
		t.Error("the paused later task of s1 was not seen")
	}
	if s.hasNewerTask(ctx, task.Task{ID: newID, SubjectType: SubjectType, SubjectID: "s1"}) {
		t.Error("a task is not newer than itself")
	}
	if s.hasNewerTask(ctx, task.Task{ID: oldID, SubjectType: SubjectType, SubjectID: "s2"}) {
		t.Error("a task of another server counted")
	}
}
