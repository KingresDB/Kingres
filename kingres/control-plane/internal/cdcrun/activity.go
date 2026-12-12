// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// Activity is what the cutover's proof of the level needs to know of a running stream (design section 6 (b), part 3): when the stream last delivered anything (it is alive) and
// when it last delivered a transaction with an event of a selected table, with the position of that transaction. It lives in memory on the leader: a new leader starts
// with an empty one (Since reports the start), so a proof made before it is never reused.
type Activity struct {
	mu       sync.Mutex
	started  time.Time
	lastBeat time.Time
	lastData time.Time
	dataPos  []byte
}

// NewActivity makes an Activity that began at the given time.
func NewActivity(now time.Time) *Activity { return &Activity{started: now} }

// View is a copy of the state of an Activity.
type View struct {
	Started, LastBeat, LastData time.Time
	// DataOrder is the order of the position of the last transaction with an event.
	DataOrder []byte
}

// Beat records that the stream delivered an item.
func (a *Activity) Beat(now time.Time) {
	a.mu.Lock()
	a.lastBeat = now
	a.mu.Unlock()
}

// Data records a transaction with events of a selected table at a position.
func (a *Activity) Data(now time.Time, order []byte) {
	a.mu.Lock()
	a.lastBeat, a.lastData = now, now
	a.dataPos = append(a.dataPos[:0], order...)
	a.mu.Unlock()
}

// View returns a copy.
func (a *Activity) View() View {
	a.mu.Lock()
	defer a.mu.Unlock()
	return View{Started: a.started, LastBeat: a.lastBeat, LastData: a.lastData, DataOrder: append([]byte(nil), a.dataPos...)}
}

// DataAbove says whether a transaction with events was delivered at a position above the order (the point P of the level).
func (v View) DataAbove(order []byte) bool {
	return !v.LastData.IsZero() && bytes.Compare(v.DataOrder, order) > 0
}

// activitySource wraps the source the applier loop reads, so that every item is a beat and every transaction with events is data.
type activitySource struct {
	cce.Source
	A *Activity
}

// Next implements cce.Source.
func (s *activitySource) Next(ctx context.Context) (cce.Item, error) {
	it, err := s.Source.Next(ctx)
	if err != nil {
		return it, err
	}
	switch v := it.(type) {
	case *cce.Txn:
		if len(v.Events) > 0 {
			s.A.Data(time.Now(), v.Position.Order)
		} else {
			s.A.Beat(time.Now())
		}
	case *cce.Heartbeat:
		s.A.Beat(time.Now())
	}
	return it, nil
}
