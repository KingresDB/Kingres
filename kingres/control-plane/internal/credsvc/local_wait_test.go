// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// lateRecords answers "not there" for the first misses reads and the record afterwards: the standby that applies the leader's write a moment after the push.
type lateRecords struct {
	misses int32
	reads  atomic.Int32
	rec    Record
}

func (r *lateRecords) Get(_ context.Context, _ string) (Record, bool, error) {
	if r.reads.Add(1) <= r.misses {
		return Record{}, false, nil
	}
	return r.rec, true, nil
}

func TestARecordThatArrivesLateIsWaitedFor(t *testing.T) {
	want := Record{ID: "s-late"}
	l := &Local{Records: &lateRecords{misses: 3, rec: want}, RecordWait: 5 * time.Second}
	start := time.Now()
	rec, ok, err := l.getRecordWaiting(context.Background(), "s-late")
	if err != nil || !ok || rec.ID != want.ID {
		t.Fatalf("a record that arrives after three reads: %v %v %v", rec, ok, err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the wait took %s", d)
	}
}

func TestARecordThatNeverArrivesIsRefusedAfterTheWait(t *testing.T) {
	l := &Local{Records: &lateRecords{misses: 1 << 30}, RecordWait: 300 * time.Millisecond}
	start := time.Now()
	_, ok, err := l.getRecordWaiting(context.Background(), "s-none")
	if err != nil || ok {
		t.Fatalf("no record: %v %v", ok, err)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 2*time.Second {
		t.Errorf("the wait took %s, want about 300ms", d)
	}
	l.RecordWait = -1
	start = time.Now()
	if _, ok, _ := l.getRecordWaiting(context.Background(), "s-none"); ok || time.Since(start) > 50*time.Millisecond {
		t.Errorf("a negative wait must not wait")
	}
}
