// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package schedule_test

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
)

func TestKeySheetOverdue(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	at := func(d int) *time.Time { x := now.Add(-time.Duration(d) * 24 * time.Hour); return &x }
	enc := []byte(`{"mode":"shared-key"}`)
	cases := []struct {
		name string
		r    catalog.Repository
		want bool
	}{
		{"never checked", catalog.Repository{Encryption: enc}, true},
		{"checked a day ago", catalog.Repository{Encryption: enc, KeySheetCheckedAt: at(1)}, false},
		{"checked 90 days ago", catalog.Repository{Encryption: enc, KeySheetCheckedAt: at(90)}, false},
		{"checked 91 days ago", catalog.Repository{Encryption: enc, KeySheetCheckedAt: at(91)}, true},
		{"public key never checked", catalog.Repository{Encryption: []byte(`{"mode":"public-key"}`)}, true},
		{"no encryption", catalog.Repository{Encryption: []byte(`{"mode":"none"}`)}, false},
		{"no mode at all", catalog.Repository{}, false},
		{"retired", catalog.Repository{Encryption: enc, State: "retired"}, false},
	}
	for _, c := range cases {
		if got := schedule.KeySheetOverdue(c.r, 90, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
