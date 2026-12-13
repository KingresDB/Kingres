// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"strings"
	"sync"
	"time"
)

// totalsTTL is how long the totals of a page of distributed tables over the other groups are reused: the page is read again at every refresh of the console, and each read opens
// a connection to the primary of every other group.
const totalsTTL = 5 * time.Second

// totalsWait bounds the whole read of the other groups of one page.
const totalsWait = 2 * time.Second

// groupSums are the figures of one table in one group.
type groupSums struct {
	rows, bytes int64
	rowsKnown   bool
}

// groupAnswer is what one other group said for a page: its figures by table, or why there are none.
type groupAnswer struct {
	by  map[string]groupSums
	err error
}

type totalsEntry struct {
	at      time.Time
	groups  []int32
	answers []groupAnswer
}

// totalsCache keeps the answers of the other groups for a page of one database for totalsTTL.
type totalsCache struct {
	mu sync.Mutex
	m  map[string]totalsEntry
}

func totalsKey(db string, home int32, names []string) string {
	return db + "\x00" + string(rune(home)) + "\x00" + strings.Join(names, "\x00")
}

func (c *totalsCache) get(key string, groups []int32, now time.Time) ([]groupAnswer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || now.Sub(e.at) >= totalsTTL || len(e.groups) != len(groups) {
		return nil, false
	}
	for i := range groups {
		if e.groups[i] != groups[i] {
			return nil, false
		}
	}
	return e.answers, true
}

func (c *totalsCache) put(key string, groups []int32, answers []groupAnswer, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) > 64 {
		c.m = map[string]totalsEntry{}
	}
	c.m[key] = totalsEntry{at: now, groups: groups, answers: answers}
}
