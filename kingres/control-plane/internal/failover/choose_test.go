// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"strings"
	"testing"
	"time"
)

func cand(id int64, server, recv, replay string, mod func(*Candidate)) Candidate {
	c := Candidate{StandbyID: id, Server: server, Readable: true, Pos: Position{Server: server, InRecovery: true, Timeline: 3, ReceiveLsn: recv, ReplayLsn: replay, SystemIdentifier: "77"}}
	if mod != nil {
		mod(&c)
	}
	return c
}

var goodFacts = GroupFacts{SyncStreaming: true, LastKnownAge: 5 * time.Second}

func TestFlushedIsTheLargerOfReceiveAndReplay(t *testing.T) {
	for _, tc := range []struct {
		recv, replay string
		want         uint64
		ok           bool
	}{
		{"0/5000000", "0/4000000", 0x5000000, true},
		{"", "0/4000000", 0x4000000, true}, // no walreceiver since the start: ReceiveLsn is empty
		{"0/4000000", "0/5000000", 0x5000000, true},
		{"1/0", "0/FFFFFFFF", 0x100000000, true},
		{"", "", 0, false},
		{"garbage", "", 0, false},
	} {
		got, ok := Position{ReceiveLsn: tc.recv, ReplayLsn: tc.replay}.Flushed()
		if got != tc.want || ok != tc.ok {
			t.Errorf("Flushed(%q, %q) = %x %v", tc.recv, tc.replay, got, ok)
		}
	}
}

func TestChooseOrder(t *testing.T) {
	sync := func(c *Candidate) { c.SyncState = "sync" }
	pref := func(c *Candidate) { c.Preferred = true }
	for _, tc := range []struct {
		name  string
		cands []Candidate
		want  int64
	}{
		{"highest receive position", []Candidate{cand(1, "a", "0/10", "0/10", nil), cand(2, "b", "0/20", "0/10", nil)}, 2},
		{"empty receive position uses replay", []Candidate{cand(1, "a", "", "0/30", nil), cand(2, "b", "0/20", "0/10", nil)}, 1},
		{"a tie goes to the synchronous standby", []Candidate{cand(1, "a", "0/10", "0/10", nil), cand(2, "b", "0/10", "0/10", sync)}, 2},
		{"then to the preferred server", []Candidate{cand(1, "a", "0/10", "0/10", nil), cand(2, "b", "0/10", "0/10", pref)}, 2},
		{"then to the nearest in the ring", []Candidate{cand(1, "a", "0/10", "0/10", func(c *Candidate) { c.RingDist = 2 }), cand(2, "b", "0/10", "0/10", func(c *Candidate) { c.RingDist = 1 })}, 2},
		{"then to the lowest id", []Candidate{cand(5, "a", "0/10", "0/10", nil), cand(3, "b", "0/10", "0/10", nil)}, 3},
		{"a standby on an older timeline never wins", []Candidate{cand(1, "a", "0/99", "0/99", func(c *Candidate) { c.Pos.Timeline = 2 }), cand(2, "b", "0/10", "0/10", nil)}, 2},
		{"a standby that is not in recovery is not eligible", []Candidate{cand(1, "a", "0/99", "0/99", func(c *Candidate) { c.Pos.InRecovery = false }), cand(2, "b", "0/10", "0/10", nil)}, 2},
	} {
		ch := Choose(ChooseInput{Candidates: tc.cands, Facts: goodFacts})
		if ch.Chosen == nil || ch.Chosen.StandbyID != tc.want {
			t.Errorf("%s: chose %+v, want %d", tc.name, ch.Chosen, tc.want)
		}
	}
}

func TestChooseIsAPureFunctionOfItsInput(t *testing.T) {
	in := ChooseInput{Candidates: []Candidate{cand(2, "b", "0/10", "0/10", nil), cand(1, "a", "0/10", "0/10", nil)}, Facts: goodFacts}
	a, b := Choose(in), Choose(in)
	if a.Chosen.StandbyID != b.Chosen.StandbyID || a.Chosen.StandbyID != 1 {
		t.Fatalf("%d %d", a.Chosen.StandbyID, b.Chosen.StandbyID)
	}
	if in.Candidates[0].StandbyID != 2 {
		t.Fatal("the input was reordered")
	}
}

func TestVerdicts(t *testing.T) {
	two := []Candidate{cand(1, "a", "0/20", "0/20", nil), cand(2, "b", "0/10", "0/10", nil)}
	for _, tc := range []struct {
		name   string
		cands  []Candidate
		target string
		facts  GroupFacts
		want   string
	}{
		{"a synchronous standby streamed, no async database", two, "", goodFacts, VerdictNone},
		{"an async database", two, "", GroupFacts{SyncStreaming: true, LastKnownAge: time.Second, AsyncDatabases: []string{"shop"}}, VerdictAsyncOnly},
		{"the group ran without a synchronous standby", two, "", GroupFacts{LastKnownAge: time.Second}, VerdictPossible},
		{"the last check is too old", two, "", GroupFacts{SyncStreaming: true, LastKnownAge: time.Minute}, VerdictPossible},
		{"the target is behind the best", two, "b", goodFacts, VerdictPossible},
		{"the target is the best", two, "a", goodFacts, VerdictNone},
		{"a ready standby cannot be read", append([]Candidate{{StandbyID: 3, Server: "c"}}, two...), "", goodFacts, VerdictUnknown},
		{"the target is not a candidate", two, "zzz", goodFacts, VerdictUnknown},
		{"the check is exactly as old as MaxCheckAge", two, "", GroupFacts{SyncStreaming: true, LastKnownAge: MaxCheckAge}, VerdictNone},
		{"the check is a second older than MaxCheckAge", two, "", GroupFacts{SyncStreaming: true, LastKnownAge: MaxCheckAge + time.Second}, VerdictPossible},
		{"the age is negative", two, "", GroupFacts{SyncStreaming: true, LastKnownAge: -time.Second}, VerdictPossible},
		{"an unreadable standby and a group without a streaming standby: unknown wins", append([]Candidate{{StandbyID: 3, Server: "c"}}, two...), "", GroupFacts{LastKnownAge: time.Second}, VerdictUnknown},
		{"the target is behind and the group did not stream", two, "b", GroupFacts{LastKnownAge: time.Second}, VerdictPossible},
		{"an async database and a stale check", two, "", GroupFacts{SyncStreaming: true, LastKnownAge: time.Minute, AsyncDatabases: []string{"shop"}}, VerdictPossible},
	} {
		ch := Choose(ChooseInput{Candidates: tc.cands, Target: tc.target, Facts: tc.facts})
		if ch.Verdict != tc.want {
			t.Errorf("%s: verdict %s (%s), want %s", tc.name, ch.Verdict, ch.Message, tc.want)
		}
	}
	if Accepts(VerdictPossible, false) || !Accepts(VerdictPossible, true) || !Accepts(VerdictNone, false) {
		t.Error("Accepts")
	}
}

// The standby that streamed synchronously reports an older timeline (a server of an earlier release does, for minutes after it followed its primary to a new
// one): the best of the others is not called free of loss.
func TestASynchronousStandbyThatIsRuledOutIsNotForgotten(t *testing.T) {
	for _, state := range []string{"sync", "quorum", "potential", "async", ""} {
		older := cand(1, "a", "0/99", "0/99", func(c *Candidate) { c.Pos.Timeline, c.SyncState = 2, state })
		in := ChooseInput{Candidates: []Candidate{older, cand(2, "b", "0/10", "0/10", nil)}, Facts: goodFacts}
		want := VerdictNone
		if state == "sync" || state == "quorum" {
			want = VerdictUnknown
		}
		ch := Choose(in)
		if ch.Chosen == nil || ch.Chosen.StandbyID != 2 || ch.Verdict != want {
			t.Errorf("%q: chose %+v, verdict %s (%s), want %s", state, ch.Chosen, ch.Verdict, ch.Message, want)
		}
		if want == VerdictUnknown && !strings.Contains(ch.Message, "a streamed synchronously at the last check and is ruled out now (it is on an older timeline)") {
			t.Errorf("%q: %s", state, ch.Message)
		}
		in.Target = "a"
		if ch := Choose(in); ch.Chosen != nil || !strings.HasSuffix(ch.Message, "is not an eligible candidate: it is on an older timeline") {
			t.Errorf("%q as the target: %+v %s", state, ch.Chosen, ch.Message)
		}
	}
}

func TestNoEligibleStandby(t *testing.T) {
	ch := Choose(ChooseInput{Candidates: []Candidate{{StandbyID: 1, Server: "a"}}, Facts: goodFacts})
	if ch.Chosen != nil || ch.Verdict != VerdictUnknown {
		t.Fatalf("%+v", ch)
	}
	if ch.Ineligible[1] == "" {
		t.Fatal("no reason")
	}
}

// Issue 85: a check that saw a synchronous standby streaming and a check that saw none are told apart in the verdict, the first one names the
// check, its age, the limit and the time that was added for the old primary, and the limit is standby-sync-grace when that is longer than MaxCheckAge.
func TestStaleCheckAndNoStandbyAreTold(t *testing.T) {
	two := []Candidate{cand(1, "a", "0/20", "0/20", nil)}
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	stale := GroupFacts{SyncStreaming: true, LastKnownAge: 40 * time.Second, CheckedAt: at, Window: 35 * time.Second}
	ch := Choose(ChooseInput{Candidates: two, Facts: stale})
	if ch.Verdict != VerdictPossible {
		t.Fatalf("verdict %s", ch.Verdict)
	}
	for _, want := range []string{"saw a synchronous standby streaming", "10:00:00 UTC", "40 s", "over the limit of 30 s", "35 s of that"} {
		if !strings.Contains(ch.Message, want) {
			t.Errorf("the message lacks %q: %s", want, ch.Message)
		}
	}
	if strings.Contains(ch.Message, "did not stream") {
		t.Errorf("a check that saw the standby streaming is called one that did not: %s", ch.Message)
	}
	none := Choose(ChooseInput{Candidates: two, Facts: GroupFacts{LastKnownAge: time.Second, CheckedAt: at}})
	if none.Verdict != VerdictPossible || !strings.Contains(none.Message, "did not stream a synchronous standby at its last check (made at 10:00:00 UTC)") {
		t.Errorf("no standby: %s %s", none.Verdict, none.Message)
	}
	// A grace longer than MaxCheckAge is the limit; a shorter one never lowers it.
	if got := Choose(ChooseInput{Candidates: two, Facts: GroupFacts{SyncStreaming: true, LastKnownAge: 40 * time.Second, Grace: time.Minute, PrimaryPlanned: 1}}); got.Verdict != VerdictNone {
		t.Errorf("age 40 s under a grace of 60 s: %s %s", got.Verdict, got.Message)
	}
	if got := Choose(ChooseInput{Candidates: two, Facts: GroupFacts{SyncStreaming: true, LastKnownAge: 20 * time.Second, Grace: 5 * time.Second, PrimaryPlanned: 1}}); got.Verdict != VerdictNone {
		t.Errorf("a grace of 5 s lowered the limit: %s %s", got.Verdict, got.Message)
	}
	if got := Choose(ChooseInput{Candidates: two, Facts: GroupFacts{SyncStreaming: true, LastKnownAge: 61 * time.Second, Grace: time.Minute, PrimaryPlanned: 1}}); got.Verdict != VerdictPossible {
		t.Errorf("age 61 s under a grace of 60 s: %s", got.Verdict)
	}
}

// Review finding: the grace does not cover a dropped plan (the synchronous names are cleared at once then), so a grace longer than MaxCheckAge
// counts only while the primary's plan held a standby.
func TestGraceNeedsAPlannedStandby(t *testing.T) {
	two := []Candidate{cand(1, "a", "0/20", "0/20", nil)}
	f := GroupFacts{SyncStreaming: true, LastKnownAge: 40 * time.Second, Grace: time.Minute}
	if got := Choose(ChooseInput{Candidates: two, Facts: f}); got.Verdict != VerdictPossible {
		t.Errorf("grace counted with no planned standby: %s", got.Verdict)
	}
	f.PrimaryPlanned = 1
	if got := Choose(ChooseInput{Candidates: two, Facts: f}); got.Verdict != VerdictNone {
		t.Errorf("grace ignored with a planned standby: %s", got.Verdict)
	}
}
