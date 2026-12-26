// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Epochs (ADR 0091). Every shard group has an epoch, raised by every decision that makes another data directory, or the same one anew, the
// primary. A data directory keeps its epoch in its role file, a grantor keeps (epoch, owner) of every group and never lowers it, and a
// lease that guards a data directory is granted only for an epoch that is not below the record (and, when equal, only to its owner). A
// promoted primary has its epoch on a majority before it is promoted, so no directory with a lower epoch can get a majority again.
package lease

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

// ClaimMarker is the base name of the per group file that says "the data directory of this server takes a new epoch with its next lease
// round": a new group, the activation of the rule, a proven rollback, or the operator's command.
const ClaimMarker = "claimepoch"

// EpochRecord is what a grantor keeps of a group.
type EpochRecord struct {
	Epoch int64
	Owner string
}

type persistedEpoch struct {
	Group int32  `json:"group"`
	Epoch int64  `json:"epoch"`
	Owner string `json:"owner"`
}

// accepts is the epoch rule of a request for a lease that guards a data directory.
func (g *Grantor) accepts(holder string, req Request, rec EpochRecord, known bool) bool {
	if g.blank && !known {
		// The records of this server were lost, or it has just joined: it counts only what a holder of a majority or an explicit decision says.
		return req.Held || req.Claim
	}
	if req.Epoch < rec.Epoch {
		return false
	}
	return req.Epoch > rec.Epoch || rec.Epoch == 0 || rec.Owner == holder
}

// DeclareNewCluster says that no group of this cluster was ever promoted, so a grantor without a file may grant at once. Only the
// bootstrap of a new cluster calls it: it is never guessed from an empty directory, and a server that joins a cluster must not call it.
func (g *Grantor) DeclareNewCluster() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	was := g.blank
	g.blank = false
	if err := g.persistLocked(); err != nil {
		g.blank = was
		return fmt.Errorf("lease: recording that the cluster is new: %w", err)
	}
	return nil
}

// Learn is how a server becomes a member: records are the highest ones a majority of the cluster has (Manager.Records). They are merged, never
// lowered, and the grantor counts from now on. Every change of the members gives them to every server of the new set before it takes effect,
// so that a majority of the new set still has every record.
func (g *Grantor) Learn(records map[int32]EpochRecord) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	was, old := g.blank, maps.Clone(g.epochs)
	g.blank = false
	for group, r := range records {
		if cur, ok := g.epochs[group]; !ok || r.Epoch > cur.Epoch {
			g.epochs[group] = r
		}
	}
	if err := g.persistLocked(); err != nil {
		g.blank, g.epochs = was, old
		return fmt.Errorf("lease: recording the epochs: %w", err)
	}
	return nil
}

// Records is the highest record of each of the groups that a majority of the members has.
func (m *Manager) Records(ctx context.Context, members []string, groups []int32) (map[int32]EpochRecord, error) {
	out := map[int32]EpochRecord{}
	for _, group := range groups {
		r, err := m.probe(ctx, group, members)
		if err != nil {
			return nil, err
		}
		if r.Owner != "" {
			out[group] = r
		}
	}
	return out, nil
}

// Epochs lists the records of this grantor.
func (g *Grantor) Epochs() map[int32]EpochRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.epochs)
}

// probe asks every member what it has recorded of the group, without asking for anything, and returns the highest epoch when a majority
// answered.
func (m *Manager) probe(ctx context.Context, group int32, members []string) (EpochRecord, error) {
	req := Request{Group: group, DurationMs: m.c.Duration.Milliseconds(), DryRun: true, NoData: true}
	ctx, cancel := context.WithTimeout(ctx, m.c.Duration-m.c.Margin)
	defer cancel()
	type answer struct {
		r   Reply
		err error
	}
	results := make(chan answer, len(members))
	for _, s := range members {
		go func() {
			if s == m.c.Self {
				r, err := m.c.Grantor.Decide(m.c.Self, req, m.c.Duration)
				results <- answer{r, err}
				return
			}
			r, err := m.c.Voter.Grant(ctx, s, req)
			results <- answer{r, err}
		}()
	}
	var top EpochRecord
	n := 0
	for range members {
		if a := <-results; a.err == nil {
			n++
			if a.r.Owner != "" && (top.Owner == "" || a.r.Epoch > top.Epoch) {
				top = EpochRecord{Epoch: a.r.Epoch, Owner: a.r.Owner}
			}
		}
	}
	if n < majority(members) {
		return EpochRecord{}, fmt.Errorf("lease: only %d of %d servers answered for the epoch of shard group %d", n, len(members), group)
	}
	return top, nil
}

// roundRequest is what a renewal round of the group asks for.
func (m *Manager) roundRequest(ctx context.Context, group int32, members []string) Request {
	req := Request{Group: group, DurationMs: m.c.Duration.Milliseconds()}
	if a := m.adoptionOf(group); a != nil && !a.attached {
		req.NoData = true
		return req
	}
	if m.c.Epoch != nil {
		req.Epoch = m.c.Epoch(group)
		m.applyClaim(ctx, members, &req)
	}
	m.mu.Lock()
	st := m.groups[group]
	// A one-server cluster has nobody to hear it from: it behaves as before, whatever its files say.
	req.Held = len(members) == 1 || (st != nil && st.data && st.epoch == req.Epoch && st.have && !st.lost && m.c.Clock.Mono() < st.validUntil-m.c.Margin)
	m.mu.Unlock()
	return req
}

// applyClaim raises the epoch of the directory for a claim marker. A claim is good for one state of the group: it names the highest epoch
// that existed when it was made, and anything newer voids it. So a claim that was not used (the server went away first) can never give an
// old directory the group after somebody else was promoted.
func (m *Manager) applyClaim(ctx context.Context, members []string, req *Request) {
	group := req.Group
	at, raised, ok := readClaim(m.c.Dir, group)
	if !ok {
		return
	}
	top, err := m.probe(ctx, group, members)
	if err != nil {
		m.c.Log.Warn("a new epoch cannot be taken yet", "group", group, "error", err)
		return
	}
	if top.Epoch > max(at, raised) || raised > 0 && top.Epoch == raised && top.Owner != m.c.Self {
		m.c.Log.Warn("a claim of a shard group is void: a newer epoch exists", "group", group, "epoch", top.Epoch, "owner", top.Owner)
		removeMarker(m.c.Dir, ClaimMarker, group)
		return
	}
	next := raised
	if next == 0 {
		next = max(at, top.Epoch, req.Epoch) + 1
	}
	if err := writeClaim(m.c.Dir, group, at, next); err == nil {
		err = m.c.SetEpoch(group, next)
		if err == nil {
			req.Epoch, req.Claim = next, true
			return
		}
	}
	m.c.Log.Error("writing the new epoch", "group", group)
}

func readClaim(dir string, group int32) (at, raised int64, ok bool) {
	b, err := os.ReadFile(MarkerPath(dir, ClaimMarker, group))
	if err != nil {
		return 0, 0, false
	}
	if _, err := fmt.Sscan(string(b), &at, &raised); err != nil {
		return 0, 0, false
	}
	return at, raised, true
}

func writeClaim(dir string, group int32, at, raised int64) error {
	return writeMarker(dir, ClaimMarker, group, fmt.Sprintf("%d %d", at, raised))
}

// wonData runs after a round that granted the lease for the data directory.
func (m *Manager) wonData(group int32, req Request) {
	if req.Claim {
		removeMarker(m.c.Dir, ClaimMarker, group)
		return
	}
	// The activation of the rule: a running primary that holds its lease takes epoch 1, so that every directory left over from before
	// (epoch 0) is refused. Never during a hand-over or a failover.
	if req.Epoch == 0 && m.c.Epoch != nil && m.c.Activate != nil && m.c.Activate(group) && m.adoptionOf(group) == nil && !m.Relinquished(group) {
		if err := ClaimEpoch(m.c.Dir, group, 0); err != nil {
			m.c.Log.Warn("switching the epoch rule on", "group", group, "error", err)
		}
	}
}

// refused runs after a round that reached no majority. A higher epoch means that another server was made the primary: what runs here is
// stopped at once, enforced or not.
func (m *Manager) refused(ctx context.Context, group int32, req Request, higher Reply, blank int) {
	switch {
	case req.NoData:
		return
	case higher.Epoch > req.Epoch:
		// Stop asking for a while: the grants this server still collects would keep the new primary from being granted.
		m.mu.Lock()
		m.state(group).quietUntil = m.c.Clock.Mono() + 2*(m.c.Duration+m.c.Margin)
		m.mu.Unlock()
		m.setHeld(group, fmt.Sprintf("%s was made the primary of this group (epoch %d, this directory has %d)", higher.Owner, higher.Epoch, req.Epoch))
	case blank > 0:
		m.setHeld(group, fmt.Sprintf("%d servers have no record of this group and wait to hear its holder", blank))
		return
	default:
		return
	}
	inst, have := m.instance(group)
	if !have {
		return
	}
	if up, err := inst.Running(ctx); err == nil && !up {
		return
	}
	m.mu.Lock()
	st := m.state(group)
	st.lost, st.have, st.triedFence, st.lastFence = true, false, true, m.c.Clock.Mono()
	m.mu.Unlock()
	if err := m.Fence(ctx, group); err != nil {
		m.c.Log.Error("fencing a primary that was superseded", "group", group, "error", err)
	}
}

// leaseIsForDirectory says that the lease held now was won for the data directory and its present epoch.
func (m *Manager) leaseIsForDirectory(group int32) bool {
	var epoch int64
	if m.c.Epoch != nil {
		epoch = m.c.Epoch(group)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.groups[group]
	return st != nil && st.data && st.epoch == epoch
}

// TakeEpoch is the step of a promotion before pg_promote: the holder-to-be, which holds the lease of the group, has a majority record the
// next epoch with itself as owner. The caller writes the returned epoch into the role file, flushed, before it promotes.
func (m *Manager) TakeEpoch(ctx context.Context, group int32) (int64, error) {
	rl := m.rmuFor(group)
	rl.Lock()
	defer rl.Unlock()
	t, ok := m.topologyNow()
	if !ok {
		return 0, errors.New("lease: the members of the cluster are not known")
	}
	top, err := m.probe(ctx, group, t.Members)
	if err != nil {
		return 0, err
	}
	if top.Epoch == 0 && (m.c.Activate == nil || !m.c.Activate(group)) {
		return 0, nil // the rule is not on (a member still runs 0.5.x): the promotion goes as before
	}
	req := Request{Group: group, DurationMs: m.c.Duration.Milliseconds(), Epoch: top.Epoch + 1, Claim: true}
	ctx, cancel := context.WithTimeout(ctx, m.c.Duration-m.c.Margin)
	defer cancel()
	results := make(chan bool, len(t.Members))
	for _, s := range t.Members {
		m.fl.add(group)
		go func() {
			defer m.fl.done(group)
			if s == m.c.Self {
				r, err := m.c.Grantor.Decide(m.c.Self, req, m.c.Duration)
				results <- err == nil && r.Granted
				return
			}
			r, err := m.c.Voter.Grant(ctx, s, req)
			// A server before 0.6.0 grants and records nothing: it does not count.
			results <- err == nil && r.Granted && r.Epoch == req.Epoch
		}()
	}
	n := 0
	for range t.Members {
		if <-results {
			n++
		}
	}
	if n < majority(t.Members) {
		return 0, fmt.Errorf("lease: only %d of %d servers recorded epoch %d of shard group %d", n, len(t.Members), req.Epoch, group)
	}
	return req.Epoch, nil
}

// ClaimEpoch writes the claim marker of a group (ClaimMarker). The operator's command uses it, with kingresd stopped, when a lost server
// must be given up; a proven rollback uses it to give the group back to its old primary. at is the highest epoch of the group that existed when
// the decision was made (the command and the leader read it from a majority).
func ClaimEpoch(dir string, group int32, at int64) error { return writeClaim(dir, group, at, 0) }

// HeldPrimary is a primary this server holds back because of the epochs, and why.
type HeldPrimary struct {
	Group  int32  `json:"group"`
	Reason string `json:"reason"`
}

func (m *Manager) setHeld(group int32, why string) {
	m.mu.Lock()
	changed := m.heldWhy[group] != why
	if m.heldWhy == nil {
		m.heldWhy = map[int32]string{}
	}
	m.heldWhy[group] = why
	m.mu.Unlock()
	if changed && why != "" {
		m.c.Log.Warn("the primary of a shard group is held back", "group", group, "reason", why)
	}
}

// Held lists the primaries that wait because of the epochs.
func (m *Manager) Held() []HeldPrimary {
	m.mu.Lock()
	why := maps.Clone(m.heldWhy)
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

// HeldReason is why the first held primary waits ("" when none does).
func (m *Manager) HeldReason() string {
	if h := m.Held(); len(h) > 0 {
		return h[0].Reason
	}
	return ""
}

// Members are the servers of the cluster as last read.
func (m *Manager) Members() []string {
	t, _ := m.topologyNow()
	return t.Members
}

func writeMarker(dir, base string, group int32, text string) error {
	return pki.WriteFile(MarkerPath(dir, base, group), []byte(text+"\n"), 0o600)
}
