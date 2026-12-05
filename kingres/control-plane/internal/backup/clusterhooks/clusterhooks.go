// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package clusterhooks is what a restore of a cluster does to the cluster around the restore of its instances (design 13.2 steps 3, 4, 11, 13 and 16): the hold of the clients
// and its release, the reading and the raising of the sequences, and the reconciliation of the restored system database. It works through a small interface (Cluster), so that
// the logic is tested with no cluster, and through two functions on a connection (ReadSequences, RaiseSequences) that a server runs on the primary of a group and that are
// tested against a real PostgreSQL instance.
package clusterhooks

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/seqmargin"
)

// Sequence is the last_value of one sequence of one database, as one primary reads it.
type Sequence struct {
	Database string `json:"database"`
	Schema   string `json:"schema"`
	Name     string `json:"name"`
	Value    int64  `json:"value"`
	// Increment, Min, Max and Cycle are what steps and bounds the sequence (pg_sequences): a sequence that counts down is raised downwards, and none is set outside its limits.
	Increment int64 `json:"increment,omitempty"`
	Min       int64 `json:"min,omitempty"`
	Max       int64 `json:"max,omitempty"`
	Cycle     bool  `json:"cycle,omitempty"`
	// NeverCalled says that the sequence had handed out nothing when it was read (its last_value is NULL); Value is then the value before its first (start minus increment).
	NeverCalled bool `json:"neverCalled,omitempty"`
}

// Cluster is what the hooks need of the cluster: where the primaries run, the hold of one primary and what is read from and written to its sequences.
type Cluster interface {
	// Primaries says which server runs the primary of each group (the map group is group 0).
	Primaries(ctx context.Context) (map[int]string, error)
	// Quiesce puts the hold rules on the primary of the group and ends the sessions that are not the service's; it answers how many sessions are left.
	Quiesce(ctx context.Context, server string, group int) (remaining int, err error)
	// Unquiesce takes the hold rules off the primary of the group; nothing to take off is not an error.
	Unquiesce(ctx context.Context, server string, group int) error
	// ReadSequences reads every sequence of every user database of the primary of the group.
	ReadSequences(ctx context.Context, server string, group int) ([]Sequence, error)
	// RaiseSequences sets the sequences of the primary of the group forward.
	RaiseSequences(ctx context.Context, server string, group int, to []Sequence) error
}

// Hooks implements what jobs.ClusterHooks asks for the cluster, over a Cluster.
type Hooks struct {
	C Cluster
	// HoldWait is how long the sessions of a group are given to end (default two minutes); Poll how often they are counted (default 500 ms).
	HoldWait time.Duration
	Poll     time.Duration

	mu   sync.Mutex
	held map[int]string
}

func (h *Hooks) holdWait() time.Duration {
	if h.HoldWait > 0 {
		return h.HoldWait
	}
	return 2 * time.Minute
}

func (h *Hooks) poll() time.Duration {
	if h.Poll > 0 {
		return h.Poll
	}
	return 500 * time.Millisecond
}

// ErrSessionsRemain means the sessions of a group did not end in time.
var ErrSessionsRemain = errors.New("client sessions would not end")

// Hold puts the hold rules on the primary of every group, the map group included, and ends every session that is not the service's. A group that cannot be held makes the call
// fail with the group's name; the groups that were held are let in again by Release (the task calls it when a step before the point of no return fails).
func (h *Hooks) Hold(ctx context.Context) error {
	prim, err := h.C.Primaries(ctx)
	if err != nil {
		return fmt.Errorf("reading where the primaries run: %w", err)
	}
	groups := sortedGroups(prim)
	for _, g := range groups {
		server := prim[g]
		h.mu.Lock()
		if h.held == nil {
			h.held = map[int]string{}
		}
		h.held[g] = server // noted before the call: a hold that fails half way is released as well
		h.mu.Unlock()
		deadline := time.Now().Add(h.holdWait())
		for {
			left, err := h.C.Quiesce(ctx, server, g)
			if err != nil {
				return fmt.Errorf("holding group %d on %s: %w", g, server, err)
			}
			if left == 0 {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("holding group %d on %s: %w (%d left)", g, server, ErrSessionsRemain, left)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(h.poll()):
			}
		}
	}
	return nil
}

// Release lets the clients in again: on the primaries that were held and on the primaries that run now (after the managers restarted the memory of what was held is gone, and
// the instances that were restored never had the hold). A group that cannot be released is reported, and the others are still released.
func (h *Hooks) Release(ctx context.Context) error {
	h.mu.Lock()
	targets := map[int]string{}
	for g, s := range h.held {
		targets[g] = s
	}
	h.mu.Unlock()
	if prim, err := h.C.Primaries(ctx); err == nil {
		for g, s := range prim {
			targets[g] = s
		}
	}
	var errs []error
	for _, g := range sortedGroups(targets) {
		if err := h.C.Unquiesce(ctx, targets[g], g); err != nil {
			errs = append(errs, fmt.Errorf("letting the clients in to group %d on %s: %w", g, targets[g], err))
			continue
		}
		h.mu.Lock()
		delete(h.held, g)
		h.mu.Unlock()
	}
	return errors.Join(errs...)
}

// Sequences reads the last_value of every sequence of every user database on every primary.
func (h *Hooks) Sequences(ctx context.Context) (seqmargin.Reading, error) {
	prim, err := h.C.Primaries(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading where the primaries run: %w", err)
	}
	out := seqmargin.Reading{}
	for _, g := range sortedGroups(prim) {
		rows, err := h.C.ReadSequences(ctx, prim[g], g)
		if err != nil {
			return nil, fmt.Errorf("reading the sequences of group %d on %s: %w", g, prim[g], err)
		}
		for _, r := range rows {
			out[seqmargin.Key{Group: g, Database: r.Database, Schema: r.Schema, Name: r.Name}] = seqmargin.Seq{Last: r.Value, Increment: r.Increment, Min: r.Min, Max: r.Max, Cycle: r.Cycle, NeverCalled: r.NeverCalled}
		}
	}
	return out, nil
}

// RaiseSequences sets the sequences forward, group by group, on the primary of each. A raise for a group that has no primary is an error: the values would be handed out again.
func (h *Hooks) RaiseSequences(ctx context.Context, raises []seqmargin.Raise) error {
	if len(raises) == 0 {
		return nil
	}
	prim, err := h.C.Primaries(ctx)
	if err != nil {
		return fmt.Errorf("reading where the primaries run: %w", err)
	}
	byGroup := map[int][]Sequence{}
	for _, r := range seqmargin.Needed(raises) {
		k := r.Key
		byGroup[k.Group] = append(byGroup[k.Group], Sequence{Database: k.Database, Schema: k.Schema, Name: k.Name, Value: r.To})
	}
	for _, g := range sortedGroups(prim2(byGroup)) {
		server, ok := prim[g]
		if !ok {
			return fmt.Errorf("group %d has sequences to raise and no primary runs: they would be handed out again", g)
		}
		if err := h.C.RaiseSequences(ctx, server, g, byGroup[g]); err != nil {
			return fmt.Errorf("raising the sequences of group %d on %s: %w", g, server, err)
		}
	}
	return nil
}

func prim2(m map[int][]Sequence) map[int]string {
	out := map[int]string{}
	for g := range m {
		out[g] = ""
	}
	return out
}

func sortedGroups(m map[int]string) []int {
	out := make([]int, 0, len(m))
	for g := range m {
		out = append(out, g)
	}
	sort.Ints(out)
	return out
}
