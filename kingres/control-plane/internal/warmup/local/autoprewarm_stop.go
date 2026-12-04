// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The stop of the automatic prewarm (design section 14, M25 and M30). SQL alone cannot stop the load: the leader never connects to a database, so
// it is not in pg_stat_activity and pg_terminate_backend cannot reach it. kingresd therefore signals the leader from outside, after it has checked
// who the leader is, and then ends the worker by SQL. Nothing here runs unless the leader of the cluster called it, and the leader calls it only
// while Warm-up and the part autoPrewarm are on (M31, rule 1).

// The outcomes of one instance.
const (
	StopStopped       = "stopped"
	StopNoLoadRunning = "noLoadRunning"
	StopNotLoaded     = "notLoaded"
	StopUnreachable   = "unreachable"
	StopFailed        = "failed"
)

// Proc is a process as /proc shows it.
type Proc struct {
	PID, PPID int
	// Title is the process title ("postgres: autoprewarm leader", or "postgres: <cluster_name>: autoprewarm leader").
	Title string
	UID   int
}

// ProcTable is the operating-system side of the stop: the postmaster of a data directory, its children, and a handle on one process through which
// the checks and the signal refer to the same process even if its pid were reused meanwhile.
type ProcTable interface {
	// Postmaster returns the pid of the postmaster of the data directory (the first line of postmaster.pid), after checking that this process is
	// alive and is the postmaster of that directory.
	Postmaster(dataDir string) (int, error)
	// Children lists the processes whose parent is pid.
	Children(pid int) ([]Proc, error)
	// Pin opens a handle on the process pid.
	Pin(pid int) (Pinned, error)
	// UID is the owner of this program (the service user).
	UID() int
}

// Pinned is a handle on one process.
type Pinned interface {
	// Info reads the parent, the title and the owner of the process, and fails when the process behind the handle is not the one it was opened on
	// (it is gone, or its pid was taken by another).
	Info() (Proc, error)
	// Terminate sends SIGTERM through the handle.
	Terminate() error
	// Gone says that the process has ended.
	Gone() bool
	Close()
}

// leaderTitle says whether a process title is the one of the autoprewarm leader: PostgreSQL sets "postgres: autoprewarm leader", or, when
// cluster_name is set, "postgres: <cluster_name>: autoprewarm leader" (ps_status.c), for a background worker whatever update_process_title says.
func leaderTitle(t string) bool {
	return t == "postgres: autoprewarm leader" || strings.HasPrefix(t, "postgres: ") && strings.HasSuffix(t, ": autoprewarm leader")
}

// StopAutoPrewarm is POST /warmup/autoprewarm/stop on this server: one line per instance asked for (every instance of the server when none is
// named). The stop of one instance never depends on another.
func (s *Server) StopAutoPrewarm(ctx context.Context, req wire.AutoPrewarmStopRequest) wire.AutoPrewarmStopResponse {
	out := wire.AutoPrewarmStopResponse{Instances: []wire.AutoPrewarmStopLine{}}
	want := map[int]bool{}
	for _, id := range req.InstanceIDs {
		want[id] = true
	}
	wait := time.Duration(req.WaitSeconds) * time.Second
	if wait <= 0 {
		wait = 10 * time.Second
	}
	for _, ref := range s.Instances.List() {
		if len(want) > 0 && !want[ref.ID] {
			continue
		}
		out.Instances = append(out.Instances, s.stopOne(ctx, ref, wait))
	}
	return out
}

func (s *Server) procs() ProcTable {
	if s.Procs != nil {
		return s.Procs
	}
	return osProcTable()
}

func (s *Server) pause(d time.Duration) {
	if s.Sleep != nil {
		s.Sleep(d)
		return
	}
	time.Sleep(d)
}

// stopOne is the action on one instance (the numbered steps are those of the design).
func (s *Server) stopOne(ctx context.Context, ref InstanceRef, wait time.Duration) wire.AutoPrewarmStopLine {
	line := wire.AutoPrewarmStopLine{InstanceID: ref.ID}
	fail := func(reason string) wire.AutoPrewarmStopLine {
		line.Outcome, line.Reason = StopFailed, reason
		return line
	}
	// The third session, reserved for this action, outside the two of the semaphore (T-A8).
	release, err := s.sess(ref.ID).Acquire(ctx, Stop, s.wait())
	if err != nil {
		return fail("another stop of this instance is running")
	}
	defer release()
	c, err := s.Instances.Open(ctx, ref, "postgres", Stop, 500*time.Millisecond, 10*time.Second)
	if err != nil {
		line.Outcome, line.Reason = StopUnreachable, "the instance cannot be reached"
		return line
	}
	defer func() { _ = c.Close(ctx) }()
	probe := wire.WarmInstanceInspect{}
	s.readAutoPrewarm(ctx, c, &probe)
	if !probe.AutoPrewarm.Loaded {
		line.Outcome = StopNotLoaded
		return line
	}
	// Step 1: only while a load runs, seen twice with one second between.
	if !probe.AutoPrewarm.Worker {
		s.pause(time.Second)
		again := wire.WarmInstanceInspect{}
		s.readAutoPrewarm(ctx, c, &again)
		if !again.AutoPrewarm.Worker {
			line.Outcome = StopNoLoadRunning
			return line
		}
	}
	// Step 2: the leader, found outside SQL and pinned.
	pin, reason := s.findLeader(ref)
	if reason != "" {
		return fail(reason)
	}
	defer pin.Close()
	// Step 3: SIGTERM to the leader, then the worker by type.
	if err := pin.Terminate(); err != nil {
		return fail("the leader could not be signalled: " + err.Error())
	}
	line.LeaderSignaled = true
	n, err := endWorkers(ctx, c)
	if err != nil {
		return fail("the current database finishes its load")
	}
	line.WorkersEnded = n
	// Step 4: until neither the worker nor the leader is left, or the wait is over.
	deadline := time.Now().Add(wait)
	for {
		var st wire.WarmInstanceInspect
		s.readAutoPrewarm(ctx, c, &st)
		if !st.AutoPrewarm.Worker && pin.Gone() {
			line.Outcome = StopStopped
			return line
		}
		if time.Now().After(deadline) {
			return fail("the load is still there after the wait")
		}
		if ctx.Err() != nil {
			return fail("the call ended")
		}
		s.pause(100 * time.Millisecond)
	}
}

// endWorkers ends the workers by type inside the statement, never by a pid from an earlier statement; it returns how many were ended.
func endWorkers(ctx context.Context, q Querier) (int, error) {
	rows, err := q.Query(ctx, `SELECT pid, pg_catalog.pg_terminate_backend(pid) FROM pg_catalog.pg_stat_activity WHERE backend_type OPERATOR(pg_catalog.=) $1::pg_catalog.text`, backendWorker)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var pid int32
		var ok bool
		if err := rows.Scan(&pid, &ok); err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	return n, rows.Err()
}

// findLeader is step 2 of the design: the postmaster of the data directory, the children whose title is the leader's and whose owner is the service
// user (exactly one), a handle on it, and the same checks again through the handle. It returns the reason when anything is unexpected; nothing is
// signalled then.
func (s *Server) findLeader(ref InstanceRef) (Pinned, string) {
	if s.DataDir == nil {
		return nil, "the data directory of the instance is not known"
	}
	dir, err := s.DataDir(ref.ID)
	if err != nil || dir == "" {
		return nil, "the data directory of the instance is not known"
	}
	pt := s.procs()
	pm, err := pt.Postmaster(dir)
	if err != nil {
		return nil, "the postmaster of the instance was not found: " + err.Error()
	}
	kids, err := pt.Children(pm)
	if err != nil {
		return nil, "the processes of the instance could not be listed"
	}
	var cands []Proc
	for _, k := range kids {
		if leaderTitle(k.Title) && k.UID == pt.UID() {
			cands = append(cands, k)
		}
	}
	switch len(cands) {
	case 0:
		return nil, "no autoprewarm leader process was found"
	case 1:
	default:
		return nil, "more than one autoprewarm leader process was found"
	}
	pin, err := pt.Pin(cands[0].PID)
	if err != nil {
		return nil, "the leader process could not be opened: " + err.Error()
	}
	info, err := pin.Info()
	if err != nil || info.PPID != pm || !leaderTitle(info.Title) || info.UID != pt.UID() {
		pin.Close()
		return nil, "the leader process changed while it was checked"
	}
	return pin, ""
}

// OSProcTable is the operating-system side of the stop as this program has it (the tests against a real instance use it to look at the processes).
func OSProcTable() ProcTable { return osProcTable() }

// LeaderTitle says whether a process title is the one of the autoprewarm leader.
func LeaderTitle(t string) bool { return leaderTitle(t) }
