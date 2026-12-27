// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// What the keeper side of the incoming direction does in each pass of the runtime (design sections 10 and 18): the cap on the WAL that the main slot holds (rule
// R8), the janitor of the objects that an ended transfer left, the retention of the records, and the facts of the incoming transfers for the alerts. A pass makes no
// call that can wait for another server except the removal of an object of a source that is gone, which has its own timeouts and which a pass runs in the background.

// lagWarnBytes is the lag, in bytes of WAL, from which the stream counts as behind; the seconds of the alert are the time it has been behind.
const lagWarnBytes = 16 << 20

// keep runs the housekeeping of one pass.
func (rt *liveInRuntime) keep(ctx context.Context) {
	set, err := rt.settings(ctx)
	if err != nil {
		return
	}
	rt.capRetention(ctx, set.MaxRetainedWalBytes)
	rt.capIdle(ctx, set.MaxRetainedWalBytes, set.Paused)
	rt.reapplyRules(ctx)
	rt.watchTargets(ctx)
	rt.janitor(ctx)
	if set.RetentionDays > 0 {
		if _, err := rt.krec().PurgeEnded(ctx, set.RetentionDays); err != nil {
			rt.log.Warn("the ended incoming transfers could not be purged", "error", codeOf(err))
		}
	}
}

// capRetention ends a transfer whose main slot holds more WAL than the cap: the slot is dropped (it would fill the disk of a server that is not ours) and the
// transfer is broken with the code; the administrator abandons it and starts again.
func (rt *liveInRuntime) capRetention(ctx context.Context, max int64) {
	rt.mu.Lock()
	var over []int64
	for id, st := range rt.stats {
		st.mu.Lock()
		r := st.RetainedBytes
		st.mu.Unlock()
		if r != nil && rt.runs[id] != nil && livetransfer.CheckRetention(*r, max) == livetransfer.CapStop {
			over = append(over, id)
		}
	}
	rt.mu.Unlock()
	for _, id := range over {
		rt.breakOverCap(ctx, id)
	}
}

// breakOverCap ends one transfer that passed the cap: its slot is dropped and the transfer is broken with the code.
func (rt *liveInRuntime) breakOverCap(ctx context.Context, id int64) {
	cur, err := rt.krec().Get(ctx, id)
	if err != nil {
		return
	}
	moved, err := rt.krec().Move(ctx, id, cur.State, livetransfer.StateBroken, livetransfer.CodeRetentionCap)
	if err != nil || !moved {
		return
	}
	rt.mu.Lock()
	if c := rt.runs[id]; c != nil {
		c()
		delete(rt.runs, id)
	}
	rt.mu.Unlock()
	if r, _, err := rt.kstp().load(ctx, id); err == nil {
		if err := rt.kstp().teardownSource(ctx, r, id); err != nil {
			rt.log.Warn("the slot of a transfer over its WAL cap could not be dropped yet", "transfer", id, "error", codeOf(err))
		}
	}
}

// capIdle keeps the cap on the WAL of a transfer whose goroutines do not run: one that is paused (by an administrator or by itself, as for structure_changed) and, while the
// setting liveTransfer.paused is on, every one that would run. The source still keeps WAL for the slot, so nothing else measures it. The measure is made at most once a minute
// for each transfer.
func (rt *liveInRuntime) capIdle(ctx context.Context, max int64, settingPaused bool) {
	states := []string{livetransfer.StatePaused}
	if settingPaused {
		states = append(states, livetransfer.StateCopying, livetransfer.StateStreaming, livetransfer.StateCutover)
	}
	ids, err := rt.krec().InStates(ctx, states...)
	if err != nil {
		return
	}
	// The observer of the stream measures a transfer only once it streams: the copy of a long table holds the slot back as well, so the copying ones are measured here whether
	// their goroutines run or not (review H2).
	copying, err := rt.krec().InStates(ctx, livetransfer.StateCopying)
	if err != nil {
		return
	}
	isCopying := map[int64]bool{}
	for _, id := range copying {
		isCopying[id] = true
		ids = append(ids, id)
	}
	seen := map[int64]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		rt.mu.Lock()
		running := rt.runs[id] != nil && !isCopying[id]
		last := rt.idleRead[id]
		rt.mu.Unlock()
		if running || time.Since(last) < time.Minute {
			continue
		}
		rt.mu.Lock()
		if rt.idleRead == nil {
			rt.idleRead = map[int64]time.Time{}
		}
		rt.idleRead[id] = time.Now()
		rt.mu.Unlock()
		r, err := rt.krec().Load(ctx, id)
		if err != nil {
			continue
		}
		measure := rt.readRetained
		if rt.retainedOf != nil {
			measure = rt.retainedOf
		}
		retained, ok := measure(ctx, r)
		if !ok {
			continue
		}
		st := rt.statsOf(id)
		st.mu.Lock()
		st.RetainedBytes, st.At = &retained, time.Now()
		st.mu.Unlock()
		if livetransfer.CheckRetention(retained, max) == livetransfer.CapStop {
			rt.breakOverCap(ctx, id)
		}
	}
}

// readRetained reads, on the source, how much WAL the main slot of a transfer holds back.
func (rt *liveInRuntime) readRetained(ctx context.Context, r liveInRecord) (int64, bool) {
	slot, err := livetransfer.SourceMainSlot(r.ID)
	if err != nil {
		return 0, false
	}
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	sc, _, err := rt.src.openSQL(rctx, r.ConnectionID, r.Options.SourceDatabase)
	if err != nil {
		return 0, false
	}
	defer func() { _ = sc.Close(context.WithoutCancel(rctx)) }()
	var retained *int64
	if err := sc.QueryRow(rctx, `SELECT (SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)::int8 FROM pg_replication_slots WHERE slot_name = $1)`, slot).Scan(&retained); err != nil || retained == nil {
		return 0, false
	}
	return *retained, true
}

// janitor repeats the removal of what an ended transfer left on the source and in the cluster, every pass, until the journal says that it is gone.
func (rt *liveInRuntime) janitor(ctx context.Context) {
	ended, err := rt.krec().EndedWithObjects(ctx)
	if err != nil {
		return
	}
	rt.mu.Lock()
	if rt.passes == nil {
		rt.passes = map[int64]int{}
	}
	for id := range rt.passes {
		if _, ok := ended[id]; !ok {
			delete(rt.passes, id)
		}
	}
	rt.mu.Unlock()
	for id, state := range ended {
		jctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		var err error
		if state == livetransfer.StateFinished {
			err = rt.kstp().cleanFinished(jctx, id)
		} else {
			err = rt.kstp().teardown(jctx, id)
		}
		cancel()
		rt.mu.Lock()
		if err != nil {
			rt.passes[id]++
		} else {
			delete(rt.passes, id)
		}
		rt.mu.Unlock()
		if err != nil {
			rt.log.Warn("an ended incoming transfer still has objects to remove", "transfer", id, "error", codeOf(err))
		}
	}
}

// Facts gives the keeper the incoming transfers as the alerts judge them.
func (rt *liveInRuntime) Facts(ctx context.Context) []livetransfer.TransferFacts {
	list, err := rt.krec().List(ctx)
	if err != nil {
		return nil
	}
	ended, _ := rt.krec().EndedWithObjects(ctx)
	var out []livetransfer.TransferFacts
	for _, s := range list {
		if s.Direction != "in" {
			continue
		}
		left, hasLeft := ended[s.ID]
		_ = left
		active := true
		for _, e := range livetransfer.EndStates {
			if s.State == e {
				active = false
			}
		}
		if !active && !hasLeft {
			continue
		}
		f := livetransfer.TransferFacts{ID: s.ID, State: s.State, StateSince: s.UpdatedAt, CreatedAt: s.CreatedAt}
		if hasLeft {
			f.CleanupLeft = 1
			rt.mu.Lock()
			f.CleanupPassCount = rt.passes[s.ID]
			rt.mu.Unlock()
		}
		rt.mu.Lock()
		st := rt.stats[s.ID]
		rt.mu.Unlock()
		if st != nil && active {
			st.mu.Lock()
			if st.RetainedBytes != nil {
				f.RetainedBytes = map[int]int64{0: *st.RetainedBytes}
			}
			if st.LagBytes != nil {
				if *st.LagBytes > lagWarnBytes {
					if st.BehindSince.IsZero() {
						st.BehindSince = time.Now()
					}
					f.LagSeconds = map[int]float64{0: time.Since(st.BehindSince).Seconds()}
				} else {
					st.BehindSince = time.Time{}
					f.LagSeconds = map[int]float64{0: 0}
				}
			}
			for _, q := range st.Changed {
				sc, nm, _ := strings.Cut(q, ".")
				f.StructureChanged = append(f.StructureChanged, livetransfer.TableRef{Schema: sc, Name: nm})
			}
			st.mu.Unlock()
		}
		out = append(out, f)
	}
	return out
}

// keepRecords and keepSteps are what the housekeeping of a pass needs; the runtime gives its own records and steps, a test gives fakes.
type keepRecords interface {
	Get(ctx context.Context, id int64) (livetransfer.Summary, error)
	Move(ctx context.Context, id int64, from, to, detail string) (bool, error)
	InStates(ctx context.Context, states ...string) ([]int64, error)
	Load(ctx context.Context, id int64) (liveInRecord, error)
	List(ctx context.Context) ([]livetransfer.Summary, error)
	EndedWithObjects(ctx context.Context) (map[int64]string, error)
	PurgeEnded(ctx context.Context, days int) (int64, error)
}

type keepSteps interface {
	load(ctx context.Context, id int64) (liveInRecord, string, error)
	teardownSource(ctx context.Context, r liveInRecord, id int64) error
	teardown(ctx context.Context, id int64) error
	cleanFinished(ctx context.Context, id int64) error
}

func (rt *liveInRuntime) krec() keepRecords {
	if rt.keepRec != nil {
		return rt.keepRec
	}
	return rt.rec
}

func (rt *liveInRuntime) kstp() keepSteps {
	if rt.keepStp != nil {
		return rt.keepStp
	}
	return rt.steps
}

// rulesEvery is how often the rules of the transfers are written again on every server while there are any.
const rulesEvery = 2 * time.Minute

// reapplyRules writes the access rules of the transfers on every server again. The rules are kept in the instance of a server and a promoted standby, or a server that was
// down when they were written, has none: a role that must be refused the private database would be let in there (review brief, item 5). The write of a set that is there already
// changes nothing. Nothing is done while no rule exists.
func (rt *liveInRuntime) reapplyRules(ctx context.Context) {
	rt.mu.Lock()
	if time.Since(rt.lastRules) < rulesEvery {
		rt.mu.Unlock()
		return
	}
	rt.lastRules = time.Now()
	rt.mu.Unlock()
	apply := rt.rulesFn
	if apply == nil {
		apply = func(ctx context.Context) error {
			set, err := livetransfer.RecordsInRules{Records: rt.steps.records}.Current(ctx)
			if err != nil || len(set.Rules) == 0 {
				return err
			}
			return rt.o.ApplyTransferRulesEverywhere(ctx, set)
		}
	}
	if err := apply(ctx); err != nil {
		rt.log.Warn("the access rules of the transfers could not be written again on every server", "error", codeOf(err))
	}
}
