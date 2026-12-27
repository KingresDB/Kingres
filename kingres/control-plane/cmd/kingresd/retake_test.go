// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
)

func TestJudgeUnpromoted(t *testing.T) {
	good := unpromotedFacts{standby: true, running: true, inRecovery: true, timeline: 3, system: "7"}
	if a := judgeUnpromoted(false, []unpromotedFacts{good}); !a.Unpromoted || a.Timeline != 3 || a.SystemIdentifier != "7" || a.Instances != 1 {
		t.Fatalf("a standby: %+v", a)
	}
	with := func(f func(*unpromotedFacts)) []unpromotedFacts {
		x := good
		f(&x)
		return []unpromotedFacts{good, x}
	}
	for name, c := range map[string]struct {
		adopted bool
		in      []unpromotedFacts
	}{
		"a promotion under way": {adopted: true, in: []unpromotedFacts{good}},
		"no instance":           {},
		"role primary":          {in: with(func(f *unpromotedFacts) { f.standby = false })},
		"not running":           {in: with(func(f *unpromotedFacts) { f.running = false })},
		"out of recovery":       {in: with(func(f *unpromotedFacts) { f.inRecovery = false })},
		"no timeline":           {in: with(func(f *unpromotedFacts) { f.timeline = 0 })},
		"no system":             {in: with(func(f *unpromotedFacts) { f.system = "" })},
	} {
		if a := judgeUnpromoted(c.adopted, c.in); a.Unpromoted || a.Reason == "" {
			t.Errorf("%s: %+v", name, a)
		}
	}
}

func TestNothingPromoted(t *testing.T) {
	ok := failover.UnpromotedAnswer{Instances: 1, Unpromoted: true, Timeline: 3, SystemIdentifier: "7"}
	members := []string{"a", "b", "c"}
	onlyOwner := true
	run := func(owner string, answers map[string]failover.UnpromotedAnswer) error {
		return nothingPromoted(owner, onlyOwner, "7", 3, members, "a", func(s string) (failover.UnpromotedAnswer, error) {
			if s == "a" {
				t.Fatal("asked itself")
			}
			x, found := answers[s]
			if !found {
				return x, errors.New("unreachable")
			}
			return x, nil
		})
	}
	change := func(f func(*failover.UnpromotedAnswer)) failover.UnpromotedAnswer {
		x := ok
		f(&x)
		return x
	}
	if err := run("b", map[string]failover.UnpromotedAnswer{"b": ok, "c": ok}); err != nil {
		t.Fatalf("all standbys: %v", err)
	}
	if err := run("b", map[string]failover.UnpromotedAnswer{"b": ok}); err != nil {
		t.Fatalf("another server is away: %v", err)
	}
	if err := run("b", map[string]failover.UnpromotedAnswer{"b": ok, "c": {Reason: "no instance of the group"}}); err != nil {
		t.Fatalf("another server without the group: %v", err)
	}
	for name, c := range map[string]struct {
		owner   string
		answers map[string]failover.UnpromotedAnswer
	}{
		"the owner is away":             {"b", map[string]failover.UnpromotedAnswer{"c": ok}},
		"the owner has no instance":     {"b", map[string]failover.UnpromotedAnswer{"b": {Reason: "no instance"}}},
		"the owner promoted":            {"b", map[string]failover.UnpromotedAnswer{"b": change(func(x *failover.UnpromotedAnswer) { x.Unpromoted = false })}},
		"the owner's timeline is newer": {"b", map[string]failover.UnpromotedAnswer{"b": change(func(x *failover.UnpromotedAnswer) { x.Timeline = 4 })}},
		"another system":                {"b", map[string]failover.UnpromotedAnswer{"b": change(func(x *failover.UnpromotedAnswer) { x.SystemIdentifier = "8" })}},
		"a third server promoted": {"b", map[string]failover.UnpromotedAnswer{"b": ok,
			"c": change(func(x *failover.UnpromotedAnswer) { x.Unpromoted = false })}},
		"the owner is not a member": {"z", map[string]failover.UnpromotedAnswer{"b": ok, "c": ok}},
		"the owner is this server":  {"a", map[string]failover.UnpromotedAnswer{"b": ok, "c": ok}},
	} {
		if err := run(c.owner, c.answers); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A third server that is silent: with one epoch of distance nobody but the owner can have promoted; with two it may hold acknowledged writes of an
// earlier attempt (B promoted and went down, C then asked and did not promote).
func TestNothingPromotedWithASilentThirdServer(t *testing.T) {
	ok := failover.UnpromotedAnswer{Instances: 1, Unpromoted: true, Timeline: 3, SystemIdentifier: "7"}
	ask := func(silent string) func(string) (failover.UnpromotedAnswer, error) {
		return func(s string) (failover.UnpromotedAnswer, error) {
			if s == silent {
				return failover.UnpromotedAnswer{}, errors.New("unreachable")
			}
			return ok, nil
		}
	}
	members := []string{"a", "b", "c"}
	if err := nothingPromoted("c", true, "7", 3, members, "a", ask("b")); err != nil {
		t.Errorf("distance one: %v", err)
	}
	if err := nothingPromoted("c", false, "7", 3, members, "a", ask("b")); err == nil || !strings.Contains(err.Error(), "b gives no answer") {
		t.Errorf("distance two: %v", err)
	}
	if err := nothingPromoted("c", false, "7", 3, members, "a", ask("")); err != nil {
		t.Errorf("distance two, all answer: %v", err)
	}
}

// A primary that was promoted shortly before it ended has the new timeline only in the minimum recovery point of its control data.
func TestControlTimeline(t *testing.T) {
	for _, c := range []struct {
		checkpoint, minRecovery string
		want                    int64
	}{{"1", "0", 1}, {"1", "2", 2}, {"3", "0", 3}, {"3", "", 3}, {"2", " 2", 2}} {
		got, err := controlTimeline(map[string]string{"Latest checkpoint's TimeLineID": c.checkpoint, "Min recovery ending loc's timeline": c.minRecovery})
		if err != nil || got != c.want {
			t.Errorf("checkpoint %q, minimum recovery %q: %d %v, want %d", c.checkpoint, c.minRecovery, got, err, c.want)
		}
	}
	if _, err := controlTimeline(map[string]string{"Min recovery ending loc's timeline": "2"}); err == nil {
		t.Error("no checkpoint timeline: accepted")
	}
}
