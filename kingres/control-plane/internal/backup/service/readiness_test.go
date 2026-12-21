// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
)

// Issue 114: runReadiness is ready when nothing waits for the archive restart, and names exactly the instances whose archive_mode waits when something does (an instance
// that waits only for another staged change is part of the restart but does not block a run).
func TestRunReadinessNamesTheInstancesThatWaitForTheArchive(t *testing.T) {
	r := service.RunReadiness(restartcard.Card{})
	if r["ready"] != true || len(r["instances"].([]restartcard.Step)) != 0 || r["reason"] != nil {
		t.Fatalf("%v", r)
	}
	card := restartcard.Build([]restartcard.Item{
		{ServerID: "s1", Instance: 1, Group: 0, Role: "primary", ArchivePending: true, Pending: []string{"archive_mode"}},
		{ServerID: "s1", Instance: 2, Group: 1, Role: "standby", ArchivePending: false, Pending: []string{"work_mem"}},
	})
	r = service.RunReadiness(card)
	in := r["instances"].([]restartcard.Step)
	if r["ready"] != false || r["reason"] != "archiveWaitingForRestart" || len(in) != 1 || in[0].Instance != 1 {
		t.Fatalf("%v", r)
	}
	if d, _ := r["detail"].(string); !strings.Contains(d, "instance 1 (primary, group 0) on server s1") {
		t.Fatalf("%q", d)
	}
	err := error(&service.ArchiveWaitingError{Instances: in})
	var aw *service.ArchiveWaitingError
	if !errors.As(err, &aw) {
		t.Fatal("the error is not found by errors.As")
	}
}
