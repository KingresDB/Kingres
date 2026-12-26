// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

// A primary that this server holds back (the fence or the wait marker) may have been failed over while it was down or
// cut off (issue 120, ADR 0091). A majority of grants alone does not show that: a grantor grants any caller once the
// lease of the current holder has run out. Before this server asks for the lease of a held primary, the other servers
// must therefore confirm it. It asks BEFORE the first request, because a grant overwrites the record of the holder.

// lostHolderMarker is the base name of the per group file that declares servers that need not be asked about the
// hold of this server's primary: the operator declared them lost, or the leader that rolls a switchover back knows
// that nothing was promoted there. It belongs to one hold (see declaration).
const lostHolderMarker = "lostholder"

// ErrNotConfirmed means that the cluster did not confirm that the primary of the group is still this server's.
var ErrNotConfirmed = errors.New("lease: the cluster has not confirmed that the primary of the group is still on this server")

// TermUnknown is the term of a claim that no role file backs (an adopted or a remembered lease).
const TermUnknown int64 = -1

// confirmCallTimeout bounds one question to one server, so that a server that does not answer (powered off, packets
// dropped) does not use up the time of the others.
const confirmCallTimeout = 2 * time.Second

// Claim says that a server runs the primary of a group or is taking it over; Term is the term of its role file.
type Claim struct {
	Group int32 `json:"group"`
	Term  int64 `json:"term"`
}

// View is what a server last read in its copy of the catalog: the catalog term and the primary of each group.
type View struct {
	Term      int64            `json:"term"`
	Primaries map[int32]string `json:"primaries,omitempty"`
}

// PeerState is what one server says.
type PeerState struct {
	Grants []Entry
	// Claims is nil for a server of an older version, which does not say what it runs.
	Claims  []Claim
	View    View
	Members []string
}

// ClusterView asks another server (GET /lease/state).
type ClusterView interface {
	State(ctx context.Context, server string) (PeerState, error)
}

// Hold describes the held primary that wants its lease.
type Hold struct {
	Self  string
	Group int32
	// Members are the servers this server's cached topology lists; Own the records of its grantor; View its cached catalog.
	Members []string
	Own     []Entry
	View    View
	// Term is the term of this server's own role file of the primary (TermUnknown without one).
	Term int64
	// Lost are the servers declared lost for this hold.
	Lost []string
	// CallTimeout bounds one question (0: confirmCallTimeout).
	CallTimeout time.Duration
}

// ConfirmPrimary says whether the primary of the group may still be this server's. Every member is asked once, at the
// same time; servers that an answer or a record names and that were not asked are asked as well. When in doubt the
// answer is no:
//
//   - a majority of all members that anyone names (this server included) must answer;
//   - no catalog (this server's or an answer's) that is newer than what this server ran under names another primary;
//   - no answering server claims the primary, unless its claim is provably older (a lower term, or the same term while
//     a majority of the grant records name this server);
//   - unless a majority of the records name this server, every member and every named holder must answer, and each
//     must say what it runs.
//
// A server declared lost is left out only while it does not answer.
func ConfirmPrimary(ctx context.Context, v ClusterView, h Hold) error {
	timeout := h.CallTimeout
	if timeout <= 0 {
		timeout = confirmCallTimeout
	}
	holderOf := func(entries []Entry) string {
		for _, e := range entries {
			if e.Group == h.Group {
				return e.Holder
			}
		}
		return ""
	}
	var mu sync.Mutex
	answers := map[string]PeerState{}
	asked := map[string]bool{h.Self: true}
	members := map[string]bool{h.Self: true}
	named := map[string]bool{}
	for _, s := range h.Members {
		members[s] = true
	}
	if x := holderOf(h.Own); x != "" {
		named[x] = true
	}
	for {
		var next []string
		for _, set := range []map[string]bool{members, named} {
			for s := range set {
				if !asked[s] {
					asked[s] = true
					next = append(next, s)
				}
			}
		}
		if len(next) == 0 || ctx.Err() != nil {
			break
		}
		var wg sync.WaitGroup
		for _, s := range next {
			wg.Add(1)
			go func() {
				defer wg.Done()
				cctx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				st, err := v.State(cctx, s)
				if err != nil {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				answers[s] = st
			}()
		}
		wg.Wait()
		for _, st := range answers {
			for _, s := range st.Members {
				members[s] = true
			}
			if x := holderOf(st.Grants); x != "" {
				named[x] = true
			}
		}
	}

	lost := map[string]bool{}
	for _, s := range h.Lost {
		if _, heard := answers[s]; !heard && s != h.Self {
			lost[s] = true
		}
	}
	answered, mine := 1, 0
	if holderOf(h.Own) == h.Self {
		mine++
	}
	for s, st := range answers {
		if members[s] {
			answered++
			if holderOf(st.Grants) == h.Self {
				mine++
			}
		}
	}
	all := slices.Sorted(maps.Keys(members))
	need := majority(all)
	if answered < need {
		return fmt.Errorf("%w: %d of %d servers answer, %d are needed", ErrNotConfirmed, answered, len(all), need)
	}
	majorityMine := mine >= need

	// Who does a catalog name, when it is newer than the one this server ran under?
	elsewhere := func(view View, newerThan int64) string {
		p := view.Primaries[h.Group]
		if view.Term > newerThan && p != "" && p != h.Self && !lost[p] {
			return p
		}
		return ""
	}
	if p := elsewhere(h.View, h.Term); h.Term != TermUnknown && p != "" {
		return fmt.Errorf("%w: the catalog of this server names %s as the primary at term %d", ErrNotConfirmed, p, h.View.Term)
	}
	for _, s := range slices.Sorted(maps.Keys(answers)) {
		st := answers[s]
		if p := elsewhere(st.View, max(h.View.Term, h.Term)); p != "" {
			return fmt.Errorf("%w: %s knows %s as the primary at the newer term %d", ErrNotConfirmed, s, p, st.View.Term)
		}
		if st.Claims == nil {
			if !majorityMine {
				return fmt.Errorf("%w: %s runs an older version and does not say which primaries it runs", ErrNotConfirmed, s)
			}
			continue
		}
		for _, c := range st.Claims {
			if c.Group != h.Group {
				continue
			}
			older := c.Term != TermUnknown && h.Term != TermUnknown && (c.Term < h.Term || (c.Term == h.Term && majorityMine))
			if !older {
				return fmt.Errorf("%w: %s runs or takes over the primary of the group", ErrNotConfirmed, s)
			}
		}
	}
	if majorityMine {
		return nil
	}
	for _, set := range []map[string]bool{members, named} {
		for _, s := range slices.Sorted(maps.Keys(set)) {
			if _, ok := answers[s]; !ok && s != h.Self && !lost[s] {
				return fmt.Errorf("%w: the records do not show this server as the holder and %s does not answer", ErrNotConfirmed, s)
			}
		}
	}
	return nil
}

// declaration is the content of the lostholder file. It names servers for one hold: it is removed by every round
// that wins the lease and by everything that begins another hold or hand-over, and it is void once the catalog has
// a newer term than the one it was made under (another promotion happened).
type declaration struct {
	Servers []string `json:"servers"`
	Term    int64    `json:"term"`
}

// writeDeclaration adds server to the declaration of the group's hold made at catalog term term.
func writeDeclaration(dir string, group int32, server string, term int64) error {
	d := declaration{Term: term}
	if old, ok := readDeclaration(dir, group); ok && old.Term == term {
		d.Servers = old.Servers
	}
	if !slices.Contains(d.Servers, server) {
		d.Servers = append(d.Servers, server)
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return pki.WriteFile(MarkerPath(dir, lostHolderMarker, group), append(b, '\n'), 0o600)
}

func readDeclaration(dir string, group int32) (declaration, bool) {
	var d declaration
	b, err := os.ReadFile(MarkerPath(dir, lostHolderMarker, group)) //nolint:gosec // fixed name in the lease directory
	if err != nil || json.Unmarshal([]byte(strings.TrimSpace(string(b))), &d) != nil {
		return declaration{}, false
	}
	return d, true
}

func forgetDeclaration(dir string, group int32) {
	_ = os.Remove(MarkerPath(dir, lostHolderMarker, group))
}

// declaredLost are the servers of the declaration that is still valid under the catalog term now.
func declaredLost(dir string, group int32, now int64) []string {
	d, ok := readDeclaration(dir, group)
	if !ok || now > d.Term {
		return nil
	}
	return d.Servers
}

// cachedView is the catalog view of the topology cache file.
func cachedView(dir string) View {
	t := readTopology(dir)
	return View{Term: t.Term, Primaries: t.Primaries}
}

// DeclareLost records, for the hold the group is in, that server need not be asked and that what names it does not
// hold this server's primary back.
func (m *Manager) DeclareLost(group int32, server string) error {
	return writeDeclaration(m.c.Dir, group, server, m.View().Term)
}

// View is the catalog view of the cached topology.
func (m *Manager) View() View {
	m.mu.Lock()
	defer m.mu.Unlock()
	return View{Term: m.topo.Term, Primaries: maps.Clone(m.topo.Primaries)}
}

// Members are the servers of the cached topology.
func (m *Manager) Members() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.topo.Members)
}

// HeldReason says why primaries are held back ("" when none is).
func (m *Manager) HeldReason() string {
	var out []string
	for _, h := range m.Held() {
		out = append(out, fmt.Sprintf("shard group %d: %s", h.Group, h.Reason))
	}
	return strings.Join(out, "; ")
}

// HeldPrimary is a primary this server holds back because it was not confirmed.
type HeldPrimary struct {
	Group  int32  `json:"group"`
	Reason string `json:"reason"`
}

// Held lists the primaries that are held back now: a group that stopped waiting (it became a standby, it was handed over) is not listed
// whatever the last confirmation said.
func (m *Manager) Held() []HeldPrimary {
	m.mu.Lock()
	why := maps.Clone(m.unconfirmed)
	relinquished := maps.Clone(m.relinq)
	m.mu.Unlock()
	var out []HeldPrimary
	for _, g := range slices.Sorted(maps.Keys(why)) {
		if why[g] != "" && !relinquished[g] && Waiting(m.c.Dir, g) {
			out = append(out, HeldPrimary{Group: g, Reason: why[g]})
		}
	}
	return out
}

// confirmHeld is asked before a renewal round of a group: true when the round may be sent. Only a primary that is held
// back by a marker needs the confirmation; a lease that is adopted for a failover guards no old primary.
func (m *Manager) confirmHeld(ctx context.Context, group int32, members []string) bool {
	if m.c.Confirm == nil || m.adoptionOf(group) != nil || !Waiting(m.c.Dir, group) {
		m.setHeldWhy(group, nil)
		return true
	}
	cctx, cancel := context.WithTimeout(ctx, m.c.Duration-m.c.Margin)
	defer cancel()
	var own []Entry
	if m.c.Grantor != nil {
		own = m.c.Grantor.Snapshot()
	}
	view := m.View()
	err := m.c.Confirm(cctx, Hold{Self: m.c.Self, Group: group, Members: members, Own: own, View: view, Term: TermUnknown, Lost: declaredLost(m.c.Dir, group, view.Term)})
	m.setHeldWhy(group, err)
	return err == nil
}

func (m *Manager) setHeldWhy(group int32, err error) {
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
}
