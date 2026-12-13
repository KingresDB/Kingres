// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdcrun is the running side of a permanent mirror (design phase 25, sections 6, 7 and 18): the gate that decides blocked tables and truncates at a transaction
// boundary (rules C4, E3, E4, E6), the switch of a table from snapshotting to mirrored, and the supervisor that runs the native reader, the snapshot and the applier of one
// PostgreSQL mirror. It decides with the pure functions of cdcmirror and writes through small interfaces, so the rules are tested without a database.
package cdcrun

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
)

// Settings are the two settings the gate reads at every transaction boundary, so a change of them applies with no restart (section 6).
type Settings struct {
	OnTruncate cdcmirror.OnTruncate
	OnBlocked  cdcmirror.OnBlocked
}

// Effects is what the gate writes. A failure of an effect stops the stream (the transaction is not delivered).
type Effects interface {
	// Block makes the table blocked with the code, at the position of the transaction that was refused (nothing of it is applied).
	Block(ctx context.Context, table, code string, at cce.Position) error
	// CountSkipped adds to the skipped events of a blocked table.
	CountSkipped(ctx context.Context, table string, n int) error
	// ConsumeApproval uses up the one-shot approval of a blocked truncate.
	ConsumeApproval(ctx context.Context, table string) error
	// Journal writes a line of the journal of the mirror (truncate_applied and the like).
	Journal(ctx context.Context, code, table string, detail any) error
	// RestartSnapshot starts the snapshot of the table again (a truncate arrived for a table that is being copied).
	RestartSnapshot(ctx context.Context, table string) error
}

// PauseError is returned by the gate when the mirror must pause before a transaction (rule C4): the supervisor turns it into the state paused with the code table_blocked.
type PauseError struct {
	Table string
	Code  string
}

func (e *PauseError) Error() string {
	return fmt.Sprintf("cdcrun: the mirror pauses before a transaction: table %s is blocked (%s)", e.Table, e.Code)
}

// IsPause reports whether err is a PauseError and returns it.
func IsPause(err error) (*PauseError, bool) {
	var p *PauseError
	return p, errors.As(err, &p)
}

// Tables is the table records as the gate reads them (a live view, kept by the supervisor).
type Tables interface {
	// Get returns the table by its source name "schema.table"; ok is false for a table the mirror does not have.
	Get(name string) (t cdcmirror.Table, ok bool)
	// Approved says whether a one-shot approval for a truncate exists for this table at the position.
	Approved(name string, at cce.Position) bool
}

// Gate sits between the source (the Merger over the native adapter) and the applier loop. It does not change what the applier does for a table that is mirrored or being
// snapshotted; it only removes the events of a table that is blocked, excluded or released, applies or refuses a truncate by the settings, and pauses the mirror.
type Gate struct {
	In       cce.Source
	Settings func() Settings
	Tables   Tables
	Effects  Effects

	mu   sync.Mutex
	byID map[int]string
	// applied counts the rows of the stream that passed the gate, by table, until TakeApplied (the snapshot rows are counted as copied by the merger).
	applied map[string]int64
}

var _ cce.Source = (*Gate)(nil)

// Hello implements cce.Source.
func (g *Gate) Hello() cce.Hello { return g.In.Hello() }

// Ack implements cce.Source.
func (g *Gate) Ack(ctx context.Context, up uint64) error { return g.In.Ack(ctx, up) }

// Close implements cce.Source.
func (g *Gate) Close() error { return g.In.Close() }

// Next implements cce.Source.
func (g *Gate) Next(ctx context.Context) (cce.Item, error) {
	it, err := g.In.Next(ctx)
	if err != nil {
		return nil, err
	}
	switch v := it.(type) {
	case *cce.Structure:
		g.mu.Lock()
		if g.byID == nil {
			g.byID = map[int]string{}
		}
		g.byID[v.ID] = v.Table.String()
		g.mu.Unlock()
	case *cce.Txn:
		return g.txn(ctx, v)
	}
	return it, nil
}

// dropKey names the events a spooled transaction loses at the gate: the decision of the gate is the same for every event of a table and of a kind (a truncate or not) in one
// transaction, so the filter of a spooled transaction is a small set of keys, not a list of events.
type dropKey struct {
	structure int
	truncate  bool
}

func (g *Gate) txn(ctx context.Context, t *cce.Txn) (cce.Item, error) {
	st := g.Settings()
	var kept []cce.Event
	if t.Spooled == nil {
		kept = make([]cce.Event, 0, len(t.Events))
	}
	skipped := map[string]int{}
	var consumed []string
	var restart []string
	drop := map[dropKey]struct{}{}
	keptN := 0
	// a spooled transaction is read from its file here, one event at a time, and again by the applier through the filter below: its rows are never all in memory
	err := t.EachEvent(func(ev *cce.Event) error {
		keep, err := g.event(ctx, t, st, ev, skipped, &consumed, &restart)
		if err != nil {
			return err
		}
		if !keep {
			drop[dropKey{ev.StructureID, ev.Op == cce.OpTruncate}] = struct{}{}
			return nil
		}
		keptN++
		if t.Spooled == nil {
			kept = append(kept, *ev)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for name, n := range skipped {
		if err := g.Effects.CountSkipped(ctx, name, n); err != nil {
			return nil, err
		}
	}
	for _, name := range consumed {
		if err := g.Effects.ConsumeApproval(ctx, name); err != nil {
			return nil, err
		}
	}
	for _, name := range restart {
		if err := g.Effects.RestartSnapshot(ctx, name); err != nil {
			return nil, err
		}
	}
	out := *t
	if t.Spooled != nil {
		if len(drop) > 0 {
			out.Spooled = &gatedSpooled{inner: t.Spooled, drop: drop, n: keptN}
		}
		return &out, nil
	}
	out.Events = kept
	return &out, nil
}

// event decides one event: whether it goes on to the applier. The effects that are written at the end of the transaction are collected in the lists.
func (g *Gate) event(ctx context.Context, t *cce.Txn, st Settings, ev *cce.Event, skipped map[string]int, consumed, restart *[]string) (bool, error) {
	g.mu.Lock()
	name, known := g.byID[ev.StructureID]
	g.mu.Unlock()
	if !known {
		return true, nil // the applier names the structure that was not announced
	}
	tbl, ok := g.Tables.Get(name)
	if !ok {
		return false, nil // not a table of the mirror
	}
	var d cdcmirror.Decision
	if ev.Op == cce.OpTruncate {
		tbl.ApprovedTruncateAt = g.Tables.Approved(name, t.Position)
		d = cdcmirror.OnTruncateEvent(st.OnTruncate, st.OnBlocked, tbl)
	} else {
		d = cdcmirror.OnDataEvent(st.OnBlocked, tbl)
	}
	switch d.Action {
	case cdcmirror.ActApply:
		if ev.Op != cce.OpRead {
			g.count(name)
		}
		return true, nil
	case cdcmirror.ActApplyTruncate:
		if d.Consumed {
			*consumed = append(*consumed, name)
		}
		if err := g.Effects.Journal(ctx, "truncate_applied", name, nil); err != nil {
			return false, err
		}
		return true, nil
	case cdcmirror.ActRestartSnapshot:
		*restart = append(*restart, name) // the target is emptied with the table
		return true, nil
	case cdcmirror.ActSkipEvents:
		if cdcmirror.SkippedCounts(tbl) || d.Block {
			skipped[name]++ // a truncate that the table missed is a skipped event too: such a table is never resumed without a new snapshot
		}
		if d.Block && tbl.State != cdcmirror.TableBlocked {
			if err := g.Effects.Block(ctx, name, d.Code, t.Position); err != nil {
				return false, err
			}
		}
		return false, nil
	case cdcmirror.ActPauseMirror:
		if d.Block {
			if err := g.Effects.Block(ctx, name, d.Code, t.Position); err != nil {
				return false, err
			}
			return false, &PauseError{Table: name, Code: d.Code}
		}
		return false, &PauseError{Table: name, Code: "table_blocked"}
	}
	return false, nil
}

// gatedSpooled is a spooled transaction without the events that the gate removed.
type gatedSpooled struct {
	inner cce.SpooledEvents
	drop  map[dropKey]struct{}
	n     int
}

func (s *gatedSpooled) Len() int       { return s.n }
func (s *gatedSpooled) Release() error { return s.inner.Release() }
func (s *gatedSpooled) Open() (cce.EventStream, error) {
	st, err := s.inner.Open()
	if err != nil {
		return nil, err
	}
	return &gatedStream{inner: st, drop: s.drop}, nil
}

type gatedStream struct {
	inner cce.EventStream
	drop  map[dropKey]struct{}
}

func (s *gatedStream) Next() (cce.Event, error) {
	for {
		ev, err := s.inner.Next()
		if err != nil {
			return ev, err
		}
		if _, gone := s.drop[dropKey{ev.StructureID, ev.Op == cce.OpTruncate}]; !gone {
			return ev, nil
		}
	}
}
func (s *gatedStream) Close() error { return s.inner.Close() }

// Anomaly classifies an error of the applier that is deterministic and names a table: the table becomes blocked with the code and the mirror pauses (or skips, by the
// setting) instead of the loop retrying for ever. ok is false for every other error.
func Anomaly(err error) (table, code string, ok bool) {
	var rm *applier.ErrRowMissing
	if errors.As(err, &rm) {
		return rm.Table, "row_missing", true
	}
	if errors.Is(err, applier.ErrPlan) {
		msg := err.Error()
		for _, c := range []string{"unexpected_duplicate", "row_missing"} {
			if strings.Contains(msg, c) {
				return "", c, true
			}
		}
	}
	return "", "", false
}

func (g *Gate) count(table string) {
	g.mu.Lock()
	if g.applied == nil {
		g.applied = map[string]int64{}
	}
	g.applied[table]++
	g.mu.Unlock()
}

// TakeApplied returns the rows that passed the gate since the last call, by source table, and starts again from zero. The runner adds them to rows_applied after the group that
// carried them committed; a group that failed and was read again is counted again (the counter is a progress figure, not an audit).
func (g *Gate) TakeApplied() map[string]int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.applied
	g.applied = nil
	return out
}
