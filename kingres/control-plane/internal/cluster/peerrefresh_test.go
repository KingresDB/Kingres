// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
	"errors"
	"reflect"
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
