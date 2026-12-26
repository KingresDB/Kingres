// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
)

func freezeAgent() (*Agent, *clock.Fake) {
	clk := clock.NewFake(time.Unix(0, 0))
	return &Agent{Clock: clk, Log: slog.New(slog.DiscardHandler), frozen: map[int32]time.Duration{}, gone: map[string]time.Duration{},
		kick: make(chan struct{}, 1)}, clk
}

// A freeze holds until it lapses, and a lapsed freeze is harmless; the hook of the
// agent counts as well.
func TestFreezeLapsesByItselfAndTheHookCounts(t *testing.T) {
	a, clk := freezeAgent()
	if a.isFrozen(1) {
		t.Fatal("nothing is frozen at the start")
	}
	a.Freeze(1, 30*time.Second)
	clk.Advance(29 * time.Second)
	if !a.isFrozen(1) || a.isFrozen(2) {
		t.Fatal("the freeze must hold for its group, for its time")
	}
	clk.Advance(2 * time.Second)
	if a.isFrozen(1) {
		t.Fatal("a freeze nobody renews must lapse")
	}
	a.Freeze(1, 30*time.Second)
	a.Unfreeze(1)
	if a.isFrozen(1) {
		t.Fatal("Unfreeze must lift it")
	}
	a.Frozen = func(g int32) bool { return g == 4 }
	if !a.isFrozen(4) {
		t.Fatal("the Frozen hook must count")
	}
	// An absurd ttl is cut to the maximum.
	a.Freeze(5, 100*time.Hour)
	clk.Advance(MaxFreeze + time.Second)
	if a.isFrozen(5) {
		t.Fatal("a freeze longer than MaxFreeze must be cut")
	}
}

// The synchronous list of a frozen group is never emptied, however long no standby
// streams; after the freeze lapses the rule is the grace period's again.
func TestSyncRuleWhileFrozenAndAfterTheFreezeLapses(t *testing.T) {
	a, clk := freezeAgent()
	var ss SyncState
	in := func(frozen bool) SyncDecision {
		return ss.Decide(SyncInput{Now: clk.Mono(), Planned: []string{"s1"}, Streaming: map[string]bool{}, Applied: "ANY 1 (s1)", Frozen: frozen, Grace: 30 * time.Second})
	}
	a.Freeze(1, 10*time.Minute)
	_ = in(a.isFrozen(1))
	clk.Advance(5 * time.Minute)
	if d := in(a.isFrozen(1)); d.Set != nil {
		t.Fatalf("a frozen group's list was changed: %+v", d)
	}
	a.Unfreeze(1)
	if d := in(a.isFrozen(1)); d.Set == nil || *d.Set != "" || !d.WithoutSynchronousStandby {
		t.Fatalf("after the freeze the grace has long passed: the list must be emptied: %+v", d)
	}
}

// standbys-gone: the standbys of the server are not planned any more for the list of
// the other groups, so the list is emptied at once and not after the grace; the
// group that is being failed over keeps its list.
func TestStandbysGoneEmptiesTheListAtOnceButNotOfAFrozenGroup(t *testing.T) {
	a, clk := freezeAgent()
	entries := []Entry{{ID: 1, Server: "x"}, {ID: 2, Server: "y"}}
	a.StandbysGone("x", time.Minute, false)
	gone := a.goneServers()
	if !gone["x"] || gone["y"] {
		t.Fatalf("gone = %v", gone)
	}
	var planned []string
	for _, e := range entries {
		if !dropGoneEntry(e, gone, false) {
			planned = append(planned, AppName(e.ID))
		}
	}
	var ss SyncState
	d := ss.Decide(SyncInput{Now: clk.Mono(), Planned: []string{AppName(2)}, Streaming: map[string]bool{AppName(2): true}, Applied: Names([]string{AppName(1), AppName(2)}), Grace: 30 * time.Second})
	if len(planned) != 1 || d.Set == nil || *d.Set != Names([]string{AppName(2)}) {
		t.Fatalf("the name of the gone standby must leave the list at once: planned %v, %+v", planned, d)
	}
	if !dropGoneEntry(entries[0], gone, false) || dropGoneEntry(entries[0], gone, true) {
		t.Fatal("a frozen group must keep a gone standby in its list")
	}
	clk.Advance(MaxGone + time.Second)
	if len(a.goneServers()) != 0 {
		t.Fatal("a gone declaration that nobody renews must lapse")
	}
	a.StandbysGone("x", time.Minute, false)
	a.StandbysGone("x", 0, true)
	if len(a.goneServers()) != 0 {
		t.Fatal("clear must take the server back")
	}
}

func TestFreezeCallsValidateAndApply(t *testing.T) {
	a, _ := freezeAgent()
	ctx := context.Background()
	for _, bad := range []string{`{}`, `{"group":1}`, `{"group":-1,"ttlMs":5}`, `not json`} {
		if _, err := a.handleFreezeCall(ctx, CallFreeze, []byte(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	if _, err := a.handleFreezeCall(ctx, CallFreeze, []byte(`{"group":3,"ttlMs":60000,"task":9,"epoch":2}`)); err != nil || !a.isFrozen(3) {
		t.Fatalf("freeze: %v frozen=%v", err, a.isFrozen(3))
	}
	if g := a.FrozenGroups(); len(g) != 1 || g[0] != 3 {
		t.Fatalf("FrozenGroups = %v", g)
	}
	if _, err := a.handleFreezeCall(ctx, CallUnfreeze, []byte(`{"group":3,"task":9,"epoch":2}`)); err != nil || a.isFrozen(3) {
		t.Fatalf("unfreeze: %v", err)
	}
	if _, err := a.handleFreezeCall(ctx, CallStandbysGone, []byte(`{"server":""}`)); err == nil {
		t.Error("an empty server was accepted")
	}
	if _, err := a.handleFreezeCall(ctx, CallStandbysGone, []byte(`{"server":"x","ttlMs":1000}`)); err != nil || !a.goneServers()["x"] {
		t.Fatalf("standbys-gone: %v", err)
	}
}

// Issue 122: the freeze of the bootstrap of the map group (task 0) is lifted by UnfreezeBootstrap; one that a failover task holds is not.
func TestUnfreezeBootstrapLiftsOnlyItsOwnFreeze(t *testing.T) {
	a, _ := freezeAgent()
	a.frozenBy = map[int32]freezeOwner{}
	if err := a.FreezeBy(0, time.Minute, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := a.UnfreezeBootstrap(0); err != nil || a.isFrozen(0) {
		t.Fatalf("the freeze of the bootstrap stays: %v", err)
	}
	if err := a.FreezeBy(0, time.Minute, 7, 1); err != nil {
		t.Fatal(err)
	}
	if err := a.UnfreezeBootstrap(0); err != nil || !a.isFrozen(0) {
		t.Fatalf("the freeze of a task was lifted: %v", err)
	}
}

// Issue 122: a group whose standbys stream but are not in the list (here: frozen) runs without a synchronous standby, and says so after the grace.
func TestAnEmptyListOfAGroupWithStandbysIsReportedWhateverTheReason(t *testing.T) {
	var ss SyncState
	in := SyncInput{Planned: []string{}, Streaming: map[string]bool{"s1": true}, Members: 1, Frozen: true, Grace: 30 * time.Second}
	if d := ss.Decide(in); d.WithoutSynchronousStandby {
		t.Fatal("within the grace")
	}
	in.Now = 31 * time.Second
	if d := ss.Decide(in); !d.WithoutSynchronousStandby {
		t.Fatal("the group runs without a synchronous standby and does not say so")
	}
	in.Frozen, in.Planned = false, []string{"s1"}
	if d := ss.Decide(in); d.Set == nil || d.WithoutSynchronousStandby {
		t.Fatalf("named again: %+v", d)
	}
	// No standby that was ever part of the group (one is being created): no report.
	var fresh SyncState
	n := SyncInput{Grace: time.Second}
	fresh.Decide(n)
	n.Now = time.Minute
	if fresh.Decide(n).WithoutSynchronousStandby {
		t.Fatal("a group without members")
	}
}

// Issue 122 (and finding 4 of the review of fo60): the only standby of a group is declared gone; the list is emptied at once and the group says at once that
// it runs without a synchronous standby.
func TestTheOnlyStandbyDeclaredGoneIsReportedAtOnce(t *testing.T) {
	var ss SyncState
	d := ss.Decide(SyncInput{Planned: []string{}, Applied: "ANY 1 (s1)", Members: 1, AllGone: true, Grace: 30 * time.Second})
	if d.Set == nil || *d.Set != "" || !d.WithoutSynchronousStandby {
		t.Fatalf("not reported: %+v", d)
	}
	if d := ss.Decide(SyncInput{Now: time.Second, Planned: []string{}, Members: 1, AllGone: true, Grace: 30 * time.Second}); !d.WithoutSynchronousStandby {
		t.Fatal("the report must stay")
	}
}

// Issue 122 with the release before a failover record (fo60): a declaration that is taken back (or lapses) ends the alert as soon as the standby is named again.
func TestTheAlertEndsWhenTheGoneDeclarationIsTakenBack(t *testing.T) {
	var ss SyncState
	if d := ss.Decide(SyncInput{Planned: []string{}, Applied: "ANY 1 (s1)", Members: 1, AllGone: true, Grace: 30 * time.Second}); !d.WithoutSynchronousStandby {
		t.Fatalf("not reported: %+v", d)
	}
	d := ss.Decide(SyncInput{Now: time.Second, Planned: []string{"s1"}, Streaming: map[string]bool{"s1": true}, Members: 1, Grace: 30 * time.Second})
	if d.Set == nil || *d.Set != "ANY 1 (s1)" || d.WithoutSynchronousStandby {
		t.Fatalf("the alert did not end: %+v", d)
	}
}

// Issue 122: a standby that is ready but not yet registered (the registration waits for the standbys of every group) does not make its group report that it
// runs without a synchronous standby; a registered one and the rebuilt record of an old primary do.
func TestAStandbyThatIsBeingCreatedIsNoMemberYet(t *testing.T) {
	for _, c := range []struct {
		e    Entry
		want bool
	}{
		{Entry{}, false},
		{Entry{Ready: true}, false},
		{Entry{Ready: true, CatalogNode: 5}, true},
		{Entry{Generation: 1}, true},
	} {
		if got := isMember(c.e); got != c.want {
			t.Errorf("%+v: got %v", c.e, got)
		}
	}
}
