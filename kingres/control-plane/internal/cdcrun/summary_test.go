// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

type sumStore struct {
	Store
	lags []*float64
	pos  []string
}

func (s *sumStore) SetSummary(_ context.Context, _ int64, lag *float64, pos string) error {
	s.lags, s.pos = append(s.lags, lag), append(s.pos, pos)
	return nil
}

func TestTheSummaryCarriesTheLagAndIsWrittenAtMostEveryFiveSeconds(t *testing.T) {
	st := &sumStore{}
	now := time.Date(2026, 12, 13, 10, 0, 30, 0, time.UTC)
	s := &summarizer{store: st, id: 1, now: func() time.Time { return now }}
	res := applier.Result{LastCommit: now.Add(-42 * time.Second)}
	res.Progress.Position = cce.Position{Order: []byte{0x01, 0xab}}
	if err := s.committed(context.Background(), res); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	_ = s.committed(context.Background(), res)
	now = now.Add(4 * time.Second)
	_ = s.committed(context.Background(), res)
	if len(st.lags) != 2 || *st.lags[0] != 42 || st.pos[0] != "01ab" {
		t.Fatalf("writes %v %v", st.lags, st.pos)
	}
	if lagOf(now, applier.Result{}) != nil {
		t.Error("a group without a commit time has no lag")
	}
}
