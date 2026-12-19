// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"errors"
	"fmt"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	backupsettings "github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// A stored document of the settings of backup that no longer validates is 422 backup_setting_conflict (contract, updateBackupSettings), and not a 400 that blames the
// request that read it or a 500.
func TestStoredBackupSettingsThatNoLongerValidateAreAConflict(t *testing.T) {
	_, perr := backupsettings.Parse([]byte(`{"nosuchsetting":1}`))
	if perr == nil {
		t.Fatal("the test needs a document that does not parse")
	}
	stored := fmt.Errorf("%w: %w", catalog.ErrStoredSettingsInvalid, perr)
	got := backupProblem(stored)
	var p *problem.Problem
	if !errors.As(got, &p) || p.Code != problem.BackupSettingConflict || p.Status != 422 {
		t.Fatalf("backupProblem = %#v, want 422 backup_setting_conflict", got)
	}
}
