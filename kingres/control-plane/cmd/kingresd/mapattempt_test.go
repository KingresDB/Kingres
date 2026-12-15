// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"io"
	"log/slog"
	"testing"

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
