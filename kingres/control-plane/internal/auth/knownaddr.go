// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package auth

import (
	"sync"
	"time"
)

// KnownAddrs remembers, per role, the client addresses that signed in as that role successfully within a window. The sign-in limiter of a role
// uses it so that an anonymous flood of wrong passwords for a known role name cannot keep the people who really use the role out: an address in
// the set is still admitted when the per-role bucket is exhausted (it stays subject to its own per-address bucket). The set is in memory and
// bounded: at most maxRoles roles and maxAddrs addresses for each; at the bound the oldest entries go first.
type KnownAddrs struct {
	window   time.Duration
	maxRoles int
	maxAddrs int
	now      func() time.Time

	mu    sync.Mutex
	roles map[string]map[string]time.Time
}

// NewKnownAddrs returns a set whose entries live for window.
func NewKnownAddrs(window time.Duration, now func() time.Time) *KnownAddrs {
	return &KnownAddrs{window: window, maxRoles: 4096, maxAddrs: 64, now: now, roles: map[string]map[string]time.Time{}}
}

// Add records a successful sign-in of role from the address key (see AddressKey).
func (k *KnownAddrs) Add(role, addr string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now()
	m := k.roles[role]
	if m == nil {
		if len(k.roles) >= k.maxRoles {
			k.evictRolesLocked(now)
			if len(k.roles) >= k.maxRoles {
				return
			}
		}
		m = map[string]time.Time{}
		k.roles[role] = m
	}
	if _, ok := m[addr]; !ok && len(m) >= k.maxAddrs {
		oldest, ot := "", now.Add(time.Hour)
		for a, t := range m {
			if t.Before(ot) {
				oldest, ot = a, t
			}
		}
		delete(m, oldest)
	}
	m[addr] = now
}

// Has reports whether addr signed in as role within the window.
func (k *KnownAddrs) Has(role, addr string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	t, ok := k.roles[role][addr]
	return ok && k.now().Sub(t) < k.window
}

func (k *KnownAddrs) evictRolesLocked(now time.Time) {
	for r, m := range k.roles {
		for a, t := range m {
			if now.Sub(t) >= k.window {
				delete(m, a)
			}
		}
		if len(m) == 0 {
			delete(k.roles, r)
		}
	}
}
