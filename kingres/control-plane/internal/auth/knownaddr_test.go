// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package auth

import (
	"strconv"
	"testing"
	"time"
)

func TestKnownAddrsWindowAndBounds(t *testing.T) {
	now := time.Unix(1000, 0)
	k := NewKnownAddrs(time.Hour, func() time.Time { return now })
	k.Add("alice", "192.0.2.1")
	if !k.Has("alice", "192.0.2.1") || k.Has("alice", "192.0.2.2") || k.Has("bob", "192.0.2.1") {
		t.Fatal("membership is per role and per address")
	}
	now = now.Add(time.Hour)
	if k.Has("alice", "192.0.2.1") {
		t.Fatal("an entry older than the window must not count")
	}
	for i := 0; i < 1000; i++ {
		k.Add("carol", "198.51.100."+strconv.Itoa(i))
	}
	if n := len(k.roles["carol"]); n != k.maxAddrs {
		t.Fatalf("addresses of one role = %d, want the cap %d", n, k.maxAddrs)
	}
	if !k.Has("carol", "198.51.100.999") {
		t.Fatal("the newest entry must survive the cap")
	}
	for i := 0; i < 10000; i++ {
		k.Add("role"+strconv.Itoa(i), "192.0.2.1")
	}
	if len(k.roles) > k.maxRoles {
		t.Fatalf("roles = %d, want at most %d", len(k.roles), k.maxRoles)
	}
}
