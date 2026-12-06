// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

func twoGroupCatalog() *catalog {
	nodes := []node{
		{ID: 1, Group: 0, Host: "10.0.0.1", Port: 5432, Role: "primary", Active: true},
		{ID: 2, Group: 1, Host: "10.0.0.2", Port: 5432, Role: "primary", Active: true},
		{ID: 3, Group: 1, Host: "10.0.0.1", Port: 5433, Role: "standby", Active: true},
		{ID: 4, Group: 2, Host: "10.0.0.3", Port: 5432, Role: "primary", Active: false},
	}
	c := &catalog{nodes: nodes, groups: map[int32][]node{}}
	for _, n := range nodes {
		c.groups[n.Group] = append(c.groups[n.Group], n)
	}
	return c
}

// The catalog calls the primary of a group active until a failover moves the role; the overall health must look at the instance as well (issue 65: the container
// of a server was killed and restarted, its kingresd answered heartbeats, its instance did not start, and the cluster stayed "healthy").
func TestUnreachablePrimariesAreFound(t *testing.T) {
	var calls atomic.Int32
	down := map[string]bool{"10.0.0.2:5432": true}
	now := time.Unix(1_700_000_000, 0)
	s := &Store{opts: Options{Logger: slog.New(slog.DiscardHandler)}, now: func() time.Time { return now }}
	s.probe = func(_ context.Context, host string, port int) error {
		calls.Add(1)
		if down[host+":"+strconv.Itoa(port)] {
			return errors.New("connection refused")
		}
		return nil
	}
	cat := twoGroupCatalog()
	got := s.unreachablePrimaries(context.Background(), cat)
	if len(got) != 1 || !got[1] {
		t.Fatalf("down groups = %v, want only group 1 (group 2 has no active primary and is the catalog's to report)", got)
	}
	if calls.Load() != 2 {
		t.Errorf("%d probes, want one per active primary (2)", calls.Load())
	}
	// Within the lifetime of an answer nothing is asked again, and the answer stands.
	if got := s.unreachablePrimaries(context.Background(), cat); len(got) != 1 || !got[1] || calls.Load() != 2 {
		t.Errorf("second look: %v after %d probes", got, calls.Load())
	}
	// After it, the primary is back.
	now = now.Add(primaryProbeTTL + time.Second)
	down["10.0.0.2:5432"] = false
	if got := s.unreachablePrimaries(context.Background(), cat); len(got) != 0 {
		t.Errorf("a primary that is back is still down: %v", got)
	}
	// A caller that gave up learns nothing and says nothing.
	now = now.Add(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.probe = func(context.Context, string, int) error { return errors.New("canceled") }
	if got := s.unreachablePrimaries(ctx, cat); len(got) != 0 {
		t.Errorf("a cancelled look reported %v", got)
	}
}

func TestClusterHealthSeesAnUnreachablePrimary(t *testing.T) {
	ok := store.ClusterSummary{MapGroupAvailable: true}
	if got := clusterHealth(ok, 0); got != "healthy" {
		t.Fatalf("nothing wrong: %s", got)
	}
	// A primary that is down in a group without buckets: degraded. This is the line that said "healthy" before.
	if got := clusterHealth(ok, 1); got != "degraded" {
		t.Errorf("an unreachable primary without buckets: %s", got)
	}
	// With buckets in it they are unavailable (the caller counts them): critical, as for any group without a primary.
	withBuckets := ok
	withBuckets.Buckets.Unavailable = 8
	if got := clusterHealth(withBuckets, 1); got != "critical" {
		t.Errorf("an unreachable primary with buckets: %s", got)
	}
	noMap := store.ClusterSummary{MapGroupAvailable: false}
	if got := clusterHealth(noMap, 1); got != "critical" {
		t.Errorf("the map group down: %s", got)
	}
}
