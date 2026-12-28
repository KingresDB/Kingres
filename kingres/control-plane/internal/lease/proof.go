// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// The proof of who runs a group, for a server whose own copy of the catalog cannot say it: the copy of a standby of the map group
// follows one primary, and after a move of the group between two other servers it goes on naming that primary until it is pointed at
// the new one, which only the new leader can do.
package lease

import (
	"context"
	"slices"
)

// RecordedHolder is the server that this server's own grantor names as the running holder of the group and as the owner of its epoch,
// "" otherwise. It is the word of one server: no proof (ProveHolder), only the sign that one is worth asking for.
func (m *Manager) RecordedHolder(group int32) string {
	g := m.c.Grantor
	if g == nil {
		return ""
	}
	rec := g.Epochs()[group]
	if rec.Epoch <= 0 {
		return ""
	}
	for _, e := range g.Snapshot() {
		if e.Group == group && e.Holder == rec.Owner && e.RemainingMs > 0 {
			return e.Holder
		}
	}
	return ""
}

// ProveHolder asks every member, without asking for anything, who holds the group, and returns the server that a majority of the members
// names both as the holder of its lease and as the owner of its epoch, all at the same epoch; "" when there is no such majority. It
// returns as soon as there is one. A grantor grants the dry run of the holder itself, so the holder gets no proof of its own lease and needs none.
//
// Why that is a proof: a promotion has a majority record a higher epoch before pg_promote and records never go down (ADR 0091), so a
// majority that answers with one epoch and one owner holds no later promotion, and a server whose epoch was superseded cannot get one.
// A holder that has not taken the epoch yet (the holder-to-be of a failover or of a switchover) is not the owner and is not named. A
// grantor without a record of the group, and a server before 0.6.0, name no owner and are not counted.
func (m *Manager) ProveHolder(ctx context.Context, group int32) string {
	members := m.memberList()
	if len(members) < 2 || m.c.Grantor == nil {
		return ""
	}
	// The list of the catalog may be as old as the copy this proof is there to correct, and the list the grantor was told may be old
	// on a server that was away during a change: a majority of each of them has to agree.
	told := m.c.Grantor.Told()
	asked := slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(members), told...))))
	ctx, cancel := context.WithTimeout(ctx, m.c.Duration-m.c.Margin)
	defer cancel()
	req := Request{Group: group, DurationMs: m.c.Duration.Milliseconds(), DryRun: true, NoData: true}
	results := make(chan answer, len(asked))
	for _, s := range asked {
		m.fl.add(group)
		go func() {
			defer m.fl.done(group)
			if s == m.c.Self {
				r, err := m.c.Grantor.Decide(m.c.Self, req, m.c.Duration)
				results <- answer{s, r, err}
				return
			}
			r, err := m.c.Voter.Grant(ctx, s, req)
			results <- answer{s, r, err}
		}()
	}
	votes := map[EpochRecord]map[string]bool{}
	for range asked {
		var a answer
		select {
		case a = <-results:
		case <-ctx.Done():
			return ""
		}
		// Granted on a dry run means that nobody holds the group at that grantor (or that the asker does): it names no holder.
		if a.err != nil || a.r.Granted || a.r.Epoch <= 0 || a.r.Owner == "" || a.r.Holder != a.r.Owner {
			continue
		}
		rec := EpochRecord{Epoch: a.r.Epoch, Owner: a.r.Owner}
		if votes[rec] == nil {
			votes[rec] = map[string]bool{}
		}
		votes[rec][a.server] = true
		if isMajority(votes[rec], members) && (len(told) < 2 || isMajority(votes[rec], told)) {
			return rec.Owner
		}
	}
	return ""
}

// isMajority says whether the voters are a majority of the members.
func isMajority(voters map[string]bool, members []string) bool {
	n := 0
	for _, s := range members {
		if voters[s] {
			n++
		}
	}
	return n >= majority(members)
}
