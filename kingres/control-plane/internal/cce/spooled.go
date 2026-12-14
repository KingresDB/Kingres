// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cce

import "io"

// EventStream reads the events of a spooled transaction in order. Next returns io.EOF after the last one. Close must be called before the transaction is released.
type EventStream interface {
	Next() (Event, error)
	Close() error
}

// SpooledEvents are the events of a transaction that the receiver kept on disk (design section 24, the spool) because the transaction is larger than the memory
// the receiver may use for one. The producer of the Txn owns the storage and removes it after the cluster transaction is acknowledged (Release); a consumer reads
// the events with Open as often as it needs (a retry reads them again) and never keeps them all in memory.
type SpooledEvents interface {
	// Open starts a new read from the first event.
	Open() (EventStream, error)
	// Len is the number of events.
	Len() int
	// Release removes the storage. It is called by the producer on Ack; calling it twice is harmless.
	Release() error
}

// EventCount is the number of events of the transaction, spooled or not.
func (t *Txn) EventCount() int {
	if t.Spooled != nil {
		return t.Spooled.Len()
	}
	return len(t.Events)
}

// EachEvent calls fn for every event in order, from memory or from the spool, and stops at the first error of fn. The event is valid during the call only
// when the transaction is spooled.
func (t *Txn) EachEvent(fn func(*Event) error) error {
	if t.Spooled == nil {
		for i := range t.Events {
			if err := fn(&t.Events[i]); err != nil {
				return err
			}
		}
		return nil
	}
	st, err := t.Spooled.Open()
	if err != nil {
		return err
	}
	for {
		ev, err := st.Next()
		if err == io.EOF {
			return st.Close()
		}
		if err == nil {
			err = fn(&ev)
		}
		if err != nil {
			_ = st.Close()
			return err
		}
	}
}

// Load reads every event of a spooled transaction into Events (for a consumer that has not learned EachEvent; it defeats the spool's purpose, so the memory is
// the consumer's to bound). A transaction that is not spooled is returned as it is.
func (t *Txn) Load() error {
	if t.Spooled == nil {
		return nil
	}
	evs := make([]Event, 0, t.Spooled.Len())
	if err := t.EachEvent(func(e *Event) error { evs = append(evs, *e); return nil }); err != nil {
		return err
	}
	t.Events = evs
	return nil
}
