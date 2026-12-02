// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"testing"
	"time"
)

// F3-03, decided by the owner on 2026-12-02: the age of the check that the verdict reads is the age at the last contact of a
// majority with the server, so a server that vanished is judged like one that crashed. The leader's own silence is not the death
// of the server.
func TestUnobservedAgeIsTheAgeOfTheCheckAtTheLastContactOfAMajority(t *testing.T) {
	plain := 111 * time.Second
	// The leader alone has not heard the server for 110 s; another member heard it a second ago: the contact of the majority is that one, and the age
	// at it is still 110 s, far over MaxCheckAge.
	if got := UnobservedAge(plain, []time.Duration{110 * time.Second, time.Second}, 3); got != plain-time.Second {
		t.Fatalf("a silence that only the leader has was subtracted: %v", got)
	}
	// Nobody else answered: the leader's silence stands alone.
	if got := UnobservedAge(plain, []time.Duration{110 * time.Second}, 3); got != plain {
		t.Fatalf("a silence without a majority of answers was subtracted: %v", got)
	}
	// A majority (the leader and one other of three) has not heard it for 105 s at least: the age is the age at that contact. The
	// longest silence that a majority shares counts (105, not 110).
	if got := UnobservedAge(plain, []time.Duration{110 * time.Second, 105 * time.Second}, 3); got != plain-105*time.Second {
		t.Fatalf("the silence of a majority was not subtracted as decided: %v", got)
	}
	// A majority of five needs three.
	if got := UnobservedAge(plain, []time.Duration{100 * time.Second, 90 * time.Second}, 5); got != plain {
		t.Fatalf("two of five are no majority: %v", got)
	}
	if got := UnobservedAge(plain, []time.Duration{100 * time.Second, 90 * time.Second, 80 * time.Second}, 5); got != plain-80*time.Second {
		t.Fatalf("three of five are a majority: %v", got)
	}
	// A silence of nothing changes nothing.
	if got := UnobservedAge(plain, []time.Duration{0, 0}, 3); got != plain {
		t.Fatalf("no silence was subtracted: %v", got)
	}
	// A silence that is not shorter than the age says nothing (the check is newer than the last contact): the plain age stays, it is never negative.
	if got := UnobservedAge(20*time.Second, []time.Duration{300 * time.Second, 300 * time.Second}, 3); got != 20*time.Second {
		t.Fatalf("a silence larger than the age: %v", got)
	}
	if got := UnobservedAge(20*time.Second, []time.Duration{20 * time.Second, 20 * time.Second}, 3); got != 20*time.Second {
		t.Fatalf("a silence as long as the age: %v", got)
	}
	// No lease or margin is added: a server silent for 35 s whose check is 50 s old was checked 15 s before the contact.
	if got := UnobservedAge(50*time.Second, []time.Duration{35 * time.Second, 35 * time.Second}, 3); got != 15*time.Second {
		t.Fatalf("got %v, want 15s", got)
	}
}

// The case that held the automatic failover of a vanished server: a check that is older than MaxCheckAge now, but was 15 s old at the
// last contact, gives the same verdict as for a server that crashed.
func TestAVanishedServerIsJudgedLikeACrashedOne(t *testing.T) {
	two := []Candidate{cand(1, "a", "0/20", "0/20", nil), cand(2, "b", "0/10", "0/10", nil)}
	age := UnobservedAge(50*time.Second, []time.Duration{35 * time.Second, 35 * time.Second}, 3)
	if ch := Choose(ChooseInput{Candidates: two, Facts: GroupFacts{SyncStreaming: true, LastKnownAge: 50 * time.Second}}); ch.Verdict != VerdictPossible {
		t.Fatalf("the uncorrected age gave %s", ch.Verdict)
	}
	if ch := Choose(ChooseInput{Candidates: two, Facts: GroupFacts{SyncStreaming: true, LastKnownAge: age}}); ch.Verdict != VerdictNone {
		t.Fatalf("the corrected age gave %s", ch.Verdict)
	}
	// As strict as before: a group that did not stream a synchronous standby at its last contact is still possible, whatever the age.
	if ch := Choose(ChooseInput{Candidates: two, Facts: GroupFacts{SyncStreaming: false, LastKnownAge: age}}); ch.Verdict != VerdictPossible {
		t.Fatalf("a group without a streaming standby gave %s", ch.Verdict)
	}
}
