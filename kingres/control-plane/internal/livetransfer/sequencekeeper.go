// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"sync"
	"time"
)

// SequenceSyncer sets the sequences of every streaming transfer (design section 27.16). The cutover and the finish operations are not in the 0.4.0 contract, so no task can
// run their steps; the keeper sets the values itself, at most once per Every for each transfer (the first pass sets at once), and the report says so. The time of the last
// setting is kept in memory: after a restart of the leader the first pass sets again, which changes nothing that is already set (a value is never lowered).
type SequenceSyncer struct {
	Every time.Duration
	Now   func() time.Time
	// Record keeps the result of each setting in the record of the transfer (nil: nothing is kept).
	Record SequencesRecorder

	mu   sync.Mutex
	last map[int64]time.Time
}

// Pass sets the sequences of the transfers that stream and are due. It returns the ids it set (also those that had nothing to set) and the first error; one transfer's
// error never stops the others.
func (s *SequenceSyncer) Pass(ctx context.Context, rows []TransferRow, f RunFactory) ([]int64, error) {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	every := s.Every
	if every <= 0 {
		every = SequenceSyncMinutes * time.Minute
	}
	s.mu.Lock()
	if s.last == nil {
		s.last = map[int64]time.Time{}
	}
	live := map[int64]bool{}
	for _, t := range rows {
		live[t.ID] = true
	}
	for id := range s.last {
		if !live[id] {
			delete(s.last, id)
		}
	}
	s.mu.Unlock()
	var done []int64
	var first error
	for _, t := range rows {
		if t.State != StateStreaming {
			continue
		}
		s.mu.Lock()
		at, seen := s.last[t.ID]
		s.mu.Unlock()
		if seen && now().Sub(at) < every {
			continue
		}
		// a failing transfer is tried again after Every, like a good one (review F12): it must not open every group and the target at every pass
		s.mu.Lock()
		s.last[t.ID] = now()
		s.mu.Unlock()
		err := s.one(ctx, t.ID, f)
		if err != nil {
			first = firstErr(first, err)
			continue
		}
		done = append(done, t.ID)
	}
	return done, first
}

// SequenceDeadline is the time that one transfer's setting may take: a group or a target that hangs must not hold the pass of the keeper.
const SequenceDeadline = time.Minute

func (s *SequenceSyncer) one(ctx context.Context, id int64, f RunFactory) error {
	ctx, cancel := context.WithTimeout(ctx, SequenceDeadline)
	defer cancel()
	run, err := f.Open(ctx, id)
	if err != nil {
		// a run that cannot be opened is a failed setting too: it is recorded, so the alert is raised (fourth review G6)
		if s.Record != nil {
			_ = s.Record.RecordSequences(context.WithoutCancel(ctx), id, time.Now(), SyncResult{}, err)
		}
		return err
	}
	defer CloseTarget(ctx, run)
	res, err := run.SyncSequences(ctx)
	if s.Record != nil {
		_ = s.Record.RecordSequences(context.WithoutCancel(ctx), id, time.Now(), res, err)
	}
	return err
}
