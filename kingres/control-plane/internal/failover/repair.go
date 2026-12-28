// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// The repair of what a switchover leaves behind (review F4-02). A switchover changes three things on the server of the old primary that
// are files and survive its restart: the hold rules (and the backup of the real ones), the relinquished marker, and the wait marker. The task
// undoes them in one pass (rollbackSwitchover), which cannot reach a server that is down, and a leader that changes or a task that ends
// in an odd way does not undo them at all. Repair is the loop that does, whatever happened to the task: a group that no unfinished failover has
// and whose catalog primary is held (the writes are stopped, or its primary was given up) for longer than Grace is resumed.

// RepairPorts is what the loop reads and does.
type RepairPorts interface {
	// Primaries lists the groups (the map group excluded) with the server that runs the primary in the catalog.
	Primaries(ctx context.Context) (map[int32]string, error)
	State(ctx context.Context, server string, group int32) (State, error)
	// Term is the catalog term now: the undo calls carry it, so that a callee that has seen a newer one refuses (F4-09).
	Term(ctx context.Context) (int64, error)
	Resume(ctx context.Context, server string, group int32, term int64, proven GroupEpoch, unpromoted []string) error
	// TopEpoch is the highest epoch of the group and its owner as a majority of the servers records it now.
	TopEpoch(ctx context.Context, group int32) (int64, string, error)
	// Epochs is the highest epoch of every group that a majority records, with its owner.
	Epochs(ctx context.Context) (map[int32]GroupEpoch, error)
	// LastFailover is the last failover task that had the group (0: none).
	LastFailover(ctx context.Context, group int32) int64
	// Retake tells a server whose primary is held back for the epoch of another to look whether that promotion happened.
	Retake(ctx context.Context, server string, r RetakeRequest) error
	// Servers lists the servers of the cluster.
	Servers(ctx context.Context) ([]string, error)
	Unquiesce(ctx context.Context, server string, group int32, term int64) error
	// Busy says which groups an unfinished failover, restore of the preferred primaries or restore of a backup has.
	Busy(ctx context.Context) (BusyGroups, error)
	Log(msg string, kv ...any)
}

// BusyGroups are the groups that unfinished tasks have which hold a primary on purpose.
type BusyGroups struct {
	// All: a task has the map group, or its groups are not known.
	All    bool
	groups map[int32]bool
}

// Has says that an unfinished task has the group.
func (b BusyGroups) Has(g int32) bool { return b.All || b.groups[g] }

// add takes the groups of an unfinished task from its input. A restore spans servers and groups in turn, the map group carries the catalog that every
// repair reads, and a task that does not say its groups may have any: each of them has all.
func (b *BusyGroups) add(kind string, input []byte) {
	var in Input
	if kind != KindFailover || json.Unmarshal(input, &in) != nil || len(in.Groups) == 0 {
		b.All = true
		return
	}
	for _, g := range in.Groups {
		b.Add(g)
	}
}

// Add marks one group; the map group counts for all.
func (b *BusyGroups) Add(g int32) {
	if g == 0 {
		b.All = true
		return
	}
	if b.groups == nil {
		b.groups = map[int32]bool{}
	}
	b.groups[g] = true
}

// Repair is the loop on the manager leader.
type Repair struct {
	P        RepairPorts
	Interval time.Duration // default 15 s
	Grace    time.Duration // how long a hold is seen with no task before it is undone (default 60 s)
	Now      func() time.Time

	mu    sync.Mutex
	since map[int32]time.Time
	// superseded: since when a majority has recorded an epoch of the group for another server than the catalog primary.
	superseded map[int32]time.Time
}

func (r *Repair) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Step is one look. It returns the groups it repaired.
func (r *Repair) Step(ctx context.Context) ([]int32, error) {
	r.mu.Lock()
	if r.since == nil {
		r.since, r.superseded = map[int32]time.Time{}, nil
	}
	r.mu.Unlock()
	busy, err := r.P.Busy(ctx)
	if err != nil {
		return nil, err
	}
	if busy.All {
		// A task owns the holds; what it leaves is repaired when it has ended.
		r.mu.Lock()
		r.since, r.superseded = map[int32]time.Time{}, nil
		r.mu.Unlock()
		return nil, nil
	}
	catalog, err := r.P.Primaries(ctx)
	if err != nil {
		return nil, err
	}
	// The same for the groups of a task. The others go on: a failover that waits for an operator, or that is started again and again for a server that
	// does not answer, must not keep a group down that it does not touch.
	prim := map[int32]string{}
	r.mu.Lock()
	for g, server := range catalog {
		if busy.Has(g) {
			delete(r.since, g)
			delete(r.superseded, g)
			continue
		}
		prim[g] = server
	}
	r.mu.Unlock()
	done := r.retake(ctx, prim)
	for g, server := range prim {
		st, serr := r.P.State(ctx, server, g)
		if serr != nil {
			continue // a server that does not answer is looked at again
		}
		held := st.Quiesced || st.Relinquished || st.EpochHeld
		r.mu.Lock()
		first, seen := r.since[g]
		if !held {
			delete(r.since, g)
			r.mu.Unlock()
			continue
		}
		if !seen {
			r.since[g] = r.now()
			r.mu.Unlock()
			continue
		}
		r.mu.Unlock()
		if r.now().Sub(first) < orDur(r.Grace, time.Minute) {
			continue
		}
		// Look at the tasks again just before: a task that began meanwhile owns the hold.
		if busy, err := r.P.Busy(ctx); err != nil || busy.Has(g) {
			continue
		}
		r.P.Log("repairing a group that a switchover left held", "group", g, "server", server, "quiesced", st.Quiesced, "relinquished", st.Relinquished)
		term, terr := r.P.Term(ctx)
		if terr != nil {
			continue
		}
		var unpromoted []string
		var proven GroupEpoch
		if epoch, owner, err := r.P.TopEpoch(ctx, g); err == nil {
			proven = GroupEpoch{Epoch: epoch, Owner: owner} // before the servers are asked
		}
		if st.EpochHeld {
			// Held by the epochs: it can be given back only what a server that is seen to be a standby still has taken (ADR 0091).
			unpromoted = r.standbys(ctx, server, g)
			if len(unpromoted) == 0 && !st.Quiesced && !st.Relinquished {
				continue
			}
		}
		// POST /failover/resume is leader-only on purpose (it is not "leader or held back"): it starts a primary, which a server whose instance waits
		// for its lease must not do on the word of the peers alone. A server that is held back answers 503, the group stays in r.since (it is deleted
		// only after both calls succeeded) and the next round of Run repeats the repair.
		rerr := errors.Join(r.P.Resume(ctx, server, g, term, proven, unpromoted), r.P.Unquiesce(ctx, server, g, term))
		if rerr != nil {
			r.P.Log(fmt.Sprintf("the repair of group %d did not finish; it is repeated", g), "error", rerr.Error())
			continue
		}
		r.mu.Lock()
		delete(r.since, g)
		r.mu.Unlock()
		done = append(done, g)
	}
	return done, nil
}

// standbys are the servers other than the primary's that show a standby of the group in recovery.
func (r *Repair) standbys(ctx context.Context, primary string, g int32) []string {
	servers, err := r.P.Servers(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range servers {
		if s == primary {
			continue
		}
		if st, err := r.P.State(ctx, s, g); err == nil && st.ShowsStandby() {
			out = append(out, s)
		}
	}
	return out
}

// Run loops until ctx ends.
func (r *Repair) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if _, err := r.Step(ctx); err != nil && ctx.Err() == nil {
			r.P.Log("the repair of switchovers cannot read the cluster", "error", err.Error())
		}
		select {
		case <-ctx.Done():
		case <-time.After(orDur(r.Interval, 15*time.Second)):
		}
	}
}

// retake looks for groups whose epoch a majority records for another server than the catalog primary while no failover of the group is unfinished: a
// promotion took the epoch and did not happen, or the catalog did not follow. After Grace the primary's server is told to look (it decides
// itself, after asking the owner of the epoch). Its server is held back then and takes neither the state nor the resume call.
func (r *Repair) retake(ctx context.Context, prim map[int32]string) []int32 {
	if len(prim) == 0 {
		return nil
	}
	epochs, err := r.P.Epochs(ctx)
	if err != nil {
		return nil // without a majority nothing can be claimed either
	}
	var done []int32
	for g, server := range prim {
		top, ok := epochs[g]
		r.mu.Lock()
		if r.superseded == nil {
			r.superseded = map[int32]time.Time{}
		}
		if !ok || top.Epoch <= 0 || top.Owner == "" {
			delete(r.superseded, g)
			r.mu.Unlock()
			continue
		}
		if top.Owner == server {
			// The epoch is still the primary's own. A server that answers and refuses to tell its state is held back, and neither the state nor the
			// resume call reaches it: the mark that a switchover left there (no epoch was taken, the candidate is gone) is ended by the server itself.
			r.mu.Unlock()
			_, serr := r.P.State(ctx, server, g)
			var refused *CallError
			r.mu.Lock()
			if !errors.As(serr, &refused) {
				delete(r.superseded, g)
				r.mu.Unlock()
				continue
			}
		}
		first, seen := r.superseded[g]
		if !seen {
			r.superseded[g] = r.now()
		}
		r.mu.Unlock()
		if !seen || r.now().Sub(first) < orDur(r.Grace, time.Minute) {
			continue
		}
		if busy, err := r.P.Busy(ctx); err != nil || busy.Has(g) {
			continue
		}
		term, terr := r.P.Term(ctx)
		if terr != nil {
			continue
		}
		req := RetakeRequest{Group: g, Task: r.P.LastFailover(ctx, g), Epoch: top.Epoch, ExpectedTerm: term}
		why := "asking the primary of a group to take it again: its epoch is recorded for a server that may not have promoted"
		if top.Owner == server {
			why = "asking the primary of a group to take it again: it refuses to tell its state, and no server took a newer epoch"
		}
		r.P.Log(why, "group", g, "server", server, "owner", top.Owner, "epoch", top.Epoch)
		// An error is kept for the next round: the owner may not answer yet.
		if err := r.P.Retake(ctx, server, req); err != nil {
			r.P.Log(fmt.Sprintf("group %d was not taken again; it is asked again", g), "error", err.Error())
			continue
		}
		r.mu.Lock()
		delete(r.superseded, g) // a claim that did not take is asked for again after another Grace
		r.mu.Unlock()
		done = append(done, g)
	}
	return done
}
