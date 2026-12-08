// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
)

// The overview says what archiving waits for from the readings that the servers reported (design 9.3): the card names the instances to restart, the downtime of the
// groups and every other staged change; a reading that is old is not believed; a server that reports again replaces its own reading and nobody else's.
func TestTheOverviewShowsWhatArchivingWaitsFor(t *testing.T) {
	s, sys, _ := newService(t)
	ctx := context.Background()
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	card := func() (string, restartcard.Card) {
		t.Helper()
		o, err := s.Overview(ctx)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(o["archiving"])
		var a struct {
			State   string
			Restart restartcard.Card
		}
		if err := json.Unmarshal(b, &a); err != nil || a.State == "" {
			t.Fatalf("%s %v", b, err)
		}
		return a.State, a.Restart
	}

	// no reading yet: nothing waits that anybody knows of
	if st, c := card(); st != "active" || c.Needed || len(c.Steps) != 0 {
		t.Fatalf("%s %+v", st, c)
	}

	now := time.Now()
	p1 := restartcard.Item{ServerID: "s1", Instance: 1, Group: 0, Role: "primary", ArchivePending: true, Pending: []string{"archive_mode", "shared_buffers"}}
	st1 := restartcard.Item{ServerID: "s1", Instance: 2, Group: 1, Role: "standby", ArchivePending: true, Pending: []string{"archive_mode"}}
	p2 := restartcard.Item{ServerID: "s2", Instance: 1, Group: 1, Role: "primary", ArchivePending: false, Pending: []string{"work_mem"}}
	if err := catalog.SaveReading(ctx, sys, "s1", now, []restartcard.Item{p1, st1}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveReading(ctx, sys, "s2", now, []restartcard.Item{p2}); err != nil {
		t.Fatal(err)
	}
	st, c := card()
	if st != "waitingForRestart" || !c.Needed || len(c.Servers) != 1 || c.Servers[0] != "s1" || len(c.Steps) != 2 {
		t.Fatalf("only the server whose archive_mode waits is restarted: %s %+v", st, c)
	}
	if c.Steps[0].Role != "standby" || c.Steps[1].Role != "primary" || !c.Steps[1].Downtime || len(c.DowntimeGroups) != 1 || c.DowntimeGroups[0] != 0 {
		t.Fatalf("standbys first, the downtime is the primary's group: %+v", c)
	}
	if len(c.OtherChanges()) != 1 || c.OtherChanges()[0].Name != "shared_buffers" {
		t.Fatalf("the other staged change that the restart takes: %+v", c.Staged)
	}

	// a reading that has not been renewed for a quarter of an hour is not believed
	if err := catalog.SaveReading(ctx, sys, "s1", now.Add(-20*time.Minute), []restartcard.Item{p1}); err != nil {
		t.Fatal(err)
	}
	if st, c := card(); st != "active" || c.Needed {
		t.Fatalf("%s %+v", st, c)
	}

	// the restart was taken: the server's new reading replaces its old one and leaves the others as they were
	p1.ArchivePending, p1.Pending = false, nil
	if err := catalog.SaveReading(ctx, sys, "s1", now, []restartcard.Item{p1}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveReading(ctx, sys, "s3", now, []restartcard.Item{{ServerID: "s3", Instance: 1, Group: 2, Role: "primary", ArchivePending: true, Pending: []string{"archive_mode"}}}); err != nil {
		t.Fatal(err)
	}
	if st, c := card(); st != "waitingForRestart" || len(c.Servers) != 1 || c.Servers[0] != "s3" {
		t.Fatalf("%s %+v", st, c)
	}

	// an unchanged reading is not written again at every pass, and a changed one at once
	touched := func() time.Time {
		var at time.Time
		if err := sys.QueryRow(ctx, `SELECT updated_at FROM kingres_cp.cluster_setting WHERE key = $1`, catalog.KeyRestarts).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	before := touched()
	if err := catalog.SaveReading(ctx, sys, "s3", now.Add(time.Minute), []restartcard.Item{{ServerID: "s3", Instance: 1, Group: 2, Role: "primary", ArchivePending: true, Pending: []string{"archive_mode"}}}); err != nil {
		t.Fatal(err)
	}
	if !touched().Equal(before) {
		t.Fatal("an unchanged reading was written again within the refresh time")
	}
	if err := catalog.SaveReading(ctx, sys, "s3", now.Add(time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	if touched().Equal(before) {
		t.Fatal("a changed reading was not written")
	}
	if st, _ := card(); st != "active" {
		t.Fatal(st)
	}
}
