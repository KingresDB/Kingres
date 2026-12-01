// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The supervisor (design sections 10 and 12): the loop of the leader that works one instance, slice after slice. It decides nothing about what to warm
// (the caller gives the policies in budget, in the order of priority) and nothing about how a chunk is read (the server does that); it decides when a
// slice may be sent (rule 6, the give-way function before every slice), what a refused or failed slice means (the outcomes of section 10, point 5),
// and when the instance's part is over. It keeps no state between calls: the state that a pause or a change of the leader must survive is the list of
// Pending policies with their cursors, which the caller stores after every slice.

// Slicer sends the slice and the stop call to a server (the leader's internal calls).
type Slicer interface {
	Slice(ctx context.Context, server string, req wire.WarmSliceRequest) (wire.WarmSliceResponse, error)
	Stop(ctx context.Context, server string, req wire.WarmStopRequest) error
}

// Gate is the give-way function.
type Gate interface {
	Check(ctx context.Context, t Target) Decision
}

// Pending is a policy that is still to be warmed on the instance, with where it stopped. A policy that is a one-off table (no policy of the console)
// has a negative id. The list is stored after every slice (warm_run_item.cursor), so a run goes on where it stopped.
type Pending struct {
	ID       int64            `json:"id"`
	Database string           `json:"database"`
	Schema   string           `json:"schema"`
	Table    string           `json:"table"`
	Options  wire.WarmOptions `json:"options"`
	Cursor   *wire.WarmCursor `json:"cursor,omitempty"`
	Locks    int              `json:"locks,omitempty"`
	Parked   *time.Time       `json:"parked,omitempty"`
	Skipped  bool             `json:"skipped,omitempty"`
	Code     string           `json:"code,omitempty"`
	Retries  map[string]int   `json:"retries,omitempty"`
}

// The states that Work returns.
const (
	WorkDone        = "done"        // every policy was worked, or skipped for its lock
	WorkFailed      = "failed"      // a failure that ends the instance's part (Code)
	WorkSkipped     = "skipped"     // the wait for a reason to give way lasted longer than limits.maxWaitMinutes
	WorkCanceled    = "canceled"    // a switch is off, or the run has finished
	WorkInterrupted = "interrupted" // the context ended (a cancel, a shutdown, a change of the leader): the stored list is where the work goes on
)

// Job is the work on one instance.
type Job struct {
	Server     string
	InstanceID int
	Port       int
	Role       string
	Group      int
	// Token names the run or the pass: the stop flag of the server is keyed by it.
	Token string
	// RunID is the manual run, 0 for a pass of the keeper.
	RunID int64
	Part  Part
	Force bool
	// ReadLimitMegabytes is the override of the server (0: limits.readLimitMegabytesPerSecond).
	ReadLimitMegabytes int
	Pending            []Pending
}

// SliceReport is what one slice did, for the caller to record.
type SliceReport struct {
	Resp wire.WarmSliceResponse
	Took time.Duration
	// WaitedMillis is the time spent since the last report on waiting for a reason to give way.
	WaitedMillis int64
	// Pending is the list as it stands after the slice (a copy).
	Pending []Pending
	// SkippedLocked is the number of policies skipped for their lock so far.
	SkippedLocked int
}

// Callbacks of the work.
type Callbacks struct {
	// OnSlice records the progress; an error ends the work with that error (a record that cannot be written is not a run that goes on blind).
	OnSlice func(ctx context.Context, r SliceReport) error
	// OnWait is called when the reason to wait changes; "" says the wait is over.
	OnWait func(ctx context.Context, reason string)
}

// Outcome of Work.
type Outcome struct {
	State         string
	Code          string
	Reason        string
	SkippedLocked int
	Pending       []Pending
	Err           error
}

// Supervisor works instances.
type Supervisor struct {
	Gate   Gate
	Slicer Slicer
	// Sleep and Now are the clock of the tests.
	Sleep func(context.Context, time.Duration)
	Now   func() time.Time
}

func (sv *Supervisor) now() time.Time {
	if sv.Now != nil {
		return sv.Now()
	}
	return time.Now()
}

func (sv *Supervisor) sleep(ctx context.Context, d time.Duration) {
	if sv.Sleep != nil {
		sv.Sleep(ctx, d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

const (
	maxLocks         = 5 // consecutive refusals of the lock after which a table is skipped for the rest of the pass
	maxRetriesEach   = 5 // changed plans, conflicts, failed slices in a row for one policy
	minChunkBlocks   = 32
	lockBackoffCap   = 60 * time.Second
	pollWhileWaiting = time.Second
)

// policyCodes are the codes of a slice that belong to the policy, not to the instance: the policy is dropped from the pass with the code recorded, and
// the others go on.
var policyCodes = map[string]bool{"table_not_warmable": true, "newest_not_supported": true, "too_many_relations": true, "extension_missing": true, "extension_untrusted": true}

// uncounted reasons are bounded by something else (the pause of a run ends it after limits.maxPauseMinutes; pauseAllWarming ends by itself), so the
// wait of limits.maxWaitMinutes does not run during them.
func uncounted(reason string) bool {
	switch ReasonName(reason) {
	case ReasonRunPaused, ReasonPausedAll, "tableLocked":
		return true
	}
	return false
}

// Work warms one instance until its policies are done, it is skipped, it fails, or the context ends. It returns the list as it stands.
func (sv *Supervisor) Work(ctx context.Context, j Job, cb Callbacks) Outcome {
	pend := append([]Pending(nil), j.Pending...)
	target := Target{ServerID: j.Server, InstanceID: j.InstanceID, Group: j.Group, Role: j.Role, RunID: j.RunID, Part: j.Part, Force: j.Force}
	var (
		waitStart   time.Time // the start of the wait that counts toward maxWaitMinutes (zero: not waiting)
		reasonShown string
		slept       time.Duration
		chunkCap    int64 // the leader's halving of the chunk after a slice that ended by the ceiling (0: the setting)
		fails       int
		skipped     int
	)
	setReason := func(r string) {
		if r != reasonShown {
			reasonShown = r
			if cb.OnWait != nil {
				cb.OnWait(ctx, r)
			}
		}
	}
	out := func(state, code, reason string) Outcome {
		return Outcome{State: state, Code: code, Reason: reason, SkippedLocked: skipped, Pending: pend}
	}
	// pause waits one poll for a reason, and says whether the wait ran out.
	pause := func(reason string, st Settings, d time.Duration) (Outcome, bool) {
		setReason(reason)
		if !uncounted(reason) {
			if waitStart.IsZero() {
				waitStart = sv.now()
			}
			max := time.Duration(st.Limits.MaxWaitMinutes) * time.Minute
			if st.Limits.MaxWaitMinutes > 0 && sv.now().Sub(waitStart) > max {
				return out(WorkSkipped, "", reason), true
			}
		}
		sv.sleep(ctx, d)
		slept += d
		return Outcome{}, false
	}
	defer func() { setReason("") }()

	for {
		if ctx.Err() != nil {
			return out(WorkInterrupted, "", "")
		}
		now := sv.now()
		var active []Pending
		var next time.Time // the earliest end of a back-off
		for _, p := range pend {
			if p.Skipped || p.Code != "" {
				continue
			}
			if p.Parked != nil && p.Parked.After(now) {
				if next.IsZero() || p.Parked.Before(next) {
					next = *p.Parked
				}
				continue
			}
			active = append(active, p)
		}
		d := sv.Gate.Check(ctx, target)
		switch {
		case d.Cancel:
			return out(WorkCanceled, "", d.Reason)
		case !d.Proceed:
			if o, over := pause(d.Reason, d.Settings, pollWhileWaiting); over {
				return o
			}
			continue
		}
		if len(active) == 0 {
			if next.IsZero() {
				// Nothing is left: every policy was worked, skipped for its lock, or refused with its code.
				for _, p := range pend {
					if p.Code != "" {
						return out(WorkFailed, p.Code, "")
					}
				}
				return out(WorkDone, "", "")
			}
			// Every policy that is left is in the back-off of its lock: wait for the first to end (not more than a poll).
			if o, over := pause("tableLocked", d.Settings, min(next.Sub(now), pollWhileWaiting)); over {
				return o
			}
			continue
		}
		st := d.Settings
		lim := st.Limits
		readMB := lim.ReadLimitMegabytesPerSecond
		if j.ReadLimitMegabytes > 0 {
			readMB = j.ReadLimitMegabytes
		}
		blocks := int64(lim.ChunkBlocks)
		if chunkCap > 0 && chunkCap < blocks {
			blocks = chunkCap
		}
		req := wire.WarmSliceRequest{Token: j.Token, InstanceID: j.InstanceID, Port: j.Port, DeadlineMillis: lim.SliceMillis,
			Limits: wire.WarmLimits{ReadLimitBytesPerSecond: int64(readMB) << 20, ChunkBlocks: blocks, ChunkTargetMillis: int64(lim.ChunkTargetMillis),
				StatementTimeoutMs: lim.ChunkStatementTimeoutMs, LockTimeoutMs: lim.LockTimeoutMs, MaxReplayDelayMillis: lim.MaxReplayDelayMillis},
			Databases: refsOfPending(active), Cursor: active[0].Cursor}
		t0 := sv.now()
		resp, err := sv.Slicer.Slice(ctx, j.Server, req)
		took := sv.now().Sub(t0)
		if ctx.Err() != nil {
			return out(WorkInterrupted, "", "")
		}
		if err != nil {
			if o, over := pause("serverUnreachable", st, pollWhileWaiting); over {
				return o
			}
			continue
		}
		if resp.Code == "warmup_busy" {
			if o, over := pause("instanceBusy", st, pollWhileWaiting); over {
				return o
			}
			continue
		}
		if resp.Stop != "" {
			// The server gives way: the cursor it was given stays; nothing was read.
			if o, over := pause(resp.Stop, st, pollWhileWaiting); over {
				return o
			}
			continue
		}
		if resp.Code == "instance_unknown" || resp.Code == "instance_unreachable" {
			if o, over := pause("instanceUnreachable", st, pollWhileWaiting); over {
				return o
			}
			continue
		}
		// The slice ran (or failed on the instance): the waits before it are over.
		if resp.BlocksPassed > 0 && resp.Outcome != outTimeout {
			waitStart = time.Time{}
		}
		setReason("")
		if err := sv.apply(&pend, active, resp, now, &skipped, &chunkCap, &fails, blocks); err != nil {
			return out(WorkFailed, err.Error(), "")
		}
		rep := SliceReport{Resp: resp, Took: took, WaitedMillis: slept.Milliseconds(), Pending: append([]Pending(nil), pend...), SkippedLocked: skipped}
		slept = 0
		if cb.OnSlice != nil {
			if err := cb.OnSlice(ctx, rep); err != nil {
				o := out(WorkFailed, "record_failed", "")
				o.Err = err
				return o
			}
		}
		switch resp.Outcome {
		case outTimeout:
			// The storage is slow: the chunk was halved (apply) and the instance waits a poll before the next slice.
			if o, over := pause("storageSlow", st, pollWhileWaiting); over {
				return o
			}
		case outConflict:
			if o, over := pause("recoveryConflict", st, pollWhileWaiting); over {
				return o
			}
		}
		if fails >= 2 {
			return out(WorkFailed, resp.Code, "")
		}
	}
}

// The outcomes of a slice as the server names them (internal/warmup/local).
const (
	outDone     = "done"
	outLocked   = "locked"
	outTimeout  = "timeout"
	outConflict = "conflict"
	outChanged  = "changed"
	outFailed   = "failed"
)

// apply turns the answer of a slice into the new list: the policies before the one the slice stopped in are done, the one it stopped in keeps its
// cursor, and a refusal parks, drops or retries it.
func (sv *Supervisor) apply(pend *[]Pending, active []Pending, resp wire.WarmSliceResponse, now time.Time, skipped *int, chunkCap *int64, fails *int, blocks int64) error {
	remove := func(id int64) {
		out := (*pend)[:0:0]
		for _, p := range *pend {
			if p.ID != id {
				out = append(out, p)
			}
		}
		*pend = out
	}
	find := func(id int64) *Pending {
		for i := range *pend {
			if (*pend)[i].ID == id {
				return &(*pend)[i]
			}
		}
		return nil
	}
	if resp.Outcome == outDone {
		for _, a := range active {
			remove(a.ID)
		}
		*fails = 0
		return nil
	}
	// The policies in front of the one the slice stopped in are finished.
	for _, a := range active {
		if a.ID == resp.PolicyID {
			break
		}
		remove(a.ID)
	}
	p := find(resp.PolicyID)
	if p == nil {
		// The slice named no policy of the list (a failure before the first policy): nothing is done, nothing is dropped.
		if resp.Outcome == outFailed {
			*fails++
		}
		return nil
	}
	retry := func(key string) bool {
		if p.Retries == nil {
			p.Retries = map[string]int{}
		}
		p.Retries[key]++
		return p.Retries[key] > maxRetriesEach
	}
	clear := func() { p.Retries = nil }
	switch resp.Outcome {
	case outLocked:
		p.Locks++
		if resp.Cursor.PolicyID == p.ID {
			c := resp.Cursor
			p.Cursor = &c
		}
		if p.Locks >= maxLocks {
			p.Skipped = true
			*skipped++
			return nil
		}
		back := min(time.Second<<(p.Locks-1), lockBackoffCap)
		until := now.Add(back)
		p.Parked = &until
		*fails = 0
		return nil
	case outTimeout:
		half := max(blocks/2, minChunkBlocks)
		*chunkCap = half
	case outConflict:
		if retry(outConflict) {
			p.Code = "recovery_conflict"
		}
	case outChanged:
		p.Cursor = nil
		if retry(outChanged) {
			p.Code = "plan_unstable"
		}
	case outFailed:
		if policyCodes[resp.Code] {
			p.Code = resp.Code
			*fails = 0
			return nil
		}
		*fails++
		return nil
	default: // gaveWay: the deadline or the stop flag; ok
		clear()
	}
	*fails = 0
	p.Locks = 0
	p.Parked = nil
	if resp.Cursor.PolicyID == p.ID {
		c := resp.Cursor
		p.Cursor = &c
	}
	return nil
}

// refsOfPending groups consecutive policies of one database into one reference, in the order of the list (the server opens a session per reference).
func refsOfPending(ps []Pending) []wire.WarmDatabaseRef {
	var out []wire.WarmDatabaseRef
	for _, p := range ps {
		if n := len(out); n == 0 || out[n-1].Name != p.Database {
			out = append(out, wire.WarmDatabaseRef{Name: p.Database})
		}
		out[len(out)-1].Policies = append(out[len(out)-1].Policies, wire.WarmPolicyRef{PolicyID: p.ID, Schema: p.Schema, Table: p.Table, Options: p.Options})
	}
	return out
}

// StopToken tells the server of an instance to end the slices of a token at their next chunk (used when a run is canceled, so that the cancel does not
// wait for the slice in flight). A failure is not an error of the caller: the slice ends by its own deadline.
func (sv *Supervisor) StopToken(ctx context.Context, server, token string) {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = sv.Slicer.Stop(c, server, wire.WarmStopRequest{Token: token})
}
