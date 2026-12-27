// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce/pgnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The runtime of the incoming transfers (design section 10, "the keeper"): the goroutines that copy the tables and run the receiver and the applier. The pass of
// the keeper job only reconciles them with the records (Reconcile); every call to another server is made by these goroutines, each with its own timeouts, so a source
// that does not answer stops its own transfer and nothing else.

// liveInStats is what the runtime knows of one transfer and the report shows; it lives in memory of the leader.
type liveInStats struct {
	mu            sync.Mutex
	Paths         map[string][2]string // table -> path, reason
	LagBytes      *int64
	LagSeconds    *int64
	RetainedBytes *int64
	Applied       int64
	At            time.Time
	// BehindSince is when the lag went above the warning size; Changed lists the tables whose structure the source changed.
	BehindSince time.Time
	Changed     []string
}

func (s *liveInStats) snapshot() (map[string][2]string, *int64, *int64, *int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := map[string][2]string{}
	for k, v := range s.Paths {
		p[k] = v
	}
	return p, s.LagBytes, s.LagSeconds, s.RetainedBytes
}

// liveInRuntime owns the goroutines of the incoming transfers of this server while it leads.
type liveInRuntime struct {
	rec      liveInRecords
	steps    liveInSteps
	src      liveInSource
	o        *ops.Ops
	settings func(ctx context.Context) (api.LiveTransferSettings, error)
	submit   func(ctx context.Context, kind string, id int64, in livetransfer.TaskInput, actor string) error
	log      *slog.Logger
	base     context.Context

	mu    sync.Mutex
	runs  map[int64]context.CancelFunc
	stats map[int64]*liveInStats
	beat  time.Time
	// active counts the goroutines of the stream of a transfer that have not returned; lastFinish is when the finish task of a transfer was asked for last.
	active     map[int64]int
	lastFinish map[int64]time.Time
	passes     map[int64]int
	// postcopyTries counts the postcopy tasks that were asked for while the transfer stayed in copying.
	postcopyTries map[int64]int
	idleRead      map[int64]time.Time
	// keepRec and keepStp replace rec and steps in the housekeeping when set (tests).
	keepRec keepRecords
	keepStp keepSteps
	// rulesFn replaces the write of the access rules (tests); lastRules is when they were last written.
	rulesFn   func(ctx context.Context) error
	lastRules time.Time
	// retainedOf replaces the read of the WAL that a slot holds on the source (tests).
	retainedOf func(ctx context.Context, r liveInRecord) (int64, bool)
}

func (rt *liveInRuntime) statsOf(id int64) *liveInStats {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.stats == nil {
		rt.stats = map[int64]*liveInStats{}
	}
	s := rt.stats[id]
	if s == nil {
		s = &liveInStats{Paths: map[string][2]string{}}
		rt.stats[id] = s
	}
	return s
}

// liveInLease is how long the goroutines go on without a pass of the keeper job (a server that stopped leading gets no more passes). It covers several periods of the
// job, whose passes are not exactly one period apart: a run that is stopped and started again loses the chunk that it copies and the wait that it is in.
const liveInLease = 3 * liveKeeperEvery

// Reconcile makes the goroutines match the records: one for every incoming transfer that is copying or streaming, none for the others.
func (rt *liveInRuntime) Reconcile(ctx context.Context) error {
	ids, err := rt.rec.InRunning(ctx)
	if err != nil {
		return err
	}
	// the cluster-wide switch liveTransfer.paused stops every receiver, applier and copier at the next pass; slots stay and the cap on their WAL still runs (capIdle)
	if set, serr := rt.settings(ctx); serr == nil && set.Paused {
		ids = nil
	}
	// the beat first: the housekeeping below can take minutes (the janitor reaches other servers) and must not look like a leader that stopped (review M1)
	rt.mu.Lock()
	rt.beat = time.Now()
	rt.mu.Unlock()
	rt.submitFinishes(ctx)
	rt.keep(ctx)
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.beat = time.Now()
	if rt.runs == nil {
		rt.runs = map[int64]context.CancelFunc{}
	}
	for id, cancel := range rt.runs {
		if !want[id] {
			cancel()
			delete(rt.runs, id)
		}
	}
	for _, id := range ids {
		if _, ok := rt.runs[id]; ok {
			continue
		}
		rctx, cancel := context.WithCancel(rt.base)
		rt.runs[id] = cancel
		go rt.watch(rctx, cancel, id)
		if rt.active == nil {
			rt.active = map[int64]int{}
		}
		rt.active[id]++
		go func(id int64) {
			defer func() {
				rt.mu.Lock()
				rt.active[id]--
				rt.mu.Unlock()
			}()
			rt.run(rctx, id)
		}(id)
	}
	return nil
}

// watch ends a run when the keeper job has not passed for the lease: this server does not lead any more.
func (rt *liveInRuntime) watch(ctx context.Context, cancel context.CancelFunc, id int64) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			rt.mu.Lock()
			stale := time.Since(rt.beat) > liveInLease
			if stale {
				delete(rt.runs, id)
			}
			rt.mu.Unlock()
			if stale {
				cancel()
				return
			}
		}
	}
}

func (rt *liveInRuntime) run(ctx context.Context, id int64) {
	for ctx.Err() == nil {
		r, err := rt.rec.Load(ctx, id)
		if err != nil {
			rt.pause(ctx, id, err)
			continue
		}
		switch r.State {
		case livetransfer.StateCopying:
			err = rt.copyPhase(ctx, r)
		case livetransfer.StateStreaming, livetransfer.StateCutover:
			if r.State == livetransfer.StateCutover && rt.levelReached(ctx, id) {
				return
			}
			err = rt.streamPhase(ctx, r)
		default:
			return
		}
		if err != nil && ctx.Err() == nil {
			rt.log.Warn("an incoming transfer stopped a pass", "transfer", id, "error", err)
			if classifyStreamError(err).endRun {
				// another run holds the transfer (a newer term): this one ends without touching the state, and the keeper starts a run again if this server still leads
				rt.endRun(id)
				return
			}
			_ = rt.rec.SetDetail(context.WithoutCancel(ctx), id, codeOf(err))
			if errors.Is(err, errStructureChanged) {
				// found before the stream opened (the digests no longer fit): the same pause as one found in the stream
				_, _ = rt.rec.Move(context.WithoutCancel(ctx), id, r.State, livetransfer.StatePaused, "structure_changed")
			}
		}
		rt.pause(ctx, id, err)
	}
}

func (rt *liveInRuntime) pause(ctx context.Context, id int64, _ error) {
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
}

// codeOf is the code of an error for the detail of a transfer: never the text of another server.
func codeOf(err error) string {
	var rm *applier.ErrRowMissing
	var limit *roleLimitError
	var target *targetError
	switch {
	case errors.As(err, &target):
		return target.detail()
	case errors.As(err, &limit):
		return limit.detail()
	case errors.As(err, &rm):
		return "row_missing"
	case errors.Is(err, errStructureChanged):
		return "structure_changed"
	case errors.Is(err, applier.ErrFenced), errors.Is(err, intransfer.ErrCopyFenced):
		return "fenced"
	case errors.Is(err, applier.ErrPlan):
		return livetransfer.CodeChangeNotCarried
	}
	return "stream_interrupted"
}

// streamVerdict is what a failure of the stream means for the transfer: a state to move to (empty: the pass is tried again), the code that is its detail, and endRun when
// another run holds the transfer.
type streamVerdict struct {
	state, code string
	endRun      bool
}

// classifyStreamError separates a failure that a new try cannot mend from one that it can. A change that the plan cannot carry (a table without a key that is updated, a key
// inserted twice, a type that cannot be written) is the same on every try: the transfer pauses with change_not_carried instead of opening the stream again and again.
func classifyStreamError(err error) streamVerdict {
	var rm *applier.ErrRowMissing
	switch {
	case errors.As(err, &rm):
		return streamVerdict{state: livetransfer.StateBroken, code: "row_missing"}
	case errors.Is(err, errStructureChanged):
		return streamVerdict{state: livetransfer.StatePaused, code: "structure_changed"}
	case errors.Is(err, applier.ErrFenced), errors.Is(err, intransfer.ErrCopyFenced):
		return streamVerdict{code: "fenced", endRun: true}
	case errors.Is(err, applier.ErrPlan):
		return streamVerdict{state: livetransfer.StatePaused, code: livetransfer.CodeChangeNotCarried}
	}
	return streamVerdict{}
}

// endRun ends the run of a transfer on this server and forgets it, so that the next pass of the keeper decides whether to start one.
func (rt *liveInRuntime) endRun(id int64) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if c, ok := rt.runs[id]; ok {
		c()
		delete(rt.runs, id)
	}
}

// failStream moves the transfer where the verdict says (only a state that the transfer is still in is left).
func (rt *liveInRuntime) failStream(ctx context.Context, r liveInRecord, err error) {
	if v := classifyStreamError(err); v.state != "" {
		_, _ = rt.krec().Move(context.WithoutCancel(ctx), r.ID, r.State, v.state, v.code)
	}
}

var errStructureChanged = errors.New("structure_changed")

// copyPhase copies the tables that are not copied, up to copyWorkers at once; when every table is copied it asks for the postcopy task.
func (rt *liveInRuntime) copyPhase(ctx context.Context, r liveInRecord) error {
	set, err := rt.settings(ctx)
	if err != nil {
		return err
	}
	priv, err := livetransfer.PrivateDatabaseName(r.identity())
	if err != nil {
		return err
	}
	// before the copy and before the postcopy is asked for: neither writes through a catalog that the cluster has left behind
	if err := rt.steps.checkTarget(ctx, r.ID, priv, false); err != nil {
		return err
	}
	var todo []liveInTable
	for _, t := range r.Tables {
		if t.State != "copied" {
			todo = append(todo, t)
		}
	}
	if len(todo) == 0 {
		// every table is copied: the postcopy makes the indexes and starts the stream (the state moves to streaming at its end)
		err := rt.postcopyAttempt(ctx, r)
		select {
		case <-ctx.Done():
		case <-time.After(15 * time.Second):
		}
		return err
	}
	workers := set.CopyWorkers
	if workers < 1 {
		workers = 1
	}
	// this pass takes the transfer: the term of the progress row rises, so a copy of an older run (a lease that overlapped) is refused at its start and rolled back before its
	// commit; the term is the fence of the copy as it is of the stream
	if err := rt.steps.door(ctx, r.ID, priv); err != nil {
		return err
	}
	term, err := rt.takeTerm(ctx, priv, r.ID)
	if err != nil {
		return err
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var first error
	for i, t := range todo {
		i, t := i, t
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return ctx.Err()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := rt.copyOne(ctx, r, priv, i+1, t, term); err != nil && ctx.Err() == nil {
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return first
}

// maxPostcopyTries is how many times the postcopy task is asked for while the state stays copying (a task that failed is asked for again after a pause); then the transfer pauses
// with postcopy_failed and the code of the error, and an administrator resumes it after the cause is mended.
const maxPostcopyTries = 5

// postcopyDetail is the detail of a transfer that gave up its postcopy: the code that the step of the indexes recorded (indexes_failed:<code>) follows postcopy_failed.
func postcopyDetail(recorded *string) string {
	code := "unknown"
	if recorded != nil {
		if c, ok := strings.CutPrefix(*recorded, indexesFailedPrefix); ok && c != "" {
			code = c
		}
	}
	return postcopyFailedPrefix + code
}

// postcopyAttempt asks for the postcopy task of a transfer whose tables are all copied. Only a task that was accepted counts as a try (while one runs the answer is busy); after
// maxPostcopyTries the transfer pauses instead of asking again for ever.
func (rt *liveInRuntime) postcopyAttempt(ctx context.Context, r liveInRecord) error {
	rt.mu.Lock()
	if rt.postcopyTries == nil {
		rt.postcopyTries = map[int64]int{}
	}
	tries := rt.postcopyTries[r.ID]
	rt.mu.Unlock()
	if tries >= maxPostcopyTries {
		cur, err := rt.krec().Get(ctx, r.ID)
		if err != nil {
			return err
		}
		if cur.State == livetransfer.StateCopying {
			if moved, err := rt.krec().Move(ctx, r.ID, livetransfer.StateCopying, livetransfer.StatePaused, postcopyDetail(cur.Detail)); err != nil {
				return err
			} else if moved {
				rt.mu.Lock()
				delete(rt.postcopyTries, r.ID)
				rt.mu.Unlock()
				rt.log.Warn("an incoming transfer gave up its postcopy", "transfer", r.ID, "tries", tries)
			}
		}
		return nil
	}
	err := rt.submit(ctx, livetransfer.KindInPostcopy, r.ID, livetransfer.TaskInput{TransferID: r.ID}, "system")
	if errors.Is(err, livetransfer.ErrBusy) {
		return nil
	}
	if err == nil {
		rt.mu.Lock()
		rt.postcopyTries[r.ID]++
		rt.mu.Unlock()
	}
	return err
}

// copyOne copies one table. A table that was being copied when the last run ended is emptied first: the snapshot of a copy belongs to its session, so a copy that
// was interrupted cannot be resumed.
func (rt *liveInRuntime) copyOne(ctx context.Context, r liveInRecord, priv string, n int, t liveInTable, term int64) (err error) {
	fail := func(code string, e error) error {
		if errors.Is(e, intransfer.ErrCopyFenced) || !rt.stillMine(ctx, priv, r.ID, term) {
			return e // a newer run owns the table now: its state is not ours to write
		}
		_ = rt.rec.SetTable(context.WithoutCancel(ctx), r.ID, t.Schema, t.Name, "failed", "", -1, code)
		return e
	}
	// every table that is not copied is emptied first, not only one that was being copied: a copy of an older run may have committed in the meantime, and rows that are there twice
	// (a table without a key) could never be told apart
	if t.State == "copying" || t.State == "failed" || t.State == "pending" {
		if err := rt.truncate(ctx, priv, r.Options.Role, t); err != nil {
			return fail("copy_cleanup_failed", rt.steps.roleLimit(ctx, priv, r.Options.Role, err))
		}
	}
	if err := rt.rec.SetTable(ctx, r.ID, t.Schema, t.Name, "copying", "", 0, ""); err != nil {
		return err
	}
	src, err := rt.src.openReplication(ctx, r.ConnectionID, r.Options.SourceDatabase)
	if err != nil {
		return fail("source_unreachable", err)
	}
	defer func() { _ = src.Close(context.WithoutCancel(ctx)) }()
	dst, err := rt.o.IncomingServiceConn(ctx, priv)
	if err != nil {
		return fail("cluster_unreachable", err)
	}
	defer func() { _ = dst.Close(context.WithoutCancel(ctx)) }()
	cols := r.Progress.Columns[t.Schema+"."+t.Name]
	if len(cols) == 0 {
		return fail("columns_unknown", errors.New("the columns of the table are not recorded"))
	}
	res, err := intransfer.CopyTable(ctx, src, dst, r.ID, n, r.Options.Role, intransfer.CopySpec{SourceSchema: t.Schema, SourceName: t.Name, TargetSchema: t.Schema, TargetName: t.Name, Columns: cols, FenceTerm: term})
	if err != nil {
		return fail("copy_failed", rt.steps.roleLimit(ctx, priv, r.Options.Role, err))
	}
	if !rt.stillMine(ctx, priv, r.ID, term) {
		return intransfer.ErrCopyFenced
	}
	return rt.rec.SetTable(ctx, r.ID, t.Schema, t.Name, "copied", res.CopyLSN.String(), res.Rows, "")
}

// takeTerm raises the term of the progress row of the transfer and returns it.
func (rt *liveInRuntime) takeTerm(ctx context.Context, priv string, id int64) (int64, error) {
	c, err := rt.o.IncomingServiceConn(ctx, priv)
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var term int64
	if err := c.QueryRow(ctx, `UPDATE kingres_transfer.progress SET term = term + 1 WHERE transfer_id = $1 RETURNING term`, id).Scan(&term); err != nil {
		return 0, fmt.Errorf("the progress row cannot be read: %w", err)
	}
	return term, nil
}

// stillMine says that the progress row still holds the term of this pass (a read error is not a loss).
func (rt *liveInRuntime) stillMine(ctx context.Context, priv string, id, term int64) bool {
	c, err := rt.o.IncomingServiceConn(context.WithoutCancel(ctx), priv)
	if err != nil {
		return true
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var cur int64
	if err := c.QueryRow(context.WithoutCancel(ctx), `SELECT term FROM kingres_transfer.progress WHERE transfer_id = $1`, id).Scan(&cur); err != nil {
		return true
	}
	return cur == term
}

func (rt *liveInRuntime) truncate(ctx context.Context, priv, role string, t liveInTable) error {
	conn, err := rt.o.IncomingRoleConn(ctx, priv, role)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "TRUNCATE "+q.String())
	return err
}

// streamPhase runs the receiver and the applier until the stream ends or fails. The term of the progress row is raised first (a new leader fences the old one).
func (rt *liveInRuntime) streamPhase(ctx context.Context, r liveInRecord) error {
	set, err := rt.settings(ctx)
	if err != nil {
		return err
	}
	priv, err := livetransfer.PrivateDatabaseName(r.identity())
	if err != nil {
		return err
	}
	if err := rt.steps.checkTarget(ctx, r.ID, priv, false); err != nil {
		return err
	}
	if err := rt.steps.door(ctx, r.ID, priv); err != nil {
		return err
	}
	coord, err := rt.o.IncomingServiceConn(ctx, priv)
	if err != nil {
		return err
	}
	defer func() { _ = coord.Close(context.WithoutCancel(ctx)) }()
	var lsnText string
	var term int64
	if err := coord.QueryRow(ctx, `UPDATE kingres_transfer.progress SET term = term + 1 WHERE transfer_id = $1 RETURNING commit_lsn::text, term`, r.ID).Scan(&lsnText, &term); err != nil {
		return fmt.Errorf("the progress row cannot be read: %w", err)
	}
	from, err := pgoutput.ParseLSN(lsnText)
	if err != nil {
		return err
	}
	// the facts of the source give the names of the types that the stream uses and the digests that a Relation message is compared with
	sc, _, err := rt.src.openSQL(ctx, r.ConnectionID, r.Options.SourceDatabase)
	if err != nil {
		return err
	}
	var want []string
	for _, t := range r.Tables {
		want = append(want, t.Schema+"."+t.Name)
	}
	_, facts, err := intransfer.ReadSourceFacts(ctx, sc, intransfer.Selection{Tables: want, Publication: r.Options.SourcePublication})
	_ = sc.Close(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	for q, d := range r.Progress.Digests {
		if tb, ok := facts.Table(q); !ok || tb.Digest != d {
			return fmt.Errorf("%w: %s", errStructureChanged, q)
		}
	}
	rc, err := rt.src.openReplication(ctx, r.ConnectionID, r.Options.SourceDatabase)
	if err != nil {
		return err
	}
	rcv := intransfer.NewReceiver(rc)
	defer func() { _ = rc.Close(context.WithoutCancel(ctx)) }()
	cmd, err := livetransfer.StartReplicationCommand(r.ID, livetransfer.LSN(from), r.publicationNames()...)
	if err != nil {
		return err
	}
	if err := rcv.Start(ctx, cmd); err != nil {
		return err
	}
	cs := pgnative.New(rcv, cce.Hello{SourceID: fmt.Sprintf("transfer-%d", r.ID)}, facts.TypeNamer())
	cs.HeartbeatEvery = time.Second
	copyAt := map[string]string{}
	for _, t := range r.Tables {
		copyAt[t.Schema+"."+t.Name] = t.CopyLSN
	}
	st := rt.statsOf(r.ID)
	ap := &applier.Applier{Planner: &applier.Planner{Tables: map[int]*applier.Table{}, BatchRows: set.ApplyBatchRows}, Store: applier.PGTransferStore{TransferID: r.ID}, Role: r.Options.Role, Term: term}
	lp := &applier.Loop{A: ap, Conn: coord, Src: cs,
		OnStructure: func(s *cce.Structure) (*applier.Table, error) {
			q := s.Table.Schema + "." + s.Table.Name
			if d, ok := r.Progress.Digests[q]; ok {
				if got := fmt.Sprintf("%x", digestOf(s)); got != d {
					return nil, fmt.Errorf("%w: %s", errStructureChanged, q)
				}
			}
			tb, ch, err := intransfer.TargetTable(ctx, coord, s, s.Table.Schema, s.Table.Name)
			if err != nil {
				return nil, err
			}
			if at := copyAt[q]; at != "" {
				l, err := pgoutput.ParseLSN(at)
				if err != nil {
					return nil, err
				}
				tb.SkipThrough = cce.LSNOrder(uint64(l))
			}
			st.mu.Lock()
			st.Paths[q] = [2]string{ch.Path.String(), ch.Reason}
			st.mu.Unlock()
			return tb, nil
		}}
	obsCtx, stopObs := context.WithCancel(ctx)
	defer stopObs()
	go rt.observe(obsCtx, r, st)
	err = lp.Run(ctx)
	switch {
	case err == nil || ctx.Err() != nil:
		return ctx.Err()
	}
	if errors.Is(err, errStructureChanged) {
		if _, tbl, ok := strings.Cut(err.Error(), ": "); ok {
			st.mu.Lock()
			st.Changed = append(st.Changed, tbl)
			st.mu.Unlock()
		}
	}
	err = rt.steps.roleLimit(ctx, priv, r.Options.Role, err)
	rt.failStream(ctx, r, err)
	return err
}

func digestOf(s *cce.Structure) [32]byte { return s.Digest() }

// observe reads the position of the source and the WAL the main slot holds, now and then, and publishes the lag. It is its own goroutine, with its own timeouts, so
// a source that does not answer stops only this reading (the report shows an old time).
func (rt *liveInRuntime) observe(ctx context.Context, r liveInRecord, st *liveInStats) {
	slot, _ := livetransfer.SourceMainSlot(r.ID)
	priv, _ := livetransfer.PrivateDatabaseName(r.identity())
	read := func() {
		rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		sc, _, err := rt.src.openSQL(rctx, r.ConnectionID, r.Options.SourceDatabase)
		if err != nil {
			return
		}
		defer func() { _ = sc.Close(context.WithoutCancel(rctx)) }()
		var flush string
		var retained *int64
		if err := sc.QueryRow(rctx, `SELECT pg_current_wal_flush_lsn()::text, (SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)::int8 FROM pg_replication_slots WHERE slot_name = $1)`, slot).Scan(&flush, &retained); err != nil {
			return
		}
		c, err := rt.o.IncomingServiceConn(rctx, priv)
		if err != nil {
			return
		}
		defer func() { _ = c.Close(context.WithoutCancel(rctx)) }()
		var lag int64
		if err := c.QueryRow(rctx, `SELECT greatest(0, pg_catalog.pg_wal_lsn_diff($1::pg_catalog.pg_lsn, commit_lsn))::int8 FROM kingres_transfer.progress WHERE transfer_id = $2`, flush, r.ID).Scan(&lag); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return
		}
		st.mu.Lock()
		st.LagBytes, st.RetainedBytes, st.At = &lag, retained, time.Now()
		st.mu.Unlock()
	}
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	read()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			read()
		}
	}
}

// levelReached says that the cutover of a transfer has stopped its stream (the state detail is the level).
func (rt *liveInRuntime) levelReached(ctx context.Context, id int64) bool {
	cur, err := rt.rec.Get(ctx, id)
	return err == nil && cur.State == livetransfer.StateCutover && cur.Detail != nil && *cur.Detail == detailLevel
}

// waitStopped asks for a pass of the reconciliation and waits until the goroutines of the transfer are gone (the applier stopped at the level).
func (rt *liveInRuntime) waitStopped(ctx context.Context, id int64, within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		if err := rt.Reconcile(ctx); err != nil {
			return err
		}
		if !rt.running(id) && !rt.live(id) {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("the stream did not stop")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (rt *liveInRuntime) running(id int64) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	_, ok := rt.runs[id]
	return ok
}

// live says that a goroutine of the stream of this transfer has not returned yet (it was told to stop and is closing its connections).
func (rt *liveInRuntime) live(id int64) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.active[id] > 0
}

// submitFinishes asks for the finish task of every transfer that is finishing (the cutover verified it); a transfer whose finish failed is asked again after a pause.
func (rt *liveInRuntime) submitFinishes(ctx context.Context) {
	ids, err := rt.rec.InStates(ctx, livetransfer.StateFinishing)
	if err != nil {
		return
	}
	for _, id := range ids {
		rt.mu.Lock()
		if rt.lastFinish == nil {
			rt.lastFinish = map[int64]time.Time{}
		}
		last := rt.lastFinish[id]
		due := time.Since(last) > 20*time.Second
		if due {
			rt.lastFinish[id] = time.Now()
		}
		rt.mu.Unlock()
		if !due {
			continue
		}
		if rt.o != nil {
			// no finish task while the servers are not as the transfer knows them: the detail says why, and the next pass looks again
			if _, priv, err := rt.steps.load(ctx, id); err != nil || rt.steps.checkTarget(ctx, id, priv, true) != nil {
				continue
			}
		}
		if err := rt.submit(ctx, livetransfer.KindInFinish, id, livetransfer.TaskInput{TransferID: id}, "system"); err != nil && !errors.Is(err, livetransfer.ErrBusy) {
			rt.log.Warn("the finish of an incoming transfer could not be started", "transfer", id, "error", codeOf(err))
		}
	}
}
