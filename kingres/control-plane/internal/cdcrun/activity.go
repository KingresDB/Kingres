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
	F *Inflight
}

// Next implements cce.Source.
func (s *activitySource) Next(ctx context.Context) (cce.Item, error) {
	if s.F != nil {
		if err := s.F.Wait(ctx); err != nil {
			return nil, err
		}
	}
	it, err := s.Source.Next(ctx)
	if err != nil {
		return it, err
	}
	switch v := it.(type) {
	case *cce.Txn:
		if s.F != nil {
			s.F.Add(v.Position.Order, v.EventCount())
		}
		if v.EventCount() > 0 {
			s.A.Data(time.Now(), v.Position.Order)
		} else {
			s.A.Beat(time.Now())
		}
	case *cce.Heartbeat:
		s.A.Beat(time.Now())
	}
	return it, nil
}

// Inflight bounds what the reading side may run ahead of the committed position: the events of the transactions that were delivered to the applier loop and are not committed
// yet. Without it the snapshot, whose chunks are transactions of thousands of rows that need only the marks of the log, was read hundreds of chunks ahead of the applier (found by
// the crash trial: 210000 rows read, 10000 committed), holding them in memory and re-reading them all after a crash. The bound counts events, so the small transactions of the
// stream are not slowed.
type Inflight struct {
	// Max is the most events in flight (default 40000); a transaction larger than that still passes alone.
	Max int

	mu   sync.Mutex
	q    []flightEntry
	sum  int
	wake chan struct{}
}

type flightEntry struct {
	order  []byte
	events int
}

func (f *Inflight) max() int {
	if f.Max > 0 {
		return f.Max
	}
	return 40000
}

// Add records a delivered transaction.
func (f *Inflight) Add(order []byte, events int) {
	f.mu.Lock()
	f.q = append(f.q, flightEntry{append([]byte(nil), order...), events})
	f.sum += events
	f.mu.Unlock()
}

// Committed forgets what is at or below the committed order and wakes the reader.
func (f *Inflight) Committed(order []byte) {
	f.mu.Lock()
	i := 0
	for ; i < len(f.q) && bytes.Compare(f.q[i].order, order) <= 0; i++ {
		f.sum -= f.q[i].events
	}
	f.q = f.q[i:]
	w := f.wake
	f.wake = nil
	f.mu.Unlock()
	if w != nil {
		close(w)
	}
}

// Wait blocks while more than Max events are in flight (a transaction that is alone in flight never blocks, so the applier can always take what is there).
func (f *Inflight) Wait(ctx context.Context) error {
	for {
		f.mu.Lock()
		if f.sum <= f.max() || len(f.q) <= 1 {
			f.mu.Unlock()
			return nil
		}
		if f.wake == nil {
			f.wake = make(chan struct{})
		}
		w := f.wake
		f.mu.Unlock()
		select {
		case <-w:
		case <-time.After(time.Second): // a safety net: the committed position is also moved by a group that commits without waking this reader
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
