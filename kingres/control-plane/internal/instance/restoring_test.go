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
