// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func managedFixture(t *testing.T) *Manager {
	t.Helper()
	m := newTestManager(t)
	mk, _ := json.Marshal(Marker{NodeID: 1, Port: 5432, CreatedAt: time.Now(), Magic: markerMagic})
	if err := os.WriteFile(filepath.Join(m.root, "1", MarkerName), mk, 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRestoringMarkFencesTheStart(t *testing.T) {
	m := managedFixture(t)
	ctx := context.Background()
	if _, ok := m.Restoring(1); ok {
		t.Fatal("a mark that nobody wrote")
	}
	if err := m.SetRestoring(1, 7); err != nil {
		t.Fatal(err)
	}
	if err := m.SetRestoring(1, 7); err != nil {
		t.Fatalf("the same restore marks again: %v", err)
	}
	if err := m.SetRestoring(1, 8); err == nil {
		t.Fatal("a second restore took an instance that a restore has")
	}
	// the supervisor, a failover and an operator all start through Start and Restart: refused, before anything runs
	if err := m.Start(ctx, 1); !errors.Is(err, ErrRestoring) {
		t.Fatalf("Start of a restoring instance: %v", err)
	}
	if err := m.Restart(ctx, 1); !errors.Is(err, ErrRestoring) {
		t.Fatalf("Restart of a restoring instance: %v", err)
	}
	if err := m.ClearRestoring(1, 8); err == nil {
		t.Fatal("a restore removed the mark of another restore")
	}
	if err := m.ClearRestoring(1, 7); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Restoring(1); ok {
		t.Fatal("the mark stayed")
	}
	if err := m.ClearRestoring(1, 7); err != nil {
		t.Fatalf("an absent mark is not an error: %v", err)
	}
}

func TestADamagedRestoringMarkStillFences(t *testing.T) {
	m := managedFixture(t)
	if err := os.WriteFile(filepath.Join(m.root, "1", RestoringFile), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(context.Background(), 1); !errors.Is(err, ErrRestoring) {
		t.Fatalf("a mark that cannot be read must still hold the instance: %v", err)
	}
}

func TestThePromotionIsRecordedInTheMarkAndSurvivesARepeatedStep(t *testing.T) {
	m := managedFixture(t)
	if err := m.MarkRestoringPromoted(1, 7); err == nil {
		t.Fatal("a promotion was recorded in a mark that is not there")
	}
	if err := m.SetRestoring(1, 7); err != nil {
		t.Fatal(err)
	}
	if m.RestoringPromoted(1) {
		t.Fatal("a mark that nobody promoted says promoted")
	}
	if err := m.MarkRestoringPromoted(1, 8); err == nil {
		t.Fatal("a restore recorded its promotion in the mark of another restore")
	}
	if err := m.MarkRestoringPromoted(1, 7); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkRestoringPromoted(1, 7); err != nil {
		t.Fatalf("the record is repeatable: %v", err)
	}
	if id, ok := m.Restoring(1); !ok || id != 7 || !m.RestoringPromoted(1) {
		t.Fatalf("the mark after the promotion: %d %v %v", id, ok, m.RestoringPromoted(1))
	}
	// the stop step that is repeated must not take the promotion back; another restore still cannot take the instance
	if err := m.SetRestoring(1, 7); err != nil || !m.RestoringPromoted(1) {
		t.Fatalf("a repeated mark took the promotion back: %v", err)
	}
	if err := m.SetRestoring(1, 8); err == nil {
		t.Fatal("a second restore took a promoted instance")
	}
	if err := m.ClearRestoring(1, 8); err == nil {
		t.Fatal("a restore removed the promoted mark of another restore")
	}
	if err := m.ClearRestoring(1, 7); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Restoring(1); ok || m.RestoringPromoted(1) {
		t.Fatal("the promoted mark stayed")
	}
}

func TestOnlyAWellFormedPromotedMarkLiftsTheFence(t *testing.T) {
	m := managedFixture(t)
	for _, body := range []string{"7 promoted extra\n", "7 promote\n", "x promoted\n", "promoted\n", "7 promoted 8\n"} {
		if err := os.WriteFile(filepath.Join(m.root, "1", RestoringFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if m.RestoringPromoted(1) {
			t.Fatalf("%q counts as promoted", body)
		}
		if err := m.Start(context.Background(), 1); !errors.Is(err, ErrRestoring) {
			t.Fatalf("%q: a start of an instance with a damaged mark: %v", body, err)
		}
	}
}

// The start of a promoted instance is not the restore's start but it is not refused either: it goes on to the start of a primary (here it fails for another reason: the
// fixture has no data directory).
func TestAPromotedInstanceIsNotRefusedAsRestoring(t *testing.T) {
	m := managedFixture(t)
	if err := m.SetRestoring(1, 7); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkRestoringPromoted(1, 7); err != nil {
		t.Fatal(err)
	}
	err := m.Start(context.Background(), 1)
	if errors.Is(err, ErrRestoring) {
		t.Fatalf("the start of a promoted instance is refused as restoring: %v", err)
	}
}
