// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The alert cloneOverDeadline (design 22): a closure whose task is alive and that is past 80 percent of its limit is a warning, and the alert is cleared when the closure ends.
func TestIntegrationCloneOverDeadlineAlert(t *testing.T) {
	c := newClosureCluster(t, nil)
	ctx := context.Background()
	o := c.o
	// A task that is alive (pending) closes the database.
	tk, err := c.eng.Submit(ctx, testClosureKind, task.Subject{Type: "database", ID: "shop"}, closureInput{Database: "shop", Nonce: "0123456789ab", Reason: clonesnap.ReasonClone}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	record := func(closedAgo, remaining time.Duration) {
		t.Helper()
		_ = o.deleteClosure(ctx, "shop")
		now := time.Now()
		if ok, err := o.writeClosure(ctx, closureRecord{Database: "shop", Task: tk.ID, Reason: clonesnap.ReasonClone, Nonce: "0123456789ab", ClosedAt: now.Add(-closedAgo), DeadlineAt: now.Add(remaining),
			FP: clonesnap.Fingerprint{Term: 4}}); err != nil || !ok {
			t.Fatalf("the record: %v %v", ok, err)
		}
		// The time of the closing is the default of the column: the test moves it back.
		exec1(t, c.in[11].Connect(t, sysdb.Database), "UPDATE kingres_cp.db_closure SET closed_at = $1 WHERE database_name = 'shop'", now.Add(-closedAgo))
	}
	al := newMemAlerts()
	scan := func() string {
		t.Helper()
		if err := o.CheckClosureAlerts(ctx, al); err != nil {
			t.Fatal(err)
		}
		return al.keys()
	}
	record(10*time.Second, 590*time.Second)
	if got := scan(); strings.Contains(got, AlertCloneOverDeadline) {
		t.Errorf("an alert at 2 percent of the time: %s", got)
	}
	record(480*time.Second, 120*time.Second)
	got := scan()
	if got != AlertCloneOverDeadline+" database:shop" {
		t.Fatalf("no alert at 80 percent of the time: %q", got)
	}
	var msg string
	for _, m := range al.open {
		msg = m
	}
	if !strings.Contains(msg, "clone.maxClosedSeconds") {
		t.Errorf("the message does not name the setting: %q", msg)
	}
	// The closure ends: the alert is cleared.
	if err := o.deleteClosure(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if got := scan(); got != "" {
		t.Errorf("the alert of a closure that ended: %q", got)
	}
}

// The arithmetic of the alert: 80 percent of the time between the closing and the limit, and a limit that is not after the closing is always over.
func TestClosureOverDeadline(t *testing.T) {
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		since, total time.Duration
		want         bool
	}{
		{"at the start", 0, 600 * time.Second, false},
		{"just before 80 percent", 479 * time.Second, 600 * time.Second, false},
		{"at 80 percent", 480 * time.Second, 600 * time.Second, true},
		{"past the limit", 700 * time.Second, 600 * time.Second, true},
		{"a limit that is not after the closing", 0, 0, true},
	} {
		if got := closureOverDeadline(at, at.Add(tc.total), at.Add(tc.since)); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
