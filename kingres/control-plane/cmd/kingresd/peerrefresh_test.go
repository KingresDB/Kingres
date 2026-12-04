// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"testing"
)

type recordingCaller struct {
	calls []string
	fail  map[string]error
}

func (r *recordingCaller) Do(_ context.Context, server, method, path string, in, out any) error {
	r.calls = append(r.calls, method+" "+server+path)
	return r.fail[server]
}

func TestNotifyEachSkipsSelfAndSurvivesFailures(t *testing.T) {
	c := &recordingCaller{fail: map[string]error{"b": errors.New("404"), "c": errors.New("down")}}
	notifyEach(context.Background(), []string{"a", "b", "c", "d"}, "a", c, nil)
	want := []string{"POST b/peers/refresh", "POST c/peers/refresh", "POST d/peers/refresh"}
	if len(c.calls) != len(want) {
		t.Fatalf("%v", c.calls)
	}
	for i := range want {
		if c.calls[i] != want[i] {
			t.Errorf("%v", c.calls)
		}
	}
}

func TestNotifyEachStopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := &recordingCaller{}
	notifyEach(ctx, []string{"a", "b"}, "x", c, nil)
	if len(c.calls) != 0 {
		t.Errorf("%v", c.calls)
	}
}
