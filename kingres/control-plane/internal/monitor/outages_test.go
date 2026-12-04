// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package monitor

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

type written struct{ since, until time.Time }

func recorder(out *[]written, fail error) func(since, until time.Time) error {
	return func(since, until time.Time) error {
		if fail != nil {
			return fail
		}
		*out = append(*out, written{since, until})
		return nil
	}
}

// The end of a kept outage is the time the instance came back, not the time of the later write.
func TestKeptOutageKeepsItsEnd(t *testing.T) {
	var o outageList
	log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	o.add(log, t0, t0.Add(time.Minute))
	var got []written
	if ro, _ := o.flush(recorder(&got, readOnlyErr())); !ro || len(o.list) != 1 {
		t.Fatalf("read-only: ro %v, kept %d, want true and 1", ro, len(o.list))
	}
	if ro, err := o.flush(recorder(&got, nil)); ro || err != nil {
		t.Fatalf("writable: %v %v", ro, err)
	}
	if len(got) != 1 || !got[0].since.Equal(t0) || !got[0].until.Equal(t0.Add(time.Minute)) || len(o.list) != 0 {
		t.Errorf("written %+v, kept %d", got, len(o.list))
	}
}

// Two outages in one read-only spell are two records, not one merged outage.
func TestTwoOutagesInOneReadOnlySpell(t *testing.T) {
	var o outageList
	log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	o.add(log, t0, t0.Add(time.Minute))
	var got []written
	o.flush(recorder(&got, readOnlyErr()))
	o.add(log, t0.Add(time.Hour), t0.Add(time.Hour+time.Minute))
	o.flush(recorder(&got, nil))
	if len(got) != 2 || !got[0].until.Equal(t0.Add(time.Minute)) || !got[1].since.Equal(t0.Add(time.Hour)) {
		t.Errorf("written %+v", got)
	}
}

func TestKeptOutagesAreBounded(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	var o outageList
	for i := 0; i < MaxKeptOutages+5; i++ {
		s := t0.Add(time.Duration(i) * time.Hour)
		o.add(log, s, s.Add(time.Minute))
	}
	if len(o.list) != MaxKeptOutages || !o.list[0].since.Equal(t0.Add(5*time.Hour)) {
		t.Errorf("kept %d, first %v", len(o.list), o.list[0].since)
	}
	if c := strings.Count(buf.String(), "oldest are dropped"); c != 1 {
		t.Errorf("the drop was logged %d times, want once", c)
	}
}

// An outage that fails for another reason is dropped; the others are still written.
func TestOtherErrorDropsOnlyThatOutage(t *testing.T) {
	var o outageList
	log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	o.add(log, t0, t0.Add(time.Minute))
	o.add(log, t0.Add(time.Hour), t0.Add(time.Hour+time.Minute))
	calls := 0
	_, err := o.flush(func(since, until time.Time) error {
		calls++
		if calls == 1 {
			return errors.New("boom")
		}
		return nil
	})
	if err == nil || calls != 2 || len(o.list) != 0 {
		t.Errorf("err %v calls %d kept %d", err, calls, len(o.list))
	}
}
