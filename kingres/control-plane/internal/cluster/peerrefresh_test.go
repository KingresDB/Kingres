// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

func trust(peers ...instance.NodePeer) instance.NodeTrust { return instance.NodeTrust{Peers: peers} }

func peer(id string, cidrs ...string) instance.NodePeer {
	return instance.NodePeer{ServerID: id, CIDRs: cidrs}
}

func TestRefreshPlan(t *testing.T) {
	old := trust(peer("a", "10.0.0.1/32"), peer("b", "10.0.0.2/32"), peer("c", "10.0.0.3/32"), peer("d", "10.0.0.4/32", "10.0.0.5/32"))
	resolved := map[string][]string{
		"a": {"10.0.0.9/32"},                // moved
		"b": {"10.0.0.2/32"},                // the same
		"d": {"10.0.0.5/32", "10.0.0.4/32"}, // the same set in another order
		// c did not resolve: it keeps its recorded address
	}
	next, changed := refreshPlan(old, resolved)
	if !reflect.DeepEqual(changed, []string{"a"}) {
		t.Errorf("changed %v", changed)
	}
	byID := map[string][]string{}
	for _, p := range next.Peers {
		byID[p.ServerID] = p.CIDRs
	}
	if !reflect.DeepEqual(byID["a"], []string{"10.0.0.9/32"}) || !reflect.DeepEqual(byID["c"], []string{"10.0.0.3/32"}) || !reflect.DeepEqual(byID["d"], []string{"10.0.0.4/32", "10.0.0.5/32"}) {
		t.Errorf("%v", byID)
	}
	if len(next.Peers) != 4 {
		t.Errorf("a peer was dropped: %v", next.Peers)
	}
	// The order of the peers is kept.
	for i, id := range []string{"a", "b", "c", "d"} {
		if next.Peers[i].ServerID != id {
			t.Errorf("order %v", next.Peers)
		}
	}
	// A name that resolves to nothing is the same as one that does not resolve.
	n2, ch2 := refreshPlan(old, map[string][]string{"a": {}})
	if len(ch2) != 0 || !reflect.DeepEqual(n2, old) {
		t.Errorf("an empty answer changed the trust: %v", ch2)
	}
	// The same answers again: nothing changes.
	n3, ch3 := refreshPlan(next, resolved)
	if len(ch3) != 0 || !reflect.DeepEqual(n3.Peers[0], next.Peers[0]) {
		t.Errorf("a second pass changed %v", ch3)
	}
}

func TestResolveEachSkipsWhatDoesNotResolve(t *testing.T) {
	calls := 0
	res := func(ctx context.Context, host string) ([]string, error) {
		calls++
		switch host {
		case "ok":
			return []string{"10.0.0.1/32"}, nil
		case "empty":
			return nil, nil
		}
		return nil, errors.New("no such host")
	}
	got := resolveEach(context.Background(), []string{"ok", "gone", "empty", "ok2"}, res, time.Second)
	if len(got) != 1 || got["ok"][0] != "10.0.0.1/32" {
		t.Errorf("%v", got)
	}
	if calls != 4 {
		t.Errorf("one name that fails stopped the others: %d lookups", calls)
	}
}

func TestResolveEachGivesEachNameItsOwnTimeout(t *testing.T) {
	res := func(ctx context.Context, host string) ([]string, error) {
		if host == "slow" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []string{"10.0.0.1/32"}, nil
	}
	start := time.Now()
	got := resolveEach(context.Background(), []string{"slow", "fast"}, res, 50*time.Millisecond)
	if _, ok := got["fast"]; !ok || len(got) != 1 {
		t.Errorf("%v", got)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("a slow lookup held the others")
	}
}

type fakeStore map[int]instance.NodeTrust

func (f fakeStore) Trust(id int) (instance.NodeTrust, error) {
	t, ok := f[id]
	if !ok {
		return instance.NodeTrust{}, errors.New("no instance")
	}
	return t, nil
}

func TestTrustedHostsAreTheRecordedPeers(t *testing.T) {
	st := fakeStore{1: trust(peer("b", "10.0.0.2/32"), peer("a", "10.0.0.1/32")), 2: trust(peer("a", "10.0.0.1/32"), peer("c", "10.0.0.3/32"))}
	got := trustedHosts(st, []int{1, 2, 9})
	if !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("%v: the names come from the recorded trust, once each, and an instance that cannot be read is skipped", got)
	}
}

func TestRefreshIsOffWithoutAnInstance(t *testing.T) {
	s := &Service{}
	n, err := s.RefreshPeerAddresses(context.Background())
	if n != 0 || err != nil {
		t.Errorf("%d %v", n, err)
	}
	if s.TrustedPeers() != nil {
		t.Errorf("peers without an instance")
	}
}

// A store of instances in memory: a rewrite of the rules marks the instance as not reloaded, as
// the real manager does on disk, and the marker stays between calls (a kill of the process).
type memStore struct {
	trust    map[int]instance.NodeTrust
	pending  map[int]bool
	failOn   map[int]error
	replaced []int
}

func newMemStore(ids ...int) *memStore {
	m := &memStore{trust: map[int]instance.NodeTrust{}, pending: map[int]bool{}, failOn: map[int]error{}}
	for _, id := range ids {
		m.trust[id] = trust(peer("a", "10.0.0.1/32"))
	}
	return m
}

func (m *memStore) Trust(id int) (instance.NodeTrust, error) { return m.trust[id], nil }
func (m *memStore) ReplaceNodeTrust(id int, next instance.NodeTrust) (bool, error) {
	if err := m.failOn[id]; err != nil {
		return false, err
	}
	m.pending[id] = true
	m.trust[id] = next
	m.replaced = append(m.replaced, id)
	return true, nil
}
func (m *memStore) HBAReloadPending(id int) bool { return m.pending[id] }
func (m *memStore) SetHBAReloadPending(id int, p bool) error {
	if p {
		m.pending[id] = true
	} else {
		delete(m.pending, id)
	}
	return nil
}

var moved = map[string][]string{"a": {"10.0.0.9/32"}}

func TestRefreshReloadsEvenWhenALaterInstanceFails(t *testing.T) {
	st := newMemStore(1, 2)
	st.failOn[2] = errors.New("disk full")
	reloads := 0
	reload := func(context.Context) error { reloads++; return nil }
	ch, err := refreshInstances(context.Background(), st, []int{1, 2}, moved, reload)
	if err == nil || !ch["a"] {
		t.Fatalf("err %v changed %v", err, ch)
	}
	if reloads != 1 || st.pending[1] {
		t.Errorf("the rewritten instance 1 was not reloaded: reloads %d pending %v", reloads, st.pending)
	}
	// The cause goes: the next pass rewrites instance 2 and reloads.
	delete(st.failOn, 2)
	if _, err := refreshInstances(context.Background(), st, []int{1, 2}, moved, reload); err != nil {
		t.Fatal(err)
	}
	if reloads != 2 || len(st.pending) != 0 {
		t.Errorf("reloads %d pending %v", reloads, st.pending)
	}
}

func TestRefreshRetriesAFailedReloadOnTheNextPassEvenWithNothingToChange(t *testing.T) {
	st := newMemStore(1)
	fail := true
	reloads := 0
	reload := func(context.Context) error {
		reloads++
		if fail {
			return errors.New("postmaster not answering")
		}
		return nil
	}
	if _, err := refreshInstances(context.Background(), st, []int{1}, moved, reload); err == nil {
		t.Fatal("the failed reload was not reported")
	}
	if !st.pending[1] {
		t.Fatal("the marker was cleared although the reload failed")
	}
	// The addresses are as recorded now, so there is nothing to rewrite: the marker alone makes the reload.
	fail = false
	ch, err := refreshInstances(context.Background(), st, []int{1}, moved, reload)
	if err != nil || len(ch) != 0 {
		t.Fatalf("changed %v err %v", ch, err)
	}
	if reloads != 2 || st.pending[1] {
		t.Errorf("reloads %d pending %v", reloads, st.pending)
	}
	// And then nothing more is done.
	if _, err := refreshInstances(context.Background(), st, []int{1}, moved, reload); err != nil || reloads != 2 {
		t.Errorf("a reload without a marker: %d", reloads)
	}
}

// A kill between the rewrite and the reload: the marker is on disk, a new process (the same store, a
// fresh call) reloads.
func TestRefreshAfterAKillReloadsFromTheMarker(t *testing.T) {
	st := newMemStore(1)
	st.pending[1] = true // left by the killed process
	reloads := 0
	if _, err := refreshInstances(context.Background(), st, []int{1}, map[string][]string{"a": {"10.0.0.1/32"}}, func(context.Context) error { reloads++; return nil }); err != nil {
		t.Fatal(err)
	}
	if reloads != 1 || st.pending[1] {
		t.Errorf("reloads %d pending %v", reloads, st.pending)
	}
}

// A flood of triggers makes at most one pass per gap, and the last trigger is not lost.
func TestRefreshLoopKeepsAGapBetweenPasses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	trig := make(chan struct{}, 1)
	var mu sync.Mutex
	var times []time.Time
	pass := func(context.Context) error {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		return nil
	}
	done := make(chan struct{})
	go func() { runPeerRefresh(ctx, time.Hour, trig, 100*time.Millisecond, pass, nil); close(done) }()
	end := time.Now().Add(450 * time.Millisecond)
	for time.Now().Before(end) {
		select {
		case trig <- struct{}{}:
		default:
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(times) < 3 || len(times) > 6 {
		t.Fatalf("%d passes in 450 ms with a gap of 100 ms", len(times))
	}
	for i := 1; i < len(times); i++ {
		if times[i].Sub(times[i-1]) < 90*time.Millisecond {
			t.Errorf("passes %d and %d are %v apart", i-1, i, times[i].Sub(times[i-1]))
		}
	}
}
