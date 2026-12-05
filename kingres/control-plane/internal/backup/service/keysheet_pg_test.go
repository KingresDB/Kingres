// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
)

// The switch-on is refused for an encrypted repository whose recovery sheet was never checked (design 17): after the loss of the cluster the printed sheet is the only copy of the
// key. The refusal writes and starts nothing; the check lifts it; a repository that is not encrypted has no sheet and is never refused.
func TestTheSwitchOnIsRefusedForARepositoryWhoseSheetWasNeverChecked(t *testing.T) {
	s, sys, _ := newService(t)
	ctx := context.Background()
	rec := &recorder{}
	s.Tasks, s.Topology, s.Switch = rec, topo{0: "a"}, switchPeers{checks: map[string]jobs.SwitchCheck{"a": {Instances: 1}}}
	sealed, err := catalog.CreateRepository(ctx, sys, "sealed", "directory", []byte(`{"path":"/x"}`), []byte(`{"mode":"shared-key"}`), "id-1", "test")
	if err != nil {
		t.Fatal(err)
	}
	req := service.EnableRequest{RepositoryID: &sealed.ID, AcknowledgeReload: true, RestorePointSchedule: &jobs.RestorePointChoice{Mode: "aroundBackupsOnly"}}
	if _, err := s.StartEnable(ctx, req, "t"); !errors.Is(err, service.ErrKeySheetUnchecked) || len(rec.got) != 0 {
		t.Fatalf("an unchecked sheet: %v, tasks %d", err, len(rec.got))
	}
	if _, err := catalog.MarkKeySheetChecked(ctx, sys, sealed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartEnable(ctx, req, "t"); err != nil || len(rec.got) != 1 {
		t.Fatalf("a checked sheet: %v", err)
	}
	plain, err := catalog.CreateRepository(ctx, sys, "plain", "directory", []byte(`{"path":"/y"}`), []byte(`{"mode":"none"}`), "id-2", "test")
	if err != nil {
		t.Fatal(err)
	}
	req.RepositoryID = &plain.ID
	if _, err := s.StartEnable(ctx, req, "t"); err != nil || len(rec.got) != 2 {
		t.Fatalf("a repository with no key: %v", err)
	}
}
