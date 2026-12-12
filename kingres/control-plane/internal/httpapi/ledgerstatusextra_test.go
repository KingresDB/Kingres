// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func TestPublicationOfOneDatabase(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	p := api.LedgerPublication{Enabled: true, Logs: []api.LedgerPublicationLog{
		{Database: "a", State: "active", LastCheckpointAt: &t1},
		{Database: "a", State: "active", LastCheckpointAt: &t2},
		{Database: "b", State: "diverged"},
	}}
	a := publicationOf(p, "a")
	if a.State != "ok" || a.LastCheckpointAt == nil || !a.LastCheckpointAt.Equal(t2) {
		t.Errorf("a: %+v", a)
	}
	if b := publicationOf(p, "b"); b.State != "diverged" || b.LastCheckpointAt != nil {
		t.Errorf("b: %+v", b)
	}
	p.Enabled = false
	if o := publicationOf(p, "a"); o.State != "off" || o.Enabled {
		t.Errorf("off: %+v", o)
	}
}

func TestAnchoringOfTheEnabledTargets(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if a := anchoringOf(api.LedgerAnchorTargetList{}); a.State != "none" || a.Targets != 0 {
		t.Errorf("none: %+v", a)
	}
	l := api.LedgerAnchorTargetList{Items: []api.LedgerAnchorTarget{
		{Enabled: true, State: "ok", NewestAnchoredAt: &t1},
		{Enabled: true, State: "behind"},
		{Enabled: false, State: "failed"},
	}}
	a := anchoringOf(l)
	if a.State != "behind" || a.Targets != 2 || a.NewestAnchoredAt == nil || !a.NewestAnchoredAt.Equal(t1) {
		t.Errorf("behind: %+v", a)
	}
	l.Items[2].Enabled = true
	if a := anchoringOf(l); a.State != "failed" || a.Targets != 3 {
		t.Errorf("failed: %+v", a)
	}
}
