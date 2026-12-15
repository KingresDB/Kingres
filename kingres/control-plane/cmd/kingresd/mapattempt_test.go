// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover/journal"
)

// Issue 86: giving a bootstrap up keeps the report of it in a file, once per journal, with the reason and the events.
func TestAGivenUpBootstrapKeepsItsReportUntilItIsDelivered(t *testing.T) {
	dir := t.TempDir()
	js, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := &mapFailover{journal: js, log: slog.New(slog.NewTextHandler(io.Discard, nil)), self: "s2", attempts: newAttempts(t.TempDir())}
	js.OnAbandon = func(j journal.Journal) { _ = m.attempts.add(attemptOf(j, m.self)) }
	if _, err := js.Begin("b1", "s1", 3, "automatic", "system", false); err != nil {
		t.Fatal(err)
	}
	if ok, err := m.abandonLocal(context.Background(), "stuck"); err != nil || !ok {
		t.Fatalf("abandon: %v %v", ok, err)
	}
	list, err := m.attempts.read()
	if err != nil || len(list) != 1 {
		t.Fatalf("kept: %+v %v", list, err)
	}
	at := list[0]
	if at.JournalID != "b1" || at.OldServer != "s1" || at.Trigger != "automatic" || at.Candidate != "s2" || at.Reason == "" || len(at.Events) == 0 || at.AbandonedAt.IsZero() {
		t.Fatalf("the report: %+v", at)
	}
	if err := m.attempts.add(at); err != nil {
		t.Fatal(err)
	}
	if list, _ = m.attempts.read(); len(list) != 1 {
		t.Fatalf("the same journal is kept twice: %d", len(list))
	}
	if err := m.attempts.write(nil); err != nil {
		t.Fatal(err)
	}
	if list, _ = m.attempts.read(); len(list) != 0 {
		t.Fatalf("emptied: %d", len(list))
	}
}

// Review of issue 86: a report that cannot be delivered is warned once and then tried again with growing waits, a leader that does not know the call is
// asked rarely, the delivery state is forgotten when the leader changes, and the file keeps at most attemptsMax reports.
func TestAnUndeliveredReportBacksOffAndTheFileIsCapped(t *testing.T) {
	a := newAttempts(t.TempDir())
	now := time.Unix(1_000_000, 0)
	if !a.due("j1", now) {
		t.Fatal("a new report is not due")
	}
	if n := a.failed("j1", now, false); n != 1 || a.due("j1", now.Add(attemptsEvery)) || !a.due("j1", now.Add(2*attemptsEvery)) {
		t.Fatalf("first failure %d: the wait is not 2 intervals", n)
	}
	for i := 0; i < 20; i++ {
		a.failed("j1", now, false)
	}
	if a.due("j1", now.Add(attemptsBackoffMax-time.Second)) || !a.due("j1", now.Add(attemptsBackoffMax)) {
		t.Fatal("the wait does not stop at attemptsBackoffMax")
	}
	a.failed("j2", now, true)
	if a.due("j2", now.Add(attemptsOldPeer-time.Second)) || !a.due("j2", now.Add(attemptsOldPeer)) {
		t.Fatal("a leader that does not know the call is not asked rarely")
	}
	a.delivered("j1")
	if !a.due("j1", now) {
		t.Fatal("a delivered report keeps its wait")
	}
	a.leaderIs("s1")
	a.failed("j3", now, true)
	a.leaderIs("s2")
	if !a.due("j3", now) {
		t.Fatal("the waits survive a change of the leader")
	}
	for i := 0; i < attemptsMax+5; i++ {
		if err := a.add(failover.MapAttempt{JournalID: fmt.Sprintf("x%d", i), OldServer: "s1"}); err != nil {
			t.Fatal(err)
		}
	}
	list, _ := a.read()
	if len(list) != attemptsMax || list[len(list)-1].JournalID != fmt.Sprintf("x%d", attemptsMax+4) {
		t.Fatalf("%d kept, last %s", len(list), list[len(list)-1].JournalID)
	}
	lim := failover.MapAttempt{Reason: strings.Repeat("r", 5000), Events: make([]failover.MapEvent, 500)}
	limitAttempt(&lim)
	if len(lim.Reason) != attemptTextMax || len(lim.Events) != attemptEventsMax {
		t.Fatalf("not limited: %d %d", len(lim.Reason), len(lim.Events))
	}
}
