// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

// A primary that this server holds back (the fence or the wait marker) may have been failed over while it was down
// or cut off (issue 120). A majority of grants alone does not show that: a grantor grants any caller once the lease
// of the current holder has run out, so an old primary that comes back while the new one is down would be granted it
// and would start writable on the old history. Before this server asks for the lease of a held primary, the other
// servers must therefore confirm that the lease of the group did not move away from it. It asks BEFORE the first
// request, because a grant overwrites the record that shows who held the lease.

// lostHolderMarker is the base name of the per group file that names a server to which the group was handed and whose grant records no longer hold the
// primary of this server back: the operator declared it lost, or the leader that rolls a switchover back knows that nothing was promoted there.
const lostHolderMarker = "lostholder"

// ErrNotConfirmed means that the cluster did not confirm that the primary of the group is still this server's.
var ErrNotConfirmed = errors.New("lease: the cluster has not confirmed that the primary of the group is still on this server")

// ClusterView is what a confirmation asks of the cluster.
type ClusterView interface {
	// Grants lists the grant records that the server keeps (GET /lease/state).
	Grants(ctx context.Context, server string) ([]Entry, error)
	// Claims says whether the server runs the primary of the group, or is taking it over.
	Claims(ctx context.Context, server string, group int32) (bool, error)
}

// ConfirmPrimary says whether the primary of the group may still be this server's (self); own are the grant records of
// this server's grantor, lost is the server the operator declared lost ("" for none). The rule:
//
//   - a majority of the members (this server included) must answer;
//   - when a majority of the records name this server, no other server can have obtained a majority since;
//   - else every other server that a record names must answer and must not claim the primary of the group.
func ConfirmPrimary(ctx context.Context, v ClusterView, self string, group int32, members []string, own []Entry, lost string) error {
	holderOf := func(entries []Entry) string {
		for _, e := range entries {
			if e.Group == group {
				return e.Holder
			}
		}
		return ""
	}
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		holders  = []string{holderOf(own)}
		answered = 1
	)
	for _, s := range members {
		if s == self {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			entries, err := v.Grants(ctx, s)
			if err != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			answered++
			holders = append(holders, holderOf(entries))
		}()
	}
	wg.Wait()
	need := majority(members)
	if answered < need {
		return fmt.Errorf("%w: %d of %d servers answer, %d are needed", ErrNotConfirmed, answered, len(members), need)
	}
	mine := 0
	var others []string
	for _, h := range holders {
		switch {
		case h == self:
			mine++
		case h != "" && h != lost && slices.Contains(members, h) && !slices.Contains(others, h):
			others = append(others, h)
		}
	}
	if mine >= need {
		return nil
	}
	for _, h := range others {
		claims, err := v.Claims(ctx, h, group)
		if err != nil {
			return fmt.Errorf("%w: the lease was last given to %s, which does not answer", ErrNotConfirmed, h)
		}
		if claims {
			return fmt.Errorf("%w: %s holds the primary of the group now", ErrNotConfirmed, h)
		}
	}
	return nil
}

// DeclareLost records that the records naming server, to which the group was handed, do not hold this server's primary back (see lostHolderMarker).
func (m *Manager) DeclareLost(group int32, server string) error {
	return writeLostHolder(m.c.Dir, group, server)
}

func writeLostHolder(dir string, group int32, server string) error {
	return pki.WriteFile(MarkerPath(dir, lostHolderMarker, group), []byte(server+"\n"), 0o600)
}

func readLostHolder(dir string, group int32) string {
	b, err := os.ReadFile(MarkerPath(dir, lostHolderMarker, group)) //nolint:gosec // fixed name in the lease directory
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// confirmHeld is asked before a renewal round of a group: true when the round may be sent. Only a primary that is held
// back by a marker needs the confirmation; a lease that is adopted for a failover guards no old primary.
func (m *Manager) confirmHeld(ctx context.Context, group int32, members []string) bool {
	if m.c.Confirm == nil || m.adoptionOf(group) != nil || !Waiting(m.c.Dir, group) {
		return true
	}
	cctx, cancel := context.WithTimeout(ctx, m.c.Duration-m.c.Margin)
	defer cancel()
	var own []Entry
	if m.c.Grantor != nil {
		own = m.c.Grantor.Snapshot()
	}
	err := m.c.Confirm(cctx, group, members, own, readLostHolder(m.c.Dir, group))
	why := ""
	if err != nil {
		why = err.Error()
	}
	m.mu.Lock()
	changed := m.unconfirmed[group] != why
	if m.unconfirmed == nil {
		m.unconfirmed = map[int32]string{}
	}
	m.unconfirmed[group] = why
	m.mu.Unlock()
	if changed && err != nil {
		m.c.Log.Warn("the primary of a shard group is held back: its lease is not asked for", "group", group, "reason", why)
	}
	return err == nil
}
