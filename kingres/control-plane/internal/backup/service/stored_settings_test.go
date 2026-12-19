// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"errors"
	"fmt"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// A stored document that does not validate is told apart from a request that does not: the first reaches the handler as it is (422 backup_setting_conflict), the second
// becomes the mistakes of the request (400 validation_failed).
func TestStoredSettingsThatDoNotValidateAreNotTheMistakesOfTheRequest(t *testing.T) {
	d := settings.Defaults()
	d.Archive.PushParallelism = 99
	stored := fmt.Errorf("%w: %w", catalog.ErrStoredSettingsInvalid, d.Validate())
	if got := settingsValidation(stored); !errors.Is(got, catalog.ErrStoredSettingsInvalid) {
		t.Errorf("a stored document that does not validate became %T %v", got, got)
	}
	var one *ValidationError
	var many *ValidationErrors
	got := settingsValidation(d.Validate())
	if !errors.As(got, &one) && !errors.As(got, &many) {
		t.Errorf("a refused request became %T %v", got, got)
	}
}
