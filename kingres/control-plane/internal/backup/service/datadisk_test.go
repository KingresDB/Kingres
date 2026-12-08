// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
)

// Design 8.3: a repository on the file system of the instances is refused unless it is acknowledged, and the warning stays with it.
func TestARepositoryOnTheDataDiskNeedsTheAcknowledgement(t *testing.T) {
	w := []repo.Warning{{Code: repo.WarnOnDataDisk, Text: "x"}}
	if _, err := service.DataDiskRule(w, false); !errors.Is(err, service.ErrOnDataDisk) {
		t.Fatalf("%v", err)
	}
	got, err := service.DataDiskRule(w, true)
	if err != nil || len(got) != 1 || got[0] != repo.WarnOnDataDisk {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := service.DataDiskRule(nil, false); err != nil || len(got) != 0 {
		t.Fatalf("a repository on another disk: %v %v", got, err)
	}
}
