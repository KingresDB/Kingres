// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// Member is one instance of a group as the answering server reports it.
type Member struct {
	InstanceID int
	Node       int // index of the node (server) the instance runs on
	Port       int // the PostgreSQL port of the instance
	Running    bool
	// Streaming is true for a standby that streams with sync_state sync or quorum.
	Streaming bool
}

// GroupView is one group as one node reports it.
type GroupView struct {
	ID       int
	IsMap    bool
	Primary  *Member
	Standbys []Member
	// LeaseHeld is true when the answering node says that it holds the lease of
	// the group (state held).
	LeaseHeld bool
	// Answered is the node that gave this view.
	Answered int
	Term     int64
	// SyncNames is synchronous_standby_names when the feed can read it.
	SyncNames string
}

// Snapshot is one reading of the cluster by the monitor.
type Snapshot struct {
	// Groups is the merged view: for each group the view of the node that
	// runs its primary when it answered, else any view.
	Groups []GroupView
	// Claims lists, per group id, the nodes that claim to hold the primary
	// with a valid lease (more than one is a split brain).
	Claims map[int][]int
	// Reachable is the number of nodes that answered, Total the number of nodes.
	Reachable, Total int
	Durability       string
	// CriticalAlert is true when a critical alert is open.
	CriticalAlert bool
	// Leader is the node that leads the control plane, -1 when unknown.
	Leader int
}

// AuditItem is one audit event.
type AuditItem struct {
	ID       int64
	Action   string
	At       time.Time
	Resource string // the shard group id when the event is about one, else empty
}

// Feed is what the monitor reads from the cluster; the real one is on the
// REST API and the entry points of the nodes, a fake serves the tests.
type Feed interface {
	Snapshot(ctx context.Context) (Snapshot, error)
	Audit(ctx context.Context) ([]AuditItem, error)
	// MovePhase is the phase of the newest row of kingres.bucket_move, "" when none.
	MovePhase(ctx context.Context) (string, error)
}

// EnvConfig configures the monitor.
type EnvConfig struct {
	// Start is the instant NowMs counts from.
	Start time.Time
	// PollMs is the monitor interval (at most 500).
	PollMs int64
	// ExpectStandbys is the number of streaming synchronous standbys a group
	// must have to count as stable (0 for a cluster formed without standbys).
	ExpectStandbys int
	// TriggerWait is how long WaitTrigger waits for a phase before it gives up
	// and fires anyway (counted in TriggerMisses).
	TriggerWait time.Duration
	// Report, when set, is told why the cluster is not stable, at most every 30 seconds while it stays so (the run log then
	// says what a long wait for a stable cluster was waiting for).
	Report func(why string)
}

// Env implements chaos.Env on a Feed.
type Env struct {
	cfg  EnvConfig
	feed Feed

	mu                 sync.Mutex
	last               chaos.Observation
	snap               Snapshot
	have               bool
	topo               []chaos.Record
	lastTop            int64
	signals            []stamped
	seen               map[int64]bool
	down               map[string]int64 // instance key -> since, to see a restart
	misses             int
	unstable, reported int64 // since when the cluster has not been stable (ms, -1 when it is), and when this was last reported
	errs               []string
}

type stamped struct {
	at    int64
	sig   chaos.Signal
	group string // "" for every group
}

// NewEnv makes the Env; Run starts its monitor.
func NewEnv(feed Feed, cfg EnvConfig) *Env {
	if cfg.PollMs <= 0 || cfg.PollMs > 500 {
		cfg.PollMs = 500
	}
	if cfg.TriggerWait <= 0 {
		cfg.TriggerWait = 60 * time.Second
	}
	if cfg.Start.IsZero() {
		cfg.Start = time.Now()
	}
	return &Env{cfg: cfg, feed: feed, seen: map[int64]bool{}, down: map[string]int64{}, unstable: -1}
}

func (e *Env) NowMs() int64 { return time.Since(e.cfg.Start).Milliseconds() }

func (e *Env) SleepUntil(ctx context.Context, atMs int64) error {
	if d := time.Duration(atMs-e.NowMs()) * time.Millisecond; d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
	return ctx.Err()
}

// Run polls the cluster until the context ends.
func (e *Env) Run(ctx context.Context) {
	e.Poll(ctx)
	t := time.NewTicker(time.Duration(e.cfg.PollMs) * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.Poll(ctx)
		}
	}
}

// Poll reads the cluster once (Run calls it; a test calls it directly).
func (e *Env) Poll(ctx context.Context) {
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	snap, err := e.feed.Snapshot(pctx)
	now := e.NowMs()
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil {
		// an unreadable cluster is not stable and has no majority
		e.last = chaos.Observation{AtMs: now}
		e.have = true
		e.noteStable(now, false, "the topology could not be read: "+err.Error())
		if len(e.errs) < 20 {
			e.errs = append(e.errs, fmt.Sprintf("%dms: %v", now, err))
		}
		return
	}
	e.snap, e.have = snap, true
	var why string
	e.last, why = e.observe(now, snap)
	e.noteStable(now, e.last.Stable, why)
	e.noteRestarts(now, snap)
	if now-e.lastTop >= 1000 || len(e.topo) == 0 {
		e.lastTop = now
		e.topo = append(e.topo, chaos.MakeObs(chaos.ObsTopology, now, e.topology(snap)))
	}
	if items, err := e.feed.Audit(pctx); err == nil {
		for _, it := range items {
			if e.seen[it.ID] {
				continue
			}
			e.seen[it.ID] = true
			if sig, ok := auditSignal(it.Action); ok {
				at := it.At.Sub(e.cfg.Start).Milliseconds()
				e.signals = append(e.signals, stamped{at: at, sig: sig, group: it.Resource})
			}
		}
	}
}

func auditSignal(action string) (chaos.Signal, bool) {
	switch action {
	case "autoFailover", "failoverGroupStarted", "failoverGroupPromoted":
		return chaos.SigAutoFailoverTask, true
	case "failoverServer", "switchoverServer":
		return chaos.SigManualTask, true
	case "leaseLost", "leaseFenced":
		return chaos.SigLeaseLost, true
	}
	return "", false
}

// groupsOrdered returns the groups by id: chaos group g is the g-th. The map group (id 0) is a group like the others: it also
// holds data (design shard-mvp, phase 1), and a cluster of n servers has n groups.
func groupsOrdered(s Snapshot) []GroupView {
	out := append([]GroupView(nil), s.Groups...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (e *Env) observe(now int64, s Snapshot) (chaos.Observation, string) {
	o := chaos.Observation{AtMs: now, MajorityReachable: s.Total > 0 && 2*s.Reachable > s.Total, Durability: s.Durability}
	stable := s.Reachable == s.Total && !s.CriticalAlert && len(s.Groups) > 0
	var why []string
	if s.Reachable != s.Total {
		why = append(why, fmt.Sprintf("%d of %d nodes answered", s.Reachable, s.Total))
	}
	if s.CriticalAlert {
		why = append(why, "a critical alert is open")
	}
	for i, g := range groupsOrdered(s) {
		go1 := chaos.GroupObs{Group: i, SyncNames: g.SyncNames}
		if g.Primary != nil && g.Primary.Running {
			go1.Primary = TargetName(g.Primary.Node)
		}
		for _, sb := range g.Standbys {
			if sb.Streaming {
				go1.StreamingSync++
			}
		}
		if go1.Primary == "" || len(s.Claims[g.ID]) != 1 || go1.StreamingSync < e.cfg.ExpectStandbys {
			stable = false
			why = append(why, fmt.Sprintf("group %d (id %d): primary %q, %d claim(s), %d streaming standby(s)", i, g.ID, go1.Primary, len(s.Claims[g.ID]), go1.StreamingSync))
		}
		o.Groups = append(o.Groups, go1)
	}
	o.Stable = stable
	return o, strings.Join(why, "; ")
}

// noteStable tells Report why the cluster has not been stable for 30 seconds, and again every 30 seconds.
func (e *Env) noteStable(now int64, stable bool, why string) {
	if stable {
		e.unstable = -1
		return
	}
	if e.unstable < 0 {
		e.unstable, e.reported = now, now
		return
	}
	if e.cfg.Report != nil && now-e.reported >= 30000 {
		e.reported = now
		e.cfg.Report(fmt.Sprintf("not stable for %d s: %s", (now-e.unstable)/1000, why))
	}
}

// noteRestarts records a signal when an instance that was seen down is
// running again (a supervised restart).
func (e *Env) noteRestarts(now int64, s Snapshot) {
	for _, g := range s.Groups {
		ms := append([]Member(nil), g.Standbys...)
		if g.Primary != nil {
			ms = append(ms, *g.Primary)
		}
		for _, m := range ms {
			k := fmt.Sprintf("%d/%d", g.ID, m.InstanceID)
			since, was := e.down[k]
			switch {
			case !m.Running && !was:
				e.down[k] = now
			case m.Running && was:
				delete(e.down, k)
				e.signals = append(e.signals, stamped{at: now, sig: chaos.SigInstanceRestart, group: fmt.Sprint(g.ID)})
				_ = since
			}
		}
	}
}

// topology builds the claims of primaries at this instant (C1 reads them).
func (e *Env) topology(s Snapshot) chaos.TopologyObs {
	var t chaos.TopologyObs
	for _, g := range s.Groups {
		var grp struct {
			Group  int   `json:"group"`
			Term   int64 `json:"term"`
			Claims []struct {
				Server     string `json:"server"`
				LeaseValid bool   `json:"lease_valid"`
			} `json:"claims"`
		}
		grp.Group, grp.Term = g.ID, g.Term
		for _, n := range s.Claims[g.ID] {
			grp.Claims = append(grp.Claims, struct {
				Server     string `json:"server"`
				LeaseValid bool   `json:"lease_valid"`
			}{TargetName(n), true})
		}
		t.Groups = append(t.Groups, grp)
	}
	return t
}

func (e *Env) Observe() chaos.Observation {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.last
}

// Topology returns the topology observations of the run.
func (e *Env) Topology() []chaos.Record {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]chaos.Record(nil), e.topo...)
}

// Errors returns the first read errors of the monitor, for the report.
func (e *Env) Errors() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.errs...)
}

// TriggerMisses counts the triggered events that fired after the wait because
// the phase was never seen.
func (e *Env) TriggerMisses() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.misses
}

// Resolve turns a selector into the target of the event, from the newest
// snapshot.
func (e *Env) Resolve(sel chaos.Selector, group int) (chaos.Target, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.have {
		return chaos.Target{}, fmt.Errorf("the topology was not read yet")
	}
	gs := groupsOrdered(e.snap)
	var g *GroupView
	if group >= 0 && group < len(gs) {
		g = &gs[group]
	}
	switch sel {
	case chaos.SelPrimaryOfGroup, chaos.SelServerOfGroupPrimary, chaos.SelLink:
		if g == nil || g.Primary == nil || !g.Primary.Running {
			return chaos.Target{}, fmt.Errorf("group %d has no running primary", group)
		}
		t := chaos.Target{Name: TargetName(g.Primary.Node)}
		if sel == chaos.SelPrimaryOfGroup {
			t.Info = TargetInfo(g.Primary.InstanceID)
		}
		return t, nil
	case chaos.SelSyncStandbyOfGroup:
		if g != nil {
			for _, s := range g.Standbys {
				if s.Streaming && s.Running {
					return chaos.Target{Name: TargetName(s.Node), Info: TargetInfo(s.InstanceID)}, nil
				}
			}
		}
		return chaos.Target{}, fmt.Errorf("group %d has no streaming synchronous standby", group)
	case chaos.SelMapGroupPrimary:
		for _, x := range e.snap.Groups {
			if x.IsMap && x.Primary != nil && x.Primary.Running {
				return chaos.Target{Name: TargetName(x.Primary.Node), Info: TargetInfo(x.Primary.InstanceID)}, nil
			}
		}
		return chaos.Target{}, fmt.Errorf("the map group has no running primary")
	case chaos.SelManagerLeader:
		if e.snap.Leader < 0 {
			return chaos.Target{}, fmt.Errorf("the control-plane leader is not known")
		}
		return chaos.Target{Name: TargetName(e.snap.Leader)}, nil
	}
	return chaos.Target{}, fmt.Errorf("selector %q is not resolved on this rig", sel)
}

// Signals returns what the monitor saw for one group in the window. A signal
// that names another group is not the evidence of this event (12.3 rule 1);
// one that names none counts for every group.
func (e *Env) Signals(sinceMs, untilMs int64, group int) []chaos.Signal {
	e.mu.Lock()
	defer e.mu.Unlock()
	gs := groupsOrdered(e.snap)
	id := ""
	if group >= 0 && group < len(gs) {
		id = fmt.Sprint(gs[group].ID)
	}
	var out []chaos.Signal
	for _, s := range e.signals {
		if s.at < sinceMs || s.at > untilMs {
			continue
		}
		if s.group != "" && id != "" && s.group != id {
			continue
		}
		out = append(out, s.sig)
	}
	return out
}

// WaitTrigger waits for the phase of a bucket move. When the phase is not seen
// within TriggerWait it fires anyway and counts a miss: a run must end, and a
// move that never starts is "not covered", listed by the campaign.
func (e *Env) WaitTrigger(ctx context.Context, tr chaos.Trigger) (int64, error) {
	if tr.Kind != "bucket_move_phase" {
		return 0, fmt.Errorf("trigger kind %q is not supported on this rig", tr.Kind)
	}
	deadline := time.Now().Add(e.cfg.TriggerWait)
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		if ph, err := e.feed.MovePhase(ctx); err == nil && ph == tr.Value {
			return e.NowMs(), nil
		}
		if time.Now().After(deadline) {
			e.mu.Lock()
			e.misses++
			e.mu.Unlock()
			return e.NowMs(), nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-t.C:
		}
	}
}

var _ chaos.Env = (*Env)(nil)

// Snapshot returns the newest reading of the cluster (the zero Snapshot before the first).
func (e *Env) Snapshot() Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snap
}
