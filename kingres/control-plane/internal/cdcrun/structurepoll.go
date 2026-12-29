// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"sort"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
)

// DefaultStructurePoll is cdc.structurePollSeconds when the setting is not given.
const DefaultStructurePoll = 60 * time.Second

// pollTables are the tables whose structure the poll compares: every table of the mirror that is not excluded, released or already blocked by a changed structure.
func pollTables(st *state) []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []string
	for n, e := range st.tables {
		switch e.rec.State {
		case "excluded", "released":
			continue
		case "blocked":
			if e.rec.BlockedCode == "structure_changed" {
				continue
			}
		}
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// pollStructure reads the catalog of a PostgreSQL source every cdc.structurePollSeconds and compares the structure of every table of the mirror with the recorded one (rule
// C8). PostgreSQL announces a table's structure in the stream only before the next change of that table, so a DDL on a table without traffic is found here and not there; the
// runner kinds are told of every DDL by the connector. A difference is the same as one found in the stream: the table is blocked with structure_changed and the mirror
// pauses (or skips the table). The poll ends with the run.
func (r *Runner) pollStructure(ctx context.Context, st *state, every time.Duration) {
	if every <= 0 {
		every = DefaultStructurePoll
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := r.pollOnce(ctx, st); err != nil && ctx.Err() == nil {
			r.Log.Warn("the structure of the source could not be read", "mirror", r.MirrorID, "error", err)
		}
	}
}

func (r *Runner) pollOnce(ctx context.Context, st *state) error {
	tables := pollTables(st)
	if len(tables) == 0 {
		return nil
	}
	conn, err := r.Dial.Query(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if err := cdcnative.PrepareSession(ctx, conn); err != nil {
		return err
	}
	_, facts, err := intransfer.ReadSourceFacts(ctx, conn, intransfer.Selection{Tables: tables, MirrorPublication: cdcnative.SlotName(r.MirrorID)})
	if err != nil {
		return err
	}
	for _, name := range tables {
		tf, ok := facts.Table(name)
		if !ok || tf.Structure == nil {
			continue // a table that is gone from the source is the stream's to find (a drop is a structure change at its next event)
		}
		if _, err := r.checkStructure(ctx, st, name, tf.Structure); err != nil {
			if p, isPause := IsPause(err); isPause {
				if _, terr := r.Store.SystemTransition(ctx, r.MirrorID, cdcmirror.Paused, "table_blocked", p.Table+" "+p.Code); terr != nil {
					return terr
				}
				return nil
			}
			return err
		}
	}
	return nil
}
