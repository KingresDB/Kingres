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
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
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

// AllGroups as the group of a request asks for every record of a grantor.
const AllGroups = int32(-1)

// GroupRecord is the record of one group, on the wire and on disk.
type GroupRecord struct {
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
	if g.rolledBack && rec.Epoch == 0 {
		// The epochs from before are void: a directory that still has one is from before the rollback. Without one only the server this
		// grantor last saw holding the lease counts, the primary of the time without epochs; an older primary that starts first does not get
		// the group from here. An explicit word counts too.
		return req.Held || req.Claim || req.Epoch == 0 && (rec.Owner == "" || rec.Owner == holder)
	}
	if req.Epoch < rec.Epoch {
		return false
	}
	return req.Epoch > rec.Epoch || rec.Epoch == 0 || rec.Owner == holder
}

// OpenGrantor is NewGrantor for kingresd. A missing grants file means one of two things, and they are told apart explicitly: a server of a
// cluster that never wrote one with 0.6.0 (marker is absent: it was upgraded, and no epoch existed when it ran 0.5.x, so it has lost
// nothing), or a file that was lost, or a server that is not a member yet (the grantor abstains).
func OpenGrantor(clk clock.Clock, margin time.Duration, dir, marker string, member bool) (*Grantor, error) {
	g, err := NewGrantor(clk, margin, dir)
	if err != nil {
		return nil, err
	}
	g.marker = marker
	if _, err := os.Stat(marker); err == nil {
		return g, g.voidOlderEpochs()
	} else if !member {
		return g, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("lease: reading %s: %w", marker, err)
	}
	// Upgraded: the file (or what is in it) is that of 0.5.x.
	g.mu.Lock()
	defer g.mu.Unlock()
	g.blank = false
	if err := g.persistLocked(); err != nil {
		return nil, fmt.Errorf("lease: writing the grants of an upgraded server: %w", err)
	}
	return g, nil
}

func (g *Grantor) writeMarkerLocked() error {
	if g.marker == "" {
		return nil
	}
	if _, err := os.Stat(g.marker); err == nil {
		return nil
	}
	return pki.WriteFile(g.marker, []byte("the grants of this server are recorded with epochs\n"), 0o600)
}

func (g *Grantor) records() Reply {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := Reply{Granted: true, Blank: g.blank}
	for group, e := range g.epochs {
		r.Records = append(r.Records, GroupRecord{Group: group, Epoch: e.Epoch, Owner: e.Owner})
	}
	return r
}

// Learn is how a server takes part after a change of the members: records are the highest ones a majority of the cluster has (Manager.Records)
// and members the new set. The records are merged, never lowered, and the grantor counts from now on. Every change of the members gives them
// to every server of the new set before it takes effect, so that a majority of the new set still has every record.
func (g *Grantor) Learn(records []GroupRecord, members []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	was, old, told := g.blank, maps.Clone(g.epochs), g.told
	g.blank, g.told = false, slices.Clone(members)
	for _, r := range records {
		if cur, ok := g.epochs[r.Group]; !ok || r.Epoch > cur.Epoch {
			g.epochs[r.Group] = EpochRecord{Epoch: r.Epoch, Owner: r.Owner}
		}
	}
	if err := g.persistLocked(); err != nil {
		g.blank, g.epochs, g.told = was, old, told
		return fmt.Errorf("lease: recording the epochs: %w", err)
	}
	return nil
}

// Blank says whether the grantor was never told the records and abstains from counting.
func (g *Grantor) Blank() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.blank
}

// Heal gives a blank grantor the records again. Without it a server whose grants file was lost never counts again. Every recorded decision
// is on a majority of the members, so the records of any len-majority+1 of the others that have theirs include every decision.
func (m *Manager) Heal(ctx context.Context) {
	g := m.c.Grantor
	members := m.memberList()
	if g == nil || len(members) < 2 || !g.Blank() {
		return
	}
	others := slices.DeleteFunc(slices.Clone(members), func(s string) bool { return s == m.c.Self })
	top := map[int32]GroupRecord{}
	n := 0
	for _, a := range m.ask(ctx, others, Request{Group: AllGroups, DurationMs: m.c.Duration.Milliseconds(), DryRun: true, NoData: true}) {
		if a.err != nil || a.r.Blank {
			continue
		}
		n++
		for _, r := range a.r.Records {
			if cur, ok := top[r.Group]; !ok || r.Epoch > cur.Epoch {
				top[r.Group] = r
			}
		}
	}
	if n < len(members)-majority(members)+1 {
		return
	}
	if err := g.Learn(slices.Collect(maps.Values(top)), members); err != nil {
		m.c.Log.Warn("the epochs of the shard groups could not be recorded again", "error", err)
		return
	}
	m.c.Log.Info("the epochs of the shard groups were recorded again from the other servers", "servers", n)
}

// Told is the member list of the last change of the members.
func (g *Grantor) Told() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.told)
}

// Records is the highest record of every group that a majority of the members has. A grantor without its records does not count, except in a
// cluster of one, where there is nobody else.
func (m *Manager) Records(ctx context.Context, members []string) ([]GroupRecord, error) {
	top := map[int32]GroupRecord{}
	n := 0
	for _, a := range m.ask(ctx, members, Request{Group: AllGroups, DurationMs: m.c.Duration.Milliseconds(), DryRun: true, NoData: true}) {
		if a.err != nil || a.r.Blank && len(members) > 1 {
			continue
		}
		n++
		for _, r := range a.r.Records {
			if cur, ok := top[r.Group]; !ok || r.Epoch > cur.Epoch {
				top[r.Group] = r
			}
		}
	}
	if n < majority(members) {
		return nil, fmt.Errorf("lease: only %d of %d servers gave their records", n, len(members))
	}
	return slices.Collect(maps.Values(top)), nil
}

type answer struct {
	server string
	r      Reply
	err    error
}

// ask sends the request to every member at once.
func (m *Manager) ask(ctx context.Context, members []string, req Request) []answer {
	ctx, cancel := context.WithTimeout(ctx, m.c.Duration-m.c.Margin)
	defer cancel()
	results := make(chan answer, len(members))
	for _, s := range members {
		m.fl.add(req.Group)
		go func() {
			defer m.fl.done(req.Group)
			if s == m.c.Self {
				r, err := m.c.Grantor.Decide(m.c.Self, req, m.c.Duration)
				results <- answer{s, r, err}
				return
			}
			r, err := m.c.Voter.Grant(ctx, s, req)
			results <- answer{s, r, err}
		}()
	}
	out := make([]answer, 0, len(members))
	for range members {
		out = append(out, <-results)
	}
	return out
}

// Epochs lists the records of this grantor.
func (g *Grantor) Epochs() map[int32]EpochRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.epochs)
}

// probe asks every member what it has recorded of the group, without asking for anything, and returns the highest record when a majority
// answered. A grantor without its records does not count as an answer: the server that shares a majority with a promotion might be that one,
// and the maximum would be too low. blanks counts them all the same, for the operator's claim, which accepts that, and a cluster of one.
// live are the servers that another server's grantor names as the holder of a lease that has not run out.
func (m *Manager) probe(ctx context.Context, group int32, members []string, blanks bool) (top EpochRecord, live map[string]bool, err error) {
	req := Request{Group: group, DurationMs: m.c.Duration.Milliseconds(), DryRun: true, NoData: true}
	n := 0
	live = map[string]bool{}
	for _, a := range m.ask(ctx, members, req) {
		if a.err != nil {
			continue
		}
		if a.server != m.c.Self && !a.r.Granted && a.r.Holder != "" {
			live[a.r.Holder] = true
		}
		if !a.r.Blank || blanks || len(members) == 1 {
			n++
		}
		if a.r.Owner != "" && (top.Owner == "" || a.r.Epoch > top.Epoch) {
			top = EpochRecord{Epoch: a.r.Epoch, Owner: a.r.Owner}
		}
	}
	if n < majority(members) {
		return EpochRecord{}, nil, fmt.Errorf("lease: only %d of %d servers answered for the epoch of shard group %d", n, len(members), group)
	}
	return top, live, nil
}

// recordedForSelf counts the members that answer with the record (epoch, this server) for the group, and those that answer with another.
func (m *Manager) recordedForSelf(ctx context.Context, group int32, members []string, epoch int64) (yes, no int) {
	for _, a := range m.ask(ctx, members, Request{Group: group, DurationMs: m.c.Duration.Milliseconds(), DryRun: true, NoData: true}) {
		switch {
		case a.err != nil:
		case a.r.Epoch == epoch && a.r.Owner == m.c.Self:
			yes++
		default:
			no++
		}
	}
	return yes, no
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
	// A cluster of one has nobody to hear it from. A directory with an epoch was once in a larger cluster, so the count alone is not enough then.
	req.Held = len(members) == 1 && req.Epoch == 0 || (st != nil && st.data && st.epoch == req.Epoch && st.have && !st.lost && m.c.Clock.Mono() < st.validUntil-m.c.Margin)
	m.mu.Unlock()
	return req
}

// Claim is what a claim marker says.
type Claim struct {
	// At is the highest epoch of the group that existed when the claim was decided: anything newer voids it.
	At int64
	// Forced is the operator's command: grantors that lost their records count. Overrule is the operator's second confirmation: the claim
	// is made although the recorded owner holds a live lease.
	Forced, Overrule bool
	// Made is when the claim was decided, on this server's clock: a claim lives ClaimLife.
	Made time.Time
	// raised is the epoch the claim asks for (0: not asked yet). The role file gets it only once a majority has granted it (wonData).
	raised int64
}

// ClaimLife is how long a claim is good for. One that could not be used in that time is dropped: the situation it was decided in is gone.
const ClaimLife = 15 * time.Minute

// applyClaim makes a round ask for a higher epoch for a claim marker. A claim is good for one state of the group and for a short time: it names
// the highest epoch that existed when it was made, and anything newer voids it; so does the recorded owner going on to renew its lease. So a
// claim that was not used can never give an old directory the group after somebody else was promoted.
func (m *Manager) applyClaim(ctx context.Context, members []string, req *Request) {
	group := req.Group
	c, ok := readClaim(m.c.Dir, group)
	if !ok {
		m.setClaimWhy(group, "")
		return
	}
	drop := func(why string) {
		m.c.Log.Warn("a claim of a shard group is void", "group", group, "reason", why)
		removeMarker(m.c.Dir, ClaimMarker, group)
		m.setClaimWhy(group, why)
	}
	now := m.now()
	age := now.Sub(c.Made)
	expired := age > ClaimLife || age < -time.Minute
	unused := fmt.Sprintf("the claim made %s was not used in time; decide again", c.Made.UTC().Format(time.RFC3339))
	if expired && c.raised == 0 {
		drop(unused)
		return
	}
	if c.raised > 0 && req.Epoch >= c.raised {
		// The role file has the epoch already: only the marker was left.
		removeMarker(m.c.Dir, ClaimMarker, group)
		m.setClaimWhy(group, "")
		return
	}
	if expired {
		// A claim that a majority has recorded for this server, and that only could not be written here (a crash, a failed write), goes on:
		// no other directory can get the group below that epoch, so dropping it would leave the sole owner held for the operator. One that
		// only a minority recorded is dropped; while too few answer to tell, it is kept and not asked for.
		yes, no := m.recordedForSelf(ctx, group, members, c.raised)
		switch {
		case no > len(members)-majority(members):
			drop(unused)
			return
		case yes < majority(members):
			m.setClaimWhy(group, fmt.Sprintf("a claim waits: too few servers answer to tell whether a majority recorded epoch %d for this server", c.raised))
			return
		}
	}
	top, live, err := m.probe(ctx, group, members, c.Forced)
	if err != nil {
		m.setClaimWhy(group, "a claim waits: "+err.Error())
		return
	}
	if top.Epoch > max(c.At, c.raised) || c.raised > 0 && top.Epoch == c.raised && top.Owner != m.c.Self {
		drop(fmt.Sprintf("the claim is void: %s has asked for epoch %d of this group since, and a server recorded it", top.Owner, top.Epoch))
		return
	}
	// Looked at in every round: the owner may come back after the claim was first asked, and the record may by then name this server,
	// from the grantors that took the claim.
	holder := ""
	for s := range live {
		if s != m.c.Self && (holder == "" || s < holder) {
			holder = s
		}
	}
	if expired && holder != "" {
		// Not even the operator's second confirmation lasts past the life of the claim.
		m.setClaimWhy(group, fmt.Sprintf("a claim waits: %s holds a lease of this group", holder))
		return
	}
	if !c.Overrule && holder != "" {
		// A lease of the owner that was running when the claim was made has ended a lease time and its margin later.
		since := c.Made
		if m.started.After(since) {
			since = m.started
		}
		if now.Sub(since) > m.c.Duration+m.c.Margin+2*time.Second {
			drop(fmt.Sprintf("the claim is void: %s renewed its lease after it was made; it is the primary of this group", holder))
		} else {
			m.setClaimWhy(group, fmt.Sprintf("a claim waits: %s still holds a lease of this group", holder))
		}
		return
	}
	next := c.raised
	if next == 0 {
		next = max(c.At, top.Epoch, req.Epoch) + 1
	}
	c.raised = next
	// The epoch is in the marker before anybody is asked, so that a repeated round asks for the same one. It is not in the role file: a
	// claim that is refused or expires leaves the directory as old as it was.
	if err := writeClaim(m.c.Dir, group, c); err != nil {
		m.c.Log.Error("writing the claim of a new epoch", "group", group, "error", err)
		return
	}
	m.setClaimWhy(group, "")
	req.Epoch, req.Claim = next, true
}

func (m *Manager) setClaimWhy(group int32, why string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if why == "" {
		delete(m.claimWhy, group)
		return
	}
	if m.claimWhy == nil {
		m.claimWhy = map[int32]string{}
	}
	m.claimWhy[group] = why
}

func (m *Manager) now() time.Time {
	if m.c.Now != nil {
		return m.c.Now()
	}
	return time.Now()
}

func readClaim(dir string, group int32) (c Claim, ok bool) {
	b, err := os.ReadFile(MarkerPath(dir, ClaimMarker, group))
	if err != nil {
		return Claim{}, false
	}
	var made int64
	if _, err := fmt.Sscan(string(b), &c.At, &c.raised, &c.Forced, &c.Overrule, &made); err != nil {
		return Claim{}, false
	}
	c.Made = time.Unix(made, 0)
	return c, true
}

func writeClaim(dir string, group int32, c Claim) error {
	return writeMarker(dir, ClaimMarker, group, fmt.Sprintf("%d %d %t %t %d", c.At, c.raised, c.Forced, c.Overrule, c.Made.Unix()))
}

// wonData runs after a round that granted the lease for the data directory.
func (m *Manager) wonData(ctx context.Context, group int32, req Request) {
	if req.Claim {
		// A majority records the epoch: now the directory gets it, before anything may start (the start guard compares the two). A crash
		// or an error before this leaves the marker, and the next round asks for the same epoch again.
		if err := m.c.SetEpoch(group, req.Epoch); err != nil {
			m.c.Log.Error("writing the new epoch", "group", group, "error", err)
			return
		}
		removeMarker(m.c.Dir, ClaimMarker, group)
		return
	}
	// The activation of the rule: a running primary that holds its lease takes epoch 1, so that every directory left over from before
	// (epoch 0) is refused. Never during a hand-over or a failover.
	if req.Epoch == 0 && m.c.Epoch != nil && m.c.Activate != nil && m.c.Activate(group) && m.adoptionOf(group) == nil && !m.Relinquished(group) {
		// Above everything any member has recorded: an epoch of an earlier activation (a cluster that was rolled back to 0.5.x and upgraded
		// again) does not count against the running primary.
		top, _, err := m.probe(ctx, group, m.memberList(), false)
		if err == nil {
			err = ClaimEpoch(m.c.Dir, group, Claim{At: top.Epoch, Made: m.now()})
		}
		if err != nil {
			m.c.Log.Warn("switching the epoch rule on", "group", group, "error", err)
		}
	}
}

// refused runs after a round that reached no majority. A higher epoch means that another server was made the primary: what runs here is
// stopped at once, enforced or not.
func (m *Manager) refused(ctx context.Context, group int32, req Request, higher Reply, blank, rolled int) {
	switch {
	case req.NoData:
		return
	case higher.Epoch > req.Epoch:
		// Stop asking for a while: the grants this server still collects would keep the new primary from being granted.
		m.mu.Lock()
		m.state(group).quietUntil = m.c.Clock.Mono() + 2*(m.c.Duration+m.c.Margin)
		m.mu.Unlock()
		m.setHeld(group, fmt.Sprintf("epoch %d of this group is recorded for %s (this directory has %d): %s asked for it, and may have been made the primary. This primary runs again only if a majority of the servers grants it, for example when a missing server is back. If %s is not the primary and the data here is current, run kingresd -take-epoch here", higher.Epoch, higher.Owner, req.Epoch, higher.Owner, higher.Owner))
	case rolled > 0 && req.Epoch == 0:
		m.setHeld(group, "the cluster ran a version without epochs, and another server held the lease of this group last: start that server, or run kingresd -take-epoch here only if its data is current")
		return
	case rolled > 0 && req.Epoch > 0 && m.c.ForgetEpoch != nil && m.epochsAreVoidHere(ctx, group):
		m.c.Log.Warn("a majority held the lease of this group last on this server, in a version without epochs: the epoch of the directory from before is void", "group", group, "epoch", req.Epoch)
		if err := m.c.ForgetEpoch(group); err != nil {
			m.c.Log.Error("taking the epoch out of the role file", "group", group, "error", err)
		}
		return
	case rolled > 0 && req.Epoch > 0:
		m.setHeld(group, fmt.Sprintf("the cluster ran a version without epochs after epoch %d of this directory was taken: it may be an old primary. Run kingresd -take-epoch here only if its data is current", req.Epoch))
		return
	case blank > 0:
		m.setHeld(group, fmt.Sprintf("%d servers have no record of this group and wait to hear its holder", blank))
		return
	default:
		return
	}
	if !slices.ContainsFunc(m.instancesOf(group), func(inst Instance) bool {
		up, err := inst.Running(ctx)
		return err != nil || up
	}) {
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
	members := m.memberList()
	if len(members) == 0 {
		return 0, errors.New("lease: the members of the cluster are not known")
	}
	top, _, err := m.probe(ctx, group, members, false)
	if err != nil {
		return 0, err
	}
	if top.Epoch == 0 && (m.c.Activate == nil || !m.c.Activate(group)) {
		return 0, nil // the rule is not on (a member still runs 0.5.x): the promotion goes as before
	}
	req := Request{Group: group, DurationMs: m.c.Duration.Milliseconds(), Epoch: top.Epoch + 1, Claim: true}
	ctx, cancel := context.WithTimeout(ctx, m.c.Duration-m.c.Margin)
	defer cancel()
	results := make(chan bool, len(members))
	for _, s := range members {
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
	for range members {
		if <-results {
			n++
		}
	}
	if n < majority(members) {
		return 0, fmt.Errorf("lease: only %d of %d servers recorded epoch %d of shard group %d", n, len(members), req.Epoch, group)
	}
	return req.Epoch, nil
}

// ClaimEpoch writes the claim marker of a group (ClaimMarker). The operator's command uses it, with kingresd stopped, when a lost server
// must be given up; a proven rollback uses it to give the group back to its old primary. c.At is the highest epoch of the group that existed
// when the decision was made (the command and the leader read it from a majority).
func ClaimEpoch(dir string, group int32, c Claim) error {
	c.raised = 0
	return writeClaim(dir, group, c)
}

// Highest is the highest epoch of the group that a majority records, for a claim.
func (m *Manager) Highest(ctx context.Context, group int32, force bool) (int64, error) {
	members := m.memberList()
	r, _, err := m.probe(ctx, group, members, force)
	return r.Epoch, err
}

// Top is the highest epoch of the group and its owner as a majority of the members records it. Whoever asks the servers what they did with the group
// reads it before the first question: Retake claims that epoch and no later one.
func (m *Manager) Top(ctx context.Context, group int32) (EpochRecord, error) {
	r, _, err := m.probe(ctx, group, m.memberList(), false)
	return r, err
}

// Retake gives the group back to this server after a failover that did not promote: when the highest epoch belongs to one of unpromoted,
// which the leader has proved to be a standby still, a claim above it is written. without are the servers that say they keep no instance of
// the group. proven is what Top answered before those servers were asked: an epoch that was taken since is not covered by their answers, and a
// request that names none proves nothing about any epoch above this directory's. It returns nil when nothing newer than this directory's epoch needs taking back or a claim for it exists already; a refusal is an
// error, and the caller keeps its hold and asks again. The refusal is named by Held.
func (m *Manager) Retake(ctx context.Context, group int32, proven EpochRecord, unpromoted, without []string) error {
	if m.c.Epoch == nil {
		return nil
	}
	top, _, err := m.probe(ctx, group, m.memberList(), false)
	if err != nil {
		return err
	}
	own := m.c.Epoch(group)
	if c, have := readClaim(m.c.Dir, group); top.Epoch <= own || top.Owner == "" || top.Owner == m.c.Self || have && c.At >= top.Epoch {
		m.setRetakeWhy(group, "")
		return nil
	}
	const wayOut = "; bring it back, or, only if it is lost for good, run kingresd -take-epoch on this server"
	if top.Epoch != proven.Epoch || top.Owner != proven.Owner {
		return m.notTakenBack(group, "lease: epoch %d of shard group %d, recorded for %s, is not the one the servers were asked about (epoch %d): it was taken since, or the request names none; it is asked for again", top.Epoch, group, top.Owner, proven.Epoch)
	}
	if !slices.Contains(unpromoted, top.Owner) {
		return m.notTakenBack(group, "lease: epoch %d of shard group %d is recorded for %s, which did not show its standby in recovery%s", top.Epoch, group, top.Owner, wayOut)
	}
	if top.Epoch != own+1 || !m.majorityRecords(ctx, group, m.memberList(), top) {
		// Another server than this owner may have promoted and be silent now.
		for _, s := range m.memberList() {
			if s != m.c.Self && !slices.Contains(unpromoted, s) && !slices.Contains(without, s) {
				return m.notTakenBack(group, "lease: %s did not show that it promoted nothing in shard group %d, and another server than %s may have%s", s, group, top.Owner, wayOut)
			}
		}
	}
	m.setRetakeWhy(group, "")
	return ClaimEpoch(m.c.Dir, group, Claim{At: top.Epoch, Made: m.now()})
}

// notTakenBack remembers why a primary is not taken back, so that Held names it, and returns it as an error.
func (m *Manager) notTakenBack(group int32, format string, args ...any) error {
	err := fmt.Errorf(format, args...)
	m.setRetakeWhy(group, err.Error())
	return err
}

// setRetakeWhy keeps or, with "", forgets why the primary of a group is not taken back.
func (m *Manager) setRetakeWhy(group int32, why string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if why == "" {
		delete(m.retakeWhy, group)
		return
	}
	if m.retakeWhy == nil {
		m.retakeWhy = map[int32]string{}
	}
	m.retakeWhy[group] = why
}

// majorityRecords says that a majority of the members records this owner at this epoch: then no other server can have had a majority for the
// same epoch, and only its owner can have promoted with it.
func (m *Manager) majorityRecords(ctx context.Context, group int32, members []string, rec EpochRecord) bool {
	n := 0
	for _, a := range m.ask(ctx, members, Request{Group: group, DurationMs: m.c.Duration.Milliseconds(), DryRun: true, NoData: true}) {
		if a.err == nil && a.r.Epoch == rec.Epoch && a.r.Owner == rec.Owner {
			n++
		}
	}
	return n >= majority(members)
}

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

// Held lists the primaries that wait because of the epochs: those that the rounds refuse, and those whose hand-over is not undone because
// their group could not be taken back (their marker stays, and the rounds do not run for them).
func (m *Manager) Held() []HeldPrimary {
	m.mu.Lock()
	why := maps.Clone(m.heldWhy)
	if why == nil {
		why = map[int32]string{}
	}
	maps.Copy(why, m.claimWhy)
	retake := maps.Clone(m.retakeWhy)
	relinquished := maps.Clone(m.relinq)
	m.mu.Unlock()
	for g, w := range retake {
		switch {
		case relinquished[g]:
			why[g] = w
		case why[g] != "":
			why[g] += ". Not taken back on its own: " + w
		}
	}
	var out []HeldPrimary
	for _, g := range slices.Sorted(maps.Keys(why)) {
		if why[g] != "" && (relinquished[g] && retake[g] != "" || !relinquished[g] && Waiting(m.c.Dir, g)) {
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
func (m *Manager) Members() []string { return m.memberList() }

// memberList is the cached list; a cache that names one server or none gives way to a longer list that a change of the members told the
// grantor of (a cache written before the second server joined).
func (m *Manager) memberList() []string {
	t, _ := m.topologyNow()
	if len(t.Members) <= 1 && m.c.Grantor != nil {
		if told := m.c.Grantor.Told(); len(told) > 1 {
			return told
		}
	}
	return t.Members
}

func writeMarker(dir, base string, group int32, text string) error {
	return pki.WriteFile(MarkerPath(dir, base, group), []byte(text+"\n"), 0o600)
}

// LearnRequest is the body of POST /lease/learn: what the manager leader gives every server of the new set before the members change.
type LearnRequest struct {
	Records []GroupRecord `json:"records"`
	Members []string      `json:"members"`
}

// Forget removes what this grantor recorded of the cluster it was a member of: the server was reset, and another cluster's epochs would
// be higher than those of the new one.
func (g *Grantor) Forget() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.epochs, g.told, g.blank = map[int32]EpochRecord{}, nil, true
	// The marker stays: it says that this directory is not one of an upgraded 0.5.x server, so the grantor abstains until it is told again.
	return g.persistLocked()
}

// ClaimRestored claims a group for the directory that a restore made again: the restore is the operator's decision that this directory is the
// primary. Nothing is claimed while no epoch of the group exists. A claim that cannot be made leaves the primary held, and it is named.
func (m *Manager) ClaimRestored(ctx context.Context, group int32) {
	m.mu.Lock()
	if m.restored == nil {
		m.restored = map[int32]time.Time{}
	}
	if _, ok := m.restored[group]; !ok {
		m.restored[group] = m.now()
	}
	m.mu.Unlock()
	top, err := m.Highest(ctx, group, false)
	if err == nil && top > 0 {
		err = ClaimEpoch(m.c.Dir, group, Claim{At: top, Made: m.now()})
	}
	if err != nil {
		m.c.Log.Warn("the epoch of a restored primary could not be claimed: tried again, and if it stays so run kingresd -take-epoch", "group", group, "error", err)
		return
	}
	m.mu.Lock()
	delete(m.restored, group)
	m.mu.Unlock()
}

// RetryRestored claims again what a restore could not claim, for as long as a claim lives.
func (m *Manager) RetryRestored(ctx context.Context) {
	m.mu.Lock()
	var again []int32
	for g, since := range m.restored {
		if m.now().Sub(since) > ClaimLife {
			delete(m.restored, g)
			continue
		}
		again = append(again, g)
	}
	m.mu.Unlock()
	for _, g := range again {
		m.ClaimRestored(ctx, g)
	}
}

// RetakeUnused gives the group back to the primary directory of this server after a failover that did not promote (POST /failover/retake).
// expected is the epoch the caller saw: anything else does nothing. unused is asked whether the owner of that epoch, and every other server
// (or, with onlyOwner, every other one that answers: the epoch is the next after this directory's and a majority records its owner, so nobody
// else can have promoted), never
// promoted; its error leaves this server held. The records are read again after it, and a claim that was made already is not
// made again. The claim itself is void if anything newer than expected exists when a round asks for it, and the start needs a majority.
func (m *Manager) RetakeUnused(ctx context.Context, group int32, expected int64, unused func(ctx context.Context, owner string, onlyOwner bool) error) (bool, error) {
	if m.c.Epoch == nil || expected <= 0 {
		return false, nil
	}
	look := func() (EpochRecord, bool, error) {
		top, _, err := m.probe(ctx, group, m.memberList(), false)
		if err != nil {
			return top, false, err
		}
		return top, top.Epoch == expected && top.Owner != "" && top.Owner != m.c.Self && top.Epoch > m.c.Epoch(group), nil
	}
	top, ok, err := look()
	if err != nil || !ok {
		return false, err
	}
	// A mark of a hand-over keeps the rounds from asking for the group, so a claim alone would wait for ever: the retake ends it, after its own proof.
	mark, marked := m.readMark(group)
	claim, have := readClaim(m.c.Dir, group)
	claimed := have && claim.At >= expected
	if claimed && !marked {
		return false, nil
	}
	if marked && m.handingOver(group) {
		return false, nil
	}
	onlyOwner := expected == m.c.Epoch(group)+1 && m.majorityRecords(ctx, group, m.memberList(), top)
	if marked {
		// Ending a hand-over takes the full proof: every server answers, and a majority records the owner.
		if !m.majorityRecords(ctx, group, m.memberList(), top) {
			return false, m.notTakenBack(group, "lease: epoch %d of shard group %d is not recorded for %s by a majority; the hand-over is not ended", top.Epoch, group, top.Owner)
		}
		onlyOwner = false
	}
	if err := unused(ctx, top.Owner, onlyOwner); err != nil {
		m.setRetakeWhy(group, err.Error())
		return false, err
	}
	if _, ok, err = look(); err != nil || !ok {
		return false, err
	}
	m.setRetakeWhy(group, "")
	if !claimed {
		// The claim is on disk before anything of the hand-over goes: a kingresd that ends here is held and asked again.
		if err := ClaimEpoch(m.c.Dir, group, Claim{At: expected, Made: m.now()}); err != nil {
			return false, err
		}
	}
	m.step("retake:claimed")
	if marked {
		return m.endHandOver(ctx, group, mark)
	}
	return true, nil
}
