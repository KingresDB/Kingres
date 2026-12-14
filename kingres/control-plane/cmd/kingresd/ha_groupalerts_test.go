// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/supervise"
)

// The hold is longer than the longest pause of a crash loop: the leader sees a loop on another server only as a primary that answers between its crashes, and
// an alert that closes within a pause would open and close again and again.
func TestTheHoldOfTheAlertIsLongerThanTheLongestLoopPause(t *testing.T) {
	if hold := time.Duration(groupAlertHold) * groupAlertEvery; hold <= supervise.DefaultMaxPause {
		t.Fatalf("the alert is held for %v, not longer than the longest loop pause %v", hold, supervise.DefaultMaxPause)
	}
}

// A group stays in the alerts for groupAlertHold looks after its primary answers (a crash loop answers between its crashes), then it leaves; a group
// whose primary crashes in a loop on this server is listed although it answers now.
func TestTheAlertOfAGroupStaysOpenForAFewLooksAfterItAnswers(t *testing.T) {
	st := &groupAlertState{}
	if c := st.conditions([]int32{2}, nil); len(c) != 1 || c[0].Subject != "cluster|group:2" {
		t.Fatalf("a group that is down: %v", c)
	}
	for i := 0; i < groupAlertHold; i++ {
		if c := st.conditions(nil, nil); len(c) != 1 {
			t.Fatalf("look %d after the recovery: the alert was closed early: %v", i, c)
		}
	}
	if c := st.conditions(nil, nil); len(c) != 0 {
		t.Fatalf("the alert stays open for ever: %v", c)
	}
	if c := st.conditions(nil, []int32{3}); len(c) != 1 || c[0].Subject != "cluster|group:3" {
		t.Fatalf("a primary in a crash loop that answers now: %v", c)
	}
}

// The log line about an alert that cannot be stored is rate limited.
func TestTheWarningAboutAnAlertThatCannotBeStoredIsRateLimited(t *testing.T) {
	st := &groupAlertState{}
	now := time.Unix(1_700_000_000, 0)
	if !st.warnDue(now) || st.warnDue(now.Add(time.Minute)) || !st.warnDue(now.Add(groupAlertWarnEvery)) {
		t.Fatal("the warning is not limited to once in groupAlertWarnEvery")
	}
}
