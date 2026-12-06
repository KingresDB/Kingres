// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"sync"
	"time"
)

// memberChecker answers "is this caller a member of the cluster" on a server that has to judge a call of policy AnyPeer that reveals a secret (memberRequired in package
// internalapi) or a call that is forwarded to the leader.
//
// The list of members lives in the system database, and only the server that leads holds it: the other servers have a system database of their own that does not hold the
// rows of kingres_cp.server, so a member check against it refuses every caller (found on 2026-12-06, when the stored LDAP bind password was turned on: the leader's
// POST /secret/state to every other server answered 403 not_member for good). So:
//
//   - this server leads (by its fresh, verified view of the leader): its own list is the authority;
//   - the caller is the leader by that fresh view (the one that LeaderOnly calls are judged by): a member by definition, no round trip. The remembered last leader of a
//     server whose instance is down is NOT used for this shortcut: a caller is only admitted without a question when the view is current;
//   - any other caller: the leader (the fresh view, else the last one remembered) is asked, POST /member/check, answered from the leader's list. Any error, a leader that
//     does not answer within memberAskTimeout and no known leader at all refuse (the error ends the call with 503, never with an admission);
//   - a "no" is remembered for memberNegativeTTL per server id (a removed server that keeps calling does not cost the leader a question each time); a "yes" is never
//     remembered, so the removal of a server takes effect at once for every call after it; at most memberMaxAsks questions are in flight.
type memberChecker struct {
	me    string
	fresh func() string // the verified view of the leader now, "" when there is none
	known func() string // fresh, or the last leader remembered
	local func(ctx context.Context, peer string) (bool, error)
	ask   func(ctx context.Context, leader, peer string) (bool, error)

	now        func() time.Time
	askTimeout time.Duration
	negTTL     time.Duration

	mu  sync.Mutex
	neg map[string]time.Time // server id -> when the "no" expires
	sem chan struct{}
}

const (
	memberAskTimeout   = 3 * time.Second
	memberNegativeTTL  = 3 * time.Second
	memberMaxAsks      = 8
	memberNegativeKeep = 256 // entries; an older "no" is dropped first
)

var errNoLeaderForMemberCheck = errors.New("no leader is known, so whether the caller is a member cannot be checked")

func newMemberChecker(me string, fresh, known func() string, local func(ctx context.Context, peer string) (bool, error), ask func(ctx context.Context, leader, peer string) (bool, error)) *memberChecker {
	return &memberChecker{me: me, fresh: fresh, known: known, local: local, ask: ask, now: time.Now, askTimeout: memberAskTimeout, negTTL: memberNegativeTTL,
		neg: map[string]time.Time{}, sem: make(chan struct{}, memberMaxAsks)}
}

// Check is the answer for the caller peer.
func (c *memberChecker) Check(ctx context.Context, peer string) (bool, error) {
	l := c.fresh()
	switch {
	case l == c.me:
		return c.local(ctx, peer)
	case l != "" && l == peer:
		return true, nil
	}
	if l == "" {
		l = c.known()
		switch l {
		case "":
			return false, errNoLeaderForMemberCheck
		case c.me:
			return c.local(ctx, peer)
		}
	}
	if c.knownNo(peer) {
		return false, nil
	}
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	actx, cancel := context.WithTimeout(ctx, c.askTimeout)
	defer cancel()
	ok, err := c.ask(actx, l, peer)
	if err != nil {
		return false, err
	}
	if !ok {
		c.rememberNo(peer)
	}
	return ok, nil
}

func (c *memberChecker) knownNo(peer string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	until, ok := c.neg[peer]
	if !ok {
		return false
	}
	if c.now().After(until) {
		delete(c.neg, peer)
		return false
	}
	return true
}

func (c *memberChecker) rememberNo(peer string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.neg) >= memberNegativeKeep {
		for id, until := range c.neg {
			if c.now().After(until) {
				delete(c.neg, id)
			}
		}
		if len(c.neg) >= memberNegativeKeep {
			return // a flood of unknown ids is not remembered, it is asked every time
		}
	}
	c.neg[peer] = c.now().Add(c.negTTL)
}
