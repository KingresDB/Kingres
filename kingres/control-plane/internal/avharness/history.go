// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package avharness is the test harness of phase 8, part 1 (atomic visibility of distributed transactions;
// docs/design/phase8-atomic-visibility.md, increment P8-T): a Jepsen-style workload that writes distributed
// transactions over several shard groups and reads across groups, a checker of the recorded history that
// detects fractured reads, nemeses (faults) that run beside the workload, and negative controls that prove the
// harness can see the anomaly it is there to catch. README.md describes how to run it and what a report means.
//
// The pieces: this file is the history format; checker.go the checker; store.go the interface to a database;
// memstore.go a fake in-memory store (with switchable bugs) used to test the harness itself; workload.go the
// generator; pgstore.go the store over a real cluster; nemesis*.go the faults; the *_test.go files the tests.
package avharness

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"
)

// Event types of a client operation. An operation is an invoke event and, later, exactly one completion on the
// same process: ok (it certainly took effect: a write committed, a read returned), fail (it certainly did not
// take effect: a write was rolled back or refused before the commit was sent; a read that failed), or info (it is
// not known whether it took effect: an error at or after COMMIT, a lost connection, a timeout).
const (
	Invoke       = "invoke"
	OK           = "ok"
	Fail         = "fail"
	Info         = "info"
	NemesisEvent = "nemesis" // a fault started or stopped; not an operation
)

// Operation names (the F field of an event).
const (
	FWrite     = "write"      // one distributed transaction that inserts rows with unique keys at several groups
	FRetire    = "retire"     // one distributed transaction that deletes every row of an earlier write
	FRead      = "read"       // one cross-group read statement
	FFinalRead = "final-read" // the read of everything after the workload stopped and the faults were healed
)

// Row is one planned row of a write: its unique key and the group the key lives in.
type Row struct {
	K int64 `json:"k"`
	G int   `json:"g"`
}

// Seen is what one read returned for one transaction: the keys of its rows (a key twice means a duplicate).
type Seen struct {
	Tx   int64   `json:"tx"`
	Keys []int64 `json:"keys"`
}

// Event is one line of the history.
type Event struct {
	Index   int64   `json:"i"`               // position in the history, assigned by the recorder
	TimeNS  int64   `json:"t"`               // nanoseconds since the start of the run (monotonic clock of the harness)
	Process int     `json:"p"`               // the client; -1 for the nemesis
	Type    string  `json:"type"`            // Invoke, OK, Fail, Info or Nemesis
	F       string  `json:"f"`               // FWrite, FRetire, FRead, FFinalRead, or the name of the nemesis
	Tx      int64   `json:"tx,omitempty"`    // write: the transaction value; retire: the transaction it deletes
	Rows    []Row   `json:"rows,omitempty"`  // write and retire, on the invoke event: the rows
	Seen    []Seen  `json:"seen,omitempty"`  // read, on the ok event: what was returned
	Lo      int64   `json:"lo,omitempty"`    // read, on the invoke event: the statement covers every transaction value >= Lo
	Txs     []int64 `json:"txs,omitempty"`   // read, on the invoke event: ... or exactly these transactions (all their keys)
	Shape   string  `json:"shape,omitempty"` // the statement shape of the operation
	Via     int     `json:"via,omitempty"`   // the node whose entry point the client used
	Err     string  `json:"err,omitempty"`   // fail and info: the error
	Note    string  `json:"note,omitempty"`  // nemesis: what was done
}

// Recorder collects the events of a run. It is safe for concurrent use.
type Recorder struct {
	mu     sync.Mutex
	start  time.Time
	events []Event
	out    *bufio.Writer
}

// NewRecorder starts a history. When w is not nil every event is also written to it as one JSON line.
func NewRecorder(w io.Writer) *Recorder {
	r := &Recorder{start: time.Now()}
	if w != nil {
		r.out = bufio.NewWriterSize(w, 1<<16)
	}
	return r
}

// Add appends the event, sets its index and time, and returns the index.
func (r *Recorder) Add(e Event) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	e.Index = int64(len(r.events))
	e.TimeNS = time.Since(r.start).Nanoseconds()
	r.events = append(r.events, e)
	if r.out != nil {
		b, _ := json.Marshal(e)
		_, _ = r.out.Write(b)
		_ = r.out.WriteByte('\n')
	}
	return e.Index
}

// Events returns a copy of the history so far.
func (r *Recorder) Events() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.events...)
}

// Flush writes what is buffered to the output.
func (r *Recorder) Flush() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.out == nil {
		return nil
	}
	return r.out.Flush()
}

// WriteHistory writes events as JSON lines.
func WriteHistory(w io.Writer, events []Event) error {
	bw := bufio.NewWriter(w)
	for _, e := range events {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		_, _ = bw.Write(b)
		_ = bw.WriteByte('\n')
	}
	return bw.Flush()
}

// ReadHistory reads a history written as JSON lines.
func ReadHistory(r io.Reader) ([]Event, error) {
	var out []Event
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<28)
	for line := 1; sc.Scan(); line++ {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var e Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("history line %d: %w", line, err)
		}
		out = append(out, e)
	}
	return out, sc.Err()
}
