// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

// fakeView: a server that is not in the map does not answer; one in silent never returns.
type fakeView struct {
	peers  map[string]PeerState
	silent map[string]bool
}

func (f fakeView) State(ctx context.Context, s string) (PeerState, error) {
	if f.silent[s] {
		<-ctx.Done()
		return PeerState{}, ctx.Err()
	}
	st, ok := f.peers[s]
	if !ok {
		return PeerState{}, errors.New("no answer")
	}
	return st, nil
}

// rec is the grant record of group 1 naming h ("" for none).
func rec(h string) []Entry {
	if h == "" {
		return nil
	}
	return []Entry{{Group: 1, Holder: h}}
}

// peer is a server of this version that records h and claims nothing.
func peer(h string) PeerState { return PeerState{Grants: rec(h), Claims: []Claim{}} }

func claiming(h string, term int64) PeerState {
	return PeerState{Grants: rec(h), Claims: []Claim{{Group: 1, Term: term}}}
}

func knowing(h, primary string, term int64) PeerState {
	p := peer(h)
	p.View = View{Term: term, Primaries: map[int32]string{1: primary}}
	return p
}

func legacy(h string) PeerState { return PeerState{Grants: rec(h)} }

func TestConfirmPrimary(t *testing.T) {
	abc := []string{"a", "b", "c"}
	type peers = map[string]PeerState
	cases := map[string]struct {
		peers   peers
		members []string
		own     string
		term    int64
		view    View
		lost    []string
		ok      bool
	}{
		"nothing moved":                      {peers: peers{"b": peer("a"), "c": peer("a")}, own: "a", ok: true},
		"one member down, records name me":   {peers: peers{"b": peer("a")}, own: "a", ok: true},
		"no majority":                        {peers: peers{}, own: "a"},
		"failed over, new primary claims":    {peers: peers{"b": claiming("b", 1), "c": peer("b")}, own: "a"},
		"failed over, new primary down":      {peers: peers{"c": peer("b")}, own: "a"},
		"all answer, holder gave it up":      {peers: peers{"b": peer("b"), "c": peer("b")}, own: "a", ok: true},
		"holder outside the member list":     {peers: peers{"b": peer("d"), "c": peer("d")}, own: "a"},
		"holder outside the list, it claims": {peers: peers{"b": peer("d"), "c": peer("d"), "d": claiming("d", 3)}, own: "a"},
		"shrunken list": {peers: peers{"b": {Grants: rec("a"), Claims: []Claim{}, Members: []string{"a", "b", "c", "d", "e"}}, "d": peer("d"), "e": peer("d")},
			members: []string{"a", "b"}, own: "a"},
		"a newer catalog names another":    {peers: peers{"b": knowing("a", "c", 4), "c": peer("a")}, own: "a", term: 0},
		"an older catalog names another":   {peers: peers{"b": knowing("a", "c", 1), "c": peer("a")}, own: "a", term: 2, ok: true},
		"my own catalog names another":     {peers: peers{"b": peer("a"), "c": peer("a")}, own: "a", view: View{Term: 3, Primaries: map[int32]string{1: "b"}}},
		"released everywhere, one is down": {peers: peers{"b": peer("")}},
		"released everywhere, all answer":  {peers: peers{"b": peer(""), "c": peer("")}, ok: true},
		"an older claimant":                {peers: peers{"b": claiming("a", 0), "c": peer("a")}, own: "a", term: 2, ok: true},
		"a newer claimant":                 {peers: peers{"b": claiming("a", 3), "c": peer("a")}, own: "a", term: 2},
		"same term, records name me":       {peers: peers{"b": claiming("a", 0), "c": peer("a")}, own: "a", ok: true},
		"same term, records do not":        {peers: peers{"b": claiming("b", 0), "c": peer("b")}, own: "a"},
		"a claim without a term":           {peers: peers{"b": claiming("a", TermUnknown), "c": peer("a")}, own: "a"},
		"older version, records name me":   {peers: peers{"b": legacy("a"), "c": legacy("a")}, own: "a", ok: true},
		"older version, records do not":    {peers: peers{"b": legacy("b"), "c": legacy("b")}, own: "a"},
		"declared lost":                    {peers: peers{"c": knowing("b", "b", 5)}, own: "a", lost: []string{"b"}, ok: true},
		"declared lost, but it answers":    {peers: peers{"b": claiming("b", 1), "c": peer("b")}, own: "a", lost: []string{"b"}},
		"declared lost, no majority":       {peers: peers{}, own: "a", lost: []string{"b"}},
		"two servers, the other is down":   {peers: peers{}, members: []string{"a", "b"}, own: "a"},
		"one server":                       {members: []string{"a"}, own: "a", ok: true},
		"one server without a record":      {members: []string{"a"}, ok: true},
	}
	for name, c := range cases {
		members := c.members
		if members == nil {
			members = abc
		}
		err := ConfirmPrimary(context.Background(), fakeView{peers: c.peers},
			Hold{Self: "a", Group: 1, Members: members, Own: rec(c.own), Term: c.term, View: c.view, Lost: c.lost})
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrNotConfirmed)) {
			t.Errorf("%s: %v, want ok=%v", name, err, c.ok)
		}
	}
}

// A powered-off member must not use up the time of the others (review M1).
func TestASilentMemberDoesNotStarveTheOthers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v := fakeView{peers: map[string]PeerState{"b": peer("b"), "d": peer("b")}, silent: map[string]bool{"c": true}}
	// b is named and answers without a claim; d is found through the member list of b and must still be asked in time
	p := v.peers["b"]
	p.Members = []string{"a", "b", "c", "d"}
	v.peers["b"] = p
	start := time.Now()
	err := ConfirmPrimary(ctx, v, Hold{Self: "a", Group: 1, Members: []string{"a", "b", "c"}, Own: rec("a"), CallTimeout: 50 * time.Millisecond, Lost: []string{"c"}})
	if err != nil {
		t.Fatalf("%v", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("took %s", took)
	}
}

// A declaration belongs to one hold (review C1).
func TestADeclarationEndsWithItsHold(t *testing.T) {
	declare := func(t *testing.T, m *Manager) {
		t.Helper()
		if err := m.DeclareLost(1, "b"); err != nil {
			t.Fatal(err)
		}
	}
	for name, end := range map[string]func(r *rig, m *Manager){
		"a round that wins the lease": func(_ *rig, m *Manager) { m.Renew(context.Background()) },
		"relinquish":                  func(_ *rig, m *Manager) { _ = m.Relinquish(1) },
		"hold back":                   func(_ *rig, m *Manager) { _ = m.HoldBack(1) },
		"a hand-over to a candidate":  func(_ *rig, m *Manager) { _ = m.RecordCandidate(1, "c") },
		"a fence":                     func(_ *rig, m *Manager) { _ = m.Fence(context.Background(), 1) },
		"it became a standby":         func(_ *rig, m *Manager) { _ = m.BecameStandby(1, "") },
	} {
		r := newRig(t, []string{"a", "b", "c"}, true)
		m := r.m
		declare(t, m)
		if got := declaredLost(m.c.Dir, 1, 0); !slices.Equal(got, []string{"b"}) {
			t.Fatalf("%s: the declaration was not written: %v", name, got)
		}
		end(r, m)
		m.wg.Wait()
		if got := declaredLost(m.c.Dir, 1, 0); got != nil {
			t.Errorf("%s: the declaration stays: %v", name, got)
		}
	}
	// and it is void after a later promotion
	r := newRig(t, []string{"a", "b", "c"}, true)
	m := r.m
	declare(t, m)
	if got := declaredLost(m.c.Dir, 1, 1); got != nil {
		t.Errorf("a newer catalog term: %v", got)
	}
}

// The resume of a rolled-back hand-over writes the declaration only with the hold it starts.
func TestResumeDeclaresOnlyWithAWaitMarker(t *testing.T) {
	r := newRig(t, []string{"a", "b", "c"}, true)
	m := r.m
	r.inst.running = true
	if err := m.Resume(context.Background(), 1, "b"); err != nil {
		t.Fatal(err)
	}
	if got := declaredLost(m.c.Dir, 1, 0); got != nil {
		t.Errorf("declared although the primary runs and is not held: %v", got)
	}
	r.inst.running = false
	if err := m.Resume(context.Background(), 1, "b"); err != nil {
		t.Fatal(err)
	}
	if got := declaredLost(m.c.Dir, 1, 0); !slices.Equal(got, []string{"b"}) {
		t.Errorf("declaration %v", got)
	}
}

// The old primary "a" comes back after "b" took over, and "b" is down now: the lease of "b" has run out at "c", so the grants alone would give "a" a majority.
func TestAHeldOldPrimaryIsNotStartedWhileTheNewPrimaryIsDown(t *testing.T) {
	ctx := context.Background()
	for _, confirm := range []bool{false, true} {
		r := newRig(t, []string{"a", "b", "c"}, true)
		r.m.Renew(ctx)
		r.settle(t)
		r.clk.Advance(dur + margin)
		for _, s := range []string{"b", "c"} {
			if rep, err := r.voter.grantors[s].Grant(1, "b", dur, false); err != nil || !rep.Granted {
				t.Fatal(rep, err)
			}
		}
		m, waiting := r.restart(t, false)
		if !waiting {
			t.Fatal("the primary must wait")
		}
		if confirm {
			m.c.Confirm = func(ctx context.Context, h Hold) error { return ConfirmPrimary(ctx, grantView{r.voter}, h) }
		}
		r.voter.down["b"] = true
		r.clk.Advance(dur + margin)
		for i := 0; i < 3; i++ {
			m.Renew(ctx)
			m.wg.Wait()
			r.clk.Advance(dur / 4)
		}
		_, _, starts := r.inst.state()
		if !confirm {
			// This is the hole: the majority of grants alone starts the old primary.
			if starts == 0 {
				t.Fatal("without the confirmation the old primary was expected to be started")
			}
			continue
		}
		if starts != 0 {
			t.Fatal("the old primary was started although the group moved to b")
		}
		rep, err := r.voter.grantors["c"].Grant(1, "b", dur, true)
		if err != nil || !rep.Granted {
			t.Fatal("c must not have been asked by the held server: ", rep, err)
		}
	}
} // grantView answers a confirmation from the grantors of the rig: nothing claims a primary.
type grantView struct{ v *fakeVoter }

func (g grantView) State(_ context.Context, s string) (PeerState, error) {
	g.v.mu.Lock()
	defer g.v.mu.Unlock()
	if g.v.down[s] {
		return PeerState{}, errors.New("no answer")
	}
	return PeerState{Grants: g.v.grantors[s].Snapshot(), Claims: []Claim{}}, nil
}

// kingresd starting on a held primary fences it: nothing runs, so the operator's declaration stays.
func TestAFenceThatStopsNothingKeepsTheDeclaration(t *testing.T) {
	r := newRig(t, []string{"a", "b", "c"}, true)
	r.inst.running = false
	if err := r.m.DeclareLost(1, "b"); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Fence(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if got := declaredLost(r.m.c.Dir, 1, 0); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("the declaration is gone: %v", got)
	}
}

// Held names the primaries the alert is about: held by the confirmation, and only while the hold lasts.
func TestHeldListsOnlyAHoldThatLasts(t *testing.T) {
	r := newRig(t, []string{"a", "b", "c"}, true)
	m := r.m
	m.setHeldWhy(1, ErrNotConfirmed)
	if got := m.Held(); len(got) != 0 {
		t.Fatalf("no wait marker: %v", got)
	}
	if err := pki.WriteFile(MarkerPath(m.c.Dir, WaitMarker, 1), []byte("waiting\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.Held(); len(got) != 1 || got[0].Group != 1 || got[0].Reason != ErrNotConfirmed.Error() {
		t.Fatalf("held: %v", got)
	}
	if err := m.BecameStandby(1, ""); err != nil {
		t.Fatal(err)
	}
	if got := m.Held(); len(got) != 0 {
		t.Fatalf("after it became a standby: %v", got)
	}
}
