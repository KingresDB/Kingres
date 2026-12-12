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
	rt.janitor(ctx)
	if set.RetentionDays > 0 {
		if _, err := rt.rec.PurgeEnded(ctx, set.RetentionDays); err != nil {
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
		cur, err := rt.rec.Get(ctx, id)
		if err != nil {
			continue
		}
		moved, err := rt.rec.Move(ctx, id, cur.State, livetransfer.StateBroken, livetransfer.CodeRetentionCap)
		if err != nil || !moved {
			continue
		}
		rt.mu.Lock()
		if c := rt.runs[id]; c != nil {
			c()
			delete(rt.runs, id)
		}
		rt.mu.Unlock()
		if r, _, err := rt.steps.load(ctx, id); err == nil {
			if err := rt.steps.teardownSource(ctx, r, id); err != nil {
				rt.log.Warn("the slot of a transfer over its WAL cap could not be dropped yet", "transfer", id, "error", codeOf(err))
			}
		}
	}
}

// janitor repeats the removal of what an ended transfer left on the source and in the cluster, every pass, until the journal says that it is gone.
func (rt *liveInRuntime) janitor(ctx context.Context) {
	ended, err := rt.rec.EndedWithObjects(ctx)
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
			err = rt.steps.cleanFinished(jctx, id)
		} else {
			err = rt.steps.teardown(jctx, id)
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
	list, err := rt.rec.List(ctx)
	if err != nil {
		return nil
	}
	ended, _ := rt.rec.EndedWithObjects(ctx)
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
