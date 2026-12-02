// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// F3-03: the leader's own silence is not the death of the server, and the check is aged to the last moment the old primary could have
// acted (decided by the owner on 2026-12-02: a vanished server is judged like a crashed one, the guard as strict as before).
func TestUnobservedAgeSubtractsOnlyWhatAMajorityDidNotHear(t *testing.T) {
	const lease, margin = 10 * time.Second, 3 * time.Second
	plain := 111 * time.Second
	// The leader alone has not heard the server for 110 s; another member heard it a second ago: the silence of a majority is that of the
	// second, which is below the lease, so nothing is subtracted.
	if got := UnobservedAge(plain, []time.Duration{110 * time.Second, time.Second}, 3, lease, margin); got != plain {
		t.Fatalf("a silence that only the leader has was subtracted: %v", got)
	}
	// Nobody else answered: the leader's silence stands alone.
	if got := UnobservedAge(plain, []time.Duration{110 * time.Second}, 3, lease, margin); got != plain {
		t.Fatalf("a silence without a majority of answers was subtracted: %v", got)
	}
	// A cluster of two servers has no majority of silences once one of them is dead (the survivor alone is one of two).
	if got := UnobservedAge(plain, []time.Duration{110 * time.Second}, 2, lease, margin); got != plain {
		t.Fatalf("one of two is a majority: %v", got)
	}
	// A majority (the leader and one other of three) has not heard it for 105 s at least: the primary lost its lease with them and
	// stopped within lease+margin of the last renewal, so 105-13 s are subtracted (the longest silence that a majority shares counts).
	if got := UnobservedAge(plain, []time.Duration{110 * time.Second, 105 * time.Second}, 3, lease, margin); got != plain-92*time.Second {
		t.Fatalf("the silence of a majority was not subtracted as designed: %v", got)
	}
	// A majority of five needs three.
	if got := UnobservedAge(plain, []time.Duration{100 * time.Second, 90 * time.Second}, 5, lease, margin); got != plain {
		t.Fatalf("two of five are no majority: %v", got)
	}
	if got := UnobservedAge(plain, []time.Duration{100 * time.Second, 90 * time.Second, 80 * time.Second}, 5, lease, margin); got != plain-67*time.Second {
		t.Fatalf("three of five are a majority: %v", got)
	}
	// A silence shorter than the lease and its margin changes nothing; one of exactly lease+margin changes nothing either (the cut is zero).
	if got := UnobservedAge(plain, []time.Duration{9 * time.Second, 9 * time.Second}, 3, lease, margin); got != plain {
		t.Fatalf("a silence below the lease was subtracted: %v", got)
	}
	if got := UnobservedAge(plain, []time.Duration{13 * time.Second, 13 * time.Second}, 3, lease, margin); got != plain {
		t.Fatalf("a silence of exactly lease+margin was subtracted: %v", got)
	}
	if got := UnobservedAge(plain, []time.Duration{14 * time.Second, 14 * time.Second}, 3, lease, margin); got != plain-time.Second {
		t.Fatalf("a silence one second over lease+margin: %v", got)
	}
	// The age never goes below zero, and a cut as large as the age leaves the plain age.
	if got := UnobservedAge(20*time.Second, []time.Duration{300 * time.Second, 300 * time.Second}, 3, lease, margin); got != 20*time.Second {
		t.Fatalf("a cut larger than the age: %v", got)
	}
	if got := UnobservedAge(20*time.Second, []time.Duration{33 * time.Second, 33 * time.Second}, 3, lease, margin); got != 20*time.Second {
		t.Fatalf("a cut as large as the age: %v", got)
	}
	// The case of a vanished server: a check that was 12 s old when the server went quiet is 50 s old at the failover, the majority has not
	// heard the server for 38 s: the check is aged to 12+13 = 25 s, under MaxCheckAge, as for a crash.
	if got := UnobservedAge(50*time.Second, []time.Duration{38 * time.Second, 38 * time.Second}, 3, lease, margin); got != 25*time.Second {
		t.Fatalf("got %v, want 25s", got)
	}
}

// The case that held the automatic failover of a vanished server: the check was current when the server went quiet, so the verdict is the
// one of a crash; a group that did not stream, or a check that was already old at the last contact, is still possible.
func TestAVanishedServerIsJudgedLikeACrashedOne(t *testing.T) {
	const lease, margin = 10 * time.Second, 3 * time.Second
	two := []Candidate{cand(1, "a", "0/20", "0/20", nil), cand(2, "b", "0/10", "0/10", nil)}
	age := UnobservedAge(50*time.Second, []time.Duration{38 * time.Second, 38 * time.Second}, 3, lease, margin)
	if ch := Choose(ChooseInput{Candidates: two, Facts: GroupFacts{SyncStreaming: true, LastKnownAge: 50 * time.Second}}); ch.Verdict != VerdictPossible {
		t.Fatalf("the uncorrected age gave %s", ch.Verdict)
	}
	if ch := Choose(ChooseInput{Candidates: two, Facts: GroupFacts{SyncStreaming: true, LastKnownAge: age}}); ch.Verdict != VerdictNone {
		t.Fatalf("the corrected age gave %s", ch.Verdict)
	}
	if ch := Choose(ChooseInput{Candidates: two, Facts: GroupFacts{SyncStreaming: false, LastKnownAge: age}}); ch.Verdict != VerdictPossible {
		t.Fatalf("a group without a streaming standby gave %s", ch.Verdict)
	}
	// A check that was 40 s old when the server went quiet is still too old: 40+13 s.
	old := UnobservedAge(91*time.Second, []time.Duration{51 * time.Second, 51 * time.Second}, 3, lease, margin)
	if ch := Choose(ChooseInput{Candidates: two, Facts: GroupFacts{SyncStreaming: true, LastKnownAge: old}}); ch.Verdict != VerdictPossible {
		t.Fatalf("a check that was old at the last contact gave %s (age %v)", ch.Verdict, old)
	}
}

// The silences are asked in parallel under one deadline: a member that does not answer costs the deadline once, however many there are.
func TestGatherSilencesWaitsOnceForMembersThatDoNotAnswer(t *testing.T) {
	var asked atomic.Int32
	start := time.Now()
	got := GatherSilences(context.Background(), []string{"a", "b", "c", "d"}, 300*time.Millisecond, func(ctx context.Context, m string) (time.Duration, bool) {
		asked.Add(1)
		if m == "a" {
			return 7 * time.Second, true
		}
		<-ctx.Done() // a member that does not answer
		return 0, false
	})
	if d := time.Since(start); d > time.Second {
		t.Fatalf("three silent members cost %s, want one deadline of 300 ms", d)
	}
	if asked.Load() != 4 || len(got) != 1 || got[0] != 7*time.Second {
		t.Fatalf("asked %d, got %v", asked.Load(), got)
	}
}
