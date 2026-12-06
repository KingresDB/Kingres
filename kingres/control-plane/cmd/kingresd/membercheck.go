// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import "context"

// memberChecker is the answer to "is this caller a member of the cluster" on a server that has to judge a call of policy AnyPeer that reveals a secret (memberRequired
// in package internalapi) or a call that is forwarded to the leader.
//
// The list of members lives in the system database, and only the server that leads holds it: the other servers have a system database of their own that does not hold the
// rows of kingres_cp.server, so a member check against it refuses every caller (found on 2026-12-06, when the stored LDAP bind password was turned on: the leader's
// POST /secret/state to every other server answered 403 not_member for good). So:
//
//   - this server leads: its own list is the authority;
//   - the caller is the leader by this server's verified view of the leader (the one that LeaderOnly calls are judged by): a member by definition, no round trip;
//   - another caller: the leader is asked (POST /member/check, answered from the leader's list); any error, a leader that cannot be reached and no known leader all refuse
//     (the error ends the call with 503, never with an admission). Nothing is kept from an answer: a removed server is refused at once.
//   - no known leader: the own list, as before (it admits nobody on a server that does not lead).
//
// local reads the own list; ask asks the leader about a caller.
func memberChecker(me string, leader func() string, local func(ctx context.Context, peer string) (bool, error), ask func(ctx context.Context, leader, peer string) (bool, error)) func(ctx context.Context, peer string) (bool, error) {
	return func(ctx context.Context, peer string) (bool, error) {
		l := leader()
		switch {
		case l == "" || l == me:
			return local(ctx, peer)
		case l == peer:
			return true, nil
		default:
			return ask(ctx, l, peer)
		}
	}
}
