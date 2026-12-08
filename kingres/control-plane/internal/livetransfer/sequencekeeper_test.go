// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type runsFactory struct {
	runs   map[int64]*OutRun
	opened []int64
}

func (f *runsFactory) Open(_ context.Context, id int64) (*OutRun, error) {
	f.opened = append(f.opened, id)
	r, ok := f.runs[id]
	if !ok {
		return nil, errors.New("no such transfer")
	}
	return r, nil
}

func TestTheKeeperSetsTheSequencesOfStreamingTransfersEveryFiveMinutes(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	r1, _, tg1, log1 := syncRun(t)
	r2, _, _, log2 := syncRun(t)
	f := &runsFactory{runs: map[int64]*OutRun{1: r1, 2: r2}}
	s := &SequenceSyncer{Now: func() time.Time { return now }}
	rows := []TransferRow{{ID: 1, State: StateStreaming}, {ID: 2, State: StateCopying}, {ID: 3, State: StateFailed}}
	done, err := s.Pass(context.Background(), rows, f)
	if err != nil || !reflect.DeepEqual(done, []int64{1}) || !reflect.DeepEqual(f.opened, []int64{1}) {
		t.Fatalf("%v %v %v", done, err, f.opened)
	}
	if len(setvals(*log1)) != 2 || len(setvals(*log2)) != 0 {
		t.Errorf("only the streaming transfer sets its sequences: %v %v", setvals(*log1), setvals(*log2))
	}
	// not again within five minutes, again after
	now = now.Add(4 * time.Minute)
	if done, _ := s.Pass(context.Background(), rows, f); len(done) != 0 {
		t.Errorf("set again after 4 minutes: %v", done)
	}
	now = now.Add(2 * time.Minute)
	tg1.seqs["public.a_seq"] = seq("", true, 5000, 1) // the target is ahead: nothing to lower
	if done, _ := s.Pass(context.Background(), rows, f); !reflect.DeepEqual(done, []int64{1}) {
		t.Errorf("not set after 6 minutes: %v", done)
	}
}

func TestOneTransfersFailureDoesNotStopTheOthersOrTheClock(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	r2, _, _, log2 := syncRun(t)
	f := &runsFactory{runs: map[int64]*OutRun{2: r2}} // transfer 1 cannot be opened
	s := &SequenceSyncer{Now: func() time.Time { return now }}
	rows := []TransferRow{{ID: 1, State: StateStreaming}, {ID: 2, State: StateStreaming}}
	done, err := s.Pass(context.Background(), rows, f)
	if err == nil || !reflect.DeepEqual(done, []int64{2}) || len(setvals(*log2)) != 2 {
		t.Fatalf("%v %v", done, err)
	}
	// review F12: the failed one is not opened at every pass, it is tried again after the interval
	f.opened = nil
	now = now.Add(time.Minute)
	_, _ = s.Pass(context.Background(), rows, f)
	if len(f.opened) != 0 {
		t.Errorf("a failing transfer was opened again after a minute: %v", f.opened)
	}
	now = now.Add(5 * time.Minute)
	_, _ = s.Pass(context.Background(), rows, f)
	if !reflect.DeepEqual(f.opened, []int64{1, 2}) {
		t.Errorf("opened %v", f.opened)
	}
}

type recordedSetting struct {
	id  int64
	err error
}

type fakeRecorder struct{ got []recordedSetting }

func (f *fakeRecorder) RecordSequences(_ context.Context, id int64, _ time.Time, _ SyncResult, err error) error {
	f.got = append(f.got, recordedSetting{id, err})
	return nil
}

// G6 of the fourth review: a run that cannot be opened is a failed setting that is recorded (the alert reads the record).
func TestARunThatCannotBeOpenedRecordsAFailedSetting(t *testing.T) {
	rec := &fakeRecorder{}
	s := &SequenceSyncer{Record: rec}
	f := &runsFactory{runs: map[int64]*OutRun{}}
	_, err := s.Pass(context.Background(), []TransferRow{{ID: 4, State: StateStreaming}}, f)
	if err == nil || len(rec.got) != 1 || rec.got[0].id != 4 || rec.got[0].err == nil {
		t.Fatalf("%v %+v", err, rec.got)
	}
}
