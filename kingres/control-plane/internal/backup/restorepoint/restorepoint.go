// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package restorepoint takes the coordinated restore point of the cluster (design 11.2, K18) and keeps the gate that caps the pause of distributed commits (11.2a): the
// call of kingres.create_restore_point on the map group primary, the checks before it (no bucket move in its switch, every primary answers), the record of the point in the
// system database and in the repository, and the wait until the WAL that holds the point is archived. What reads and writes the cluster is behind small interfaces, so that the
// rules are tested without a sharded cluster; the SQL of the real session is tested against the shape of the extension.
package restorepoint

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
)

// Node is what the extension returns for one primary, with the timeline of its WAL.
type Node struct {
	NodeID     int    `json:"nodeId"`
	GroupID    int    `json:"groupId"`
	RestoreLSN string `json:"restoreLsn"`
	Timeline   int    `json:"timeline"`
	// WALArrived says that the segment that holds RestoreLSN is in the repository.
	WALArrived bool `json:"walArrived"`
}

// Move is a bucket move that was not over when the point was taken.
type Move struct {
	ID    int64  `json:"id"`
	Phase string `json:"phase"`
}

// Facts are what is read from one node after the point was created.
type Facts struct {
	Timeline int
	Prepared int
}

// Session is what a restore point asks of the map group primary. Every call is a session of a safe search path (K29) of the service role.
type Session interface {
	// MapVersion reads kingres.map_version.
	MapVersion(ctx context.Context) (int64, error)
	// Moves lists the bucket moves that are not finished.
	Moves(ctx context.Context) ([]Move, error)
	// Create calls kingres.create_restore_point(name) with a statement timeout of budget and a short lock timeout, and returns a row for every primary.
	Create(ctx context.Context, name string, budget time.Duration) ([]Node, error)
	// Facts reads the timeline and the count of prepared transactions of a node.
	Facts(ctx context.Context, nodeID int) (Facts, error)
	// SwitchWAL forces a segment switch on the primary of a node, so that the segment that holds the point is closed and archived.
	SwitchWAL(ctx context.Context, nodeID int) error
}

// Archive is the repository side of a restore point.
type Archive interface {
	// Archived reports whether the segment that holds lsn on timeline of the lineage of the group is in the repository.
	Archived(ctx context.Context, group, timeline int, lsn string) (bool, error)
}

// Recorder keeps a point in the system database and in the repository (a catalogue object).
type Recorder interface {
	Record(ctx context.Context, p Point) error
}

// Point is a restore point as it is recorded.
type Point struct {
	Name       string      `json:"name"`
	TakenAt    time.Time   `json:"takenAt"`
	Trigger    string      `json:"trigger"`
	ScheduleID int64       `json:"scheduleId,omitempty"`
	MapVersion int64       `json:"mapVersion"`
	Nodes      []Node      `json:"nodes"`
	Moves      []Move      `json:"moves"`
	Prepared   map[int]int `json:"prepared"`
	State      string      `json:"state"` // taken or failed
	Detail     string      `json:"detail,omitempty"`
	// Waited is the time the point waited for the barrier gate (not recorded).
	Waited time.Duration `json:"-"`
}

// The reasons a point is not taken; the HTTP layer and the schedule read them by their code.
var (
	// ErrMovesSwitching is 409 moves_switching: a bucket move stayed in its switch for the whole wait.
	ErrMovesSwitching = errors.New("a bucket move is in its switch")
	// ErrIncomplete is a point that did not come back from every primary: it is never recorded as usable.
	ErrIncomplete = errors.New("a primary did not answer")
	// ErrNotArchived is a point whose WAL did not arrive in the repository in time.
	ErrNotArchived = errors.New("the WAL that holds the point did not arrive in the repository")
)

// Settings are the numbers of restorePoints.* of the settings document.
type Settings struct {
	WaitForMoves  time.Duration
	Barrier       time.Duration
	ArchiveWait   time.Duration
	PollEvery     time.Duration
	ArchivePollMs int
}

// Taker takes restore points.
type Taker struct {
	Session  Session
	Archive  Archive
	Recorder Recorder
	Gate     Gate
	// Groups lists the groups whose primaries must answer; the point is usable only when all of them returned a row.
	Groups func(ctx context.Context) ([]int, error)
	// ClusterID makes the names of two clusters different.
	ClusterID string
	Now       func() time.Time
	// Sleep waits d or until ctx ends; nil uses a timer.
	Sleep func(ctx context.Context, d time.Duration) error
}

func (t *Taker) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Taker) sleep(ctx context.Context, d time.Duration) error {
	if t.Sleep != nil {
		return t.Sleep(ctx, d)
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-tm.C:
		return nil
	}
}

// Name is the name of a point: kingres-rp-<cluster>-<UTC time>-<n> (design 11.2 step 4), at most 63 bytes.
func Name(clusterID string, at time.Time, n int) string {
	id := clusterID
	if len(id) > 12 {
		id = id[:12]
	}
	return fmt.Sprintf("kingres-rp-%s-%s-%d", id, at.UTC().Format("20060102T150405Z"), n)
}

// Take takes one restore point. trigger is "manual", "schedule", "beforeRun" or "afterRun"; n distinguishes two points of one second. The result is the recorded point,
// also when the point failed (state failed, with the reason), unless the failure came before anything was created.
func (t *Taker) Take(ctx context.Context, trigger string, scheduleID int64, n int, s Settings) (Point, error) {
	p := Point{Trigger: trigger, ScheduleID: scheduleID, Prepared: map[int]int{}, Moves: []Move{}}
	// 1. preconditions: no bucket move in its switch (a bounded wait, never a hold)
	if err := t.waitForMoves(ctx, s); err != nil {
		return p, err
	}
	want, err := t.Groups(ctx)
	if err != nil {
		return p, fmt.Errorf("reading the groups of the cluster: %w", err)
	}
	if p.MapVersion, err = t.Session.MapVersion(ctx); err != nil {
		return p, fmt.Errorf("reading the map version: %w", err)
	}
	// 2. the gate, then the call with the budget
	release, waited, err := t.enter(ctx, s)
	p.Waited = waited
	if err != nil {
		return p, err
	}
	started := t.now()
	p.Name = Name(t.ClusterID, started, n)
	nodes, cerr := t.Session.Create(ctx, p.Name, s.Barrier)
	if rerr := release(context.WithoutCancel(ctx), t.now().Sub(started)); rerr != nil && cerr == nil {
		cerr = fmt.Errorf("recording the pause of the barrier: %w", rerr)
	}
	if cerr != nil {
		return p, fmt.Errorf("kingres.create_restore_point: %w", cerr)
	}
	p.TakenAt = t.now().UTC()
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].NodeID < nodes[j].NodeID })
	// 4. every primary must have answered: a partial answer is no point
	have := map[int]bool{}
	for _, nd := range nodes {
		have[nd.GroupID] = true
	}
	for _, g := range want {
		if !have[g] {
			p.State, p.Detail = "failed", fmt.Sprintf("the primary of group %d returned no restore point", g)
			return p, t.fail(ctx, p, fmt.Errorf("%w: group %d", ErrIncomplete, g))
		}
	}
	for i := range nodes {
		f, err := t.Session.Facts(ctx, nodes[i].NodeID)
		if err != nil {
			p.State, p.Detail = "failed", fmt.Sprintf("node %d could not be read after the point: %v", nodes[i].NodeID, err)
			return p, t.fail(ctx, p, err)
		}
		nodes[i].Timeline = f.Timeline
		p.Prepared[nodes[i].NodeID] = f.Prepared
	}
	p.Nodes = nodes
	if p.Moves, err = t.Session.Moves(ctx); err != nil {
		p.State, p.Detail = "failed", "the bucket moves could not be read: "+err.Error()
		return p, t.fail(ctx, p, err)
	}
	// the WAL that holds the point must be in the repository before the point is usable
	if err := t.awaitArchive(ctx, &p, s); err != nil {
		p.State, p.Detail = "failed", err.Error()
		return p, t.fail(ctx, p, err)
	}
	p.State = "taken"
	if err := t.Recorder.Record(ctx, p); err != nil {
		return p, fmt.Errorf("recording the restore point %s: %w", p.Name, err)
	}
	return p, nil
}

// enter takes the gate, waiting while another caller holds the barrier or the minute is used up (design 11.2a): it retries until WaitForMoves has passed and then gives up
// with the error of the gate, holding nothing.
func (t *Taker) enter(ctx context.Context, s Settings) (release func(context.Context, time.Duration) error, waited time.Duration, err error) {
	start := t.now()
	poll := s.PollEvery
	if poll <= 0 {
		poll = 2 * time.Second
	}
	for {
		release, err = t.Gate.Enter(ctx, "backup.restorepoint", s.Barrier)
		if err == nil {
			return release, t.now().Sub(start), nil
		}
		if !errors.Is(err, ErrGateBusy) && !errors.Is(err, ErrGateCapped) {
			return nil, t.now().Sub(start), err
		}
		if !t.now().Before(start.Add(s.WaitForMoves)) {
			return nil, t.now().Sub(start), err
		}
		if err := t.sleep(ctx, poll); err != nil {
			return nil, t.now().Sub(start), err
		}
	}
}

// fail records a point that was created but is not usable, and returns the reason.
func (t *Taker) fail(ctx context.Context, p Point, reason error) error {
	if err := t.Recorder.Record(context.WithoutCancel(ctx), p); err != nil {
		return fmt.Errorf("%w (and the record of the failed point failed: %v)", reason, err)
	}
	return reason
}

// waitForMoves waits up to WaitForMoves for every bucket move to leave its switch.
func (t *Taker) waitForMoves(ctx context.Context, s Settings) error {
	deadline := t.now().Add(s.WaitForMoves)
	for {
		moves, err := t.Session.Moves(ctx)
		if err != nil {
			return fmt.Errorf("reading the bucket moves: %w", err)
		}
		switching := 0
		for _, m := range moves {
			if m.Phase == "switching" {
				switching++
			}
		}
		if switching == 0 {
			return nil
		}
		if !t.now().Before(deadline) {
			return fmt.Errorf("%w: %d move(s) did not leave it within %s", ErrMovesSwitching, switching, s.WaitForMoves)
		}
		poll := s.PollEvery
		if poll <= 0 {
			poll = 2 * time.Second
		}
		if err := t.sleep(ctx, poll); err != nil {
			return err
		}
	}
}

// awaitArchive forces a segment switch on every primary and waits until the segment of each point is in the repository.
func (t *Taker) awaitArchive(ctx context.Context, p *Point, s Settings) error {
	for _, nd := range p.Nodes {
		if err := t.Session.SwitchWAL(ctx, nd.NodeID); err != nil {
			return fmt.Errorf("switching the WAL of node %d: %w", nd.NodeID, err)
		}
	}
	deadline := t.now().Add(s.ArchiveWait)
	for {
		all := true
		for i := range p.Nodes {
			if p.Nodes[i].WALArrived {
				continue
			}
			ok, err := t.Archive.Archived(ctx, p.Nodes[i].GroupID, p.Nodes[i].Timeline, p.Nodes[i].RestoreLSN)
			if err != nil {
				return fmt.Errorf("looking for the WAL of group %d in the repository: %w", p.Nodes[i].GroupID, err)
			}
			p.Nodes[i].WALArrived = ok
			all = all && ok
		}
		if all {
			return nil
		}
		if !t.now().Before(deadline) {
			var late []int
			for _, nd := range p.Nodes {
				if !nd.WALArrived {
					late = append(late, nd.GroupID)
				}
			}
			return fmt.Errorf("%w: groups %v after %s", ErrNotArchived, late, s.ArchiveWait)
		}
		poll := s.PollEvery
		if poll <= 0 {
			poll = 2 * time.Second
		}
		if err := t.sleep(ctx, poll); err != nil {
			return err
		}
	}
}
