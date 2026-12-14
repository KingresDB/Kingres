// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"encoding/hex"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// SummaryEvery is the least time between two writes of the summary of a mirror (lag and position) to its record.
const SummaryEvery = 5 * time.Second

// summarizer writes the lag and the position of a mirror to its record after a committed group, at most once in SummaryEvery. The mirror's page shows them and the keeper
// raises cdcBehind from the lag.
type summarizer struct {
	store Store
	id    int64
	now   func() time.Time
	last  time.Time
}

// positionText is the position of a progress row as the page shows it: the GTID set when the kind has one, else the order in hex.
func positionText(p cce.Position) string {
	if p.GTID != "" {
		return p.GTID
	}
	return hex.EncodeToString(p.Order)
}

// LagSeconds is the lag of a committed group: the clock minus the source commit time of its last transaction; nil when the source gave no time.
func lagOf(now time.Time, res applier.Result) *float64 {
	if res.LastCommit.IsZero() {
		return nil
	}
	l := now.Sub(res.LastCommit).Seconds()
	if l < 0 {
		l = 0
	}
	return &l
}

func (s *summarizer) committed(ctx context.Context, res applier.Result) error {
	now := s.now()
	if !s.last.IsZero() && now.Sub(s.last) < SummaryEvery {
		return nil
	}
	s.last = now
	return s.store.SetSummary(ctx, s.id, lagOf(now, res), positionText(res.Progress.Position))
}
