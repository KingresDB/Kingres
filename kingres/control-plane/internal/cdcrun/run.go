// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// Store is the part of the records that a running mirror uses (cdcstore.Records).
type Store interface {
	GetMirror(ctx context.Context, id int64) (cdcstore.Mirror, error)
	ListTables(ctx context.Context, id int64) ([]cdcstore.TableRecord, error)
	TableApprovals(ctx context.Context, id int64) (map[string]string, error)
	BlockTable(ctx context.Context, id int64, schema, table, code string, at []byte) error
	AddSkipped(ctx context.Context, id int64, schema, table string, n int) error
	ConsumeTruncateApproval(ctx context.Context, id int64, schema, table string) error
	MarkTableMirrored(ctx context.Context, id int64, schema, table string, at []byte) error
	BeginTableSnapshot(ctx context.Context, id int64, schema, table, method string) error
	AddRows(ctx context.Context, id int64, schema, table string, copied, applied int64) error
	// ResetRowsCopied zeroes the rows-copied counter of a table whose snapshot starts again from the first row.
	ResetRowsCopied(ctx context.Context, id int64, schema, table string) error
	SystemTransition(ctx context.Context, id int64, to cdcmirror.State, code, detail string) (cdcstore.Mirror, error)
	AppendEvent(ctx context.Context, id int64, code, table string, detail any) error
	HasEvent(ctx context.Context, id int64, code string) (bool, error)
	RecordStructure(ctx context.Context, id int64, schema, table, digest string, columns json.RawMessage) (changed bool, old string, err error)
	SetSummary(ctx context.Context, id int64, lagSeconds *float64, position string) error
}

// Runner runs one PostgreSQL mirror until its context ends, the mirror leaves the running states, or an error that a restart cannot cure.
type Runner struct {
	Store    Store
	MirrorID int64
	// Dial opens the connections to the source (the native PostgreSQL reader).
	Dial cdcnative.Dialer
	// Open, when set, opens the source of a kind that the runner process reads (the Debezium kinds) instead of the native reader.
	Open func(ctx context.Context, a OpenArgs) (*Opened, error)
	// Target opens a session on the target database as the service role (the applier writes through it with SET ROLE to the applier role of the mirror).
	Target func(ctx context.Context) (*pgx.Conn, error)
	Log    *slog.Logger
	// ChunkRows and HeartbeatEvery are the settings of the snapshot and the idle heartbeat (0: the defaults).
	ChunkRows      int
	HeartbeatEvery time.Duration
	// MaxTxns and MaxWait shape the groups of the applier loop (0: its defaults).
	MaxTxns int
	MaxWait time.Duration
	// Metrics, when set, is told the lag in bytes after every group.
	Metrics *Metrics
	// OnCutoverViolation is called when the applier meets a foreign key violation while the mirror is in a cutover; it drops the foreign keys of the cutover.
	OnCutoverViolation func(ctx context.Context, mirrorID int64) error
	// Activity, when set, is told every item the stream delivers (the cutover's proof of the level reads it).
	Activity *Activity
	// MaxInflightEvents bounds how far the reading side runs ahead of the commits (0: 40000 events).
	MaxInflightEvents int
	// BatchRows is cdc.applyBatchRows (rows of one statement of the plan, 0: 1000) and MaxTps is cdc.applyMaxTps (source transactions a second, 0: no limit).
	BatchRows, MaxTps int
	// StructurePoll is cdc.structurePollSeconds (0: DefaultStructurePoll): the interval at which a PostgreSQL source's catalog is read for a changed structure.
	StructurePoll time.Duration
	flight        *Inflight
}

// ErrRestart asks the supervisor to start the run again at once (a table was blocked and the mirror goes on without it).
var ErrRestart = errors.New("cdcrun: restart")

// state is the live view of the tables that the gate and the effects share.
type state struct {
	mu        sync.Mutex
	m         cdcstore.Mirror
	tables    map[string]*entry   // by source name
	approvals map[string]approval // table -> the position the approval was recorded at
}

// approval is the position of a blocked table's transaction: the order, and for the kinds that have GTIDs the GTID text too. The order of such a kind is a counter that a new
// session of the reader hands out again (cdcrun.StreamOrder), so the transaction that comes again after a resume has another order and the same GTID.
type approval struct {
	order []byte
	gtid  string
}

type entry struct {
	rec cdcstore.TableRecord
}

func srcName(r cdcstore.TableRecord) string { return r.SourceSchema + "." + r.SourceTable }

// Get implements Tables.
func (s *state) Get(name string) (cdcmirror.Table, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.tables[name]
	if !ok {
		return cdcmirror.Table{}, false
	}
	return cdcmirror.Table{Name: name, State: cdcmirror.TableState(e.rec.State), OnTruncate: cdcmirror.OnTruncate(strings.Replace(e.rec.OnTruncate, "inherit", "", 1)), SkippedEvents: e.rec.SkippedEvents}, true
}

// Approved implements Tables.
func (s *state) Approved(name string, at cce.Position) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.approvals[name]
	if !ok {
		return false
	}
	if o.gtid != "" && at.GTID != "" {
		return o.gtid == at.GTID
	}
	return string(o.order) == string(at.Order)
}

func (s *state) settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Settings{OnTruncate: cdcmirror.OnTruncate(s.m.OnTruncate), OnBlocked: cdcmirror.OnBlocked(s.m.OnBlockedTable)}
}

func (s *state) set(name, st, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.tables[name]; e != nil {
		e.rec.State, e.rec.BlockedCode = st, code
	}
}

func (r *Runner) refresh(ctx context.Context, s *state) error {
	m, err := r.Store.GetMirror(ctx, r.MirrorID)
	if err != nil {
		return err
	}
	recs, err := r.Store.ListTables(ctx, r.MirrorID)
	if err != nil {
		return err
	}
	ap, err := r.Store.TableApprovals(ctx, r.MirrorID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m = m
	s.tables = map[string]*entry{}
	for _, rec := range recs {
		s.tables[srcName(rec)] = &entry{rec: rec}
	}
	s.approvals = map[string]approval{}
	for n, txt := range ap {
		var pj struct {
			Order []byte `json:"order"`
			GTID  string `json:"gtid"`
		}
		if json.Unmarshal([]byte(txt), &pj) == nil && (len(pj.Order) > 0 || pj.GTID != "") {
			s.approvals[n] = approval{order: pj.Order, gtid: pj.GTID}
		}
	}
	return nil
}

type effects struct {
	copying map[string]bool
	r       *Runner
	s       *state
	restart func(table string)
	sw      *Switcher
}

func split(name string) (string, string) {
	i := strings.LastIndex(name, ".")
	return name[:i], name[i+1:]
}

func (e *effects) Block(ctx context.Context, table, code string, at cce.Position) error {
	sc, tb := split(table)
	if err := e.r.Store.BlockTable(ctx, e.r.MirrorID, sc, tb, code, []byte(cdcnative.EncodePosition(at))); err != nil {
		return err
	}
	e.s.set(table, "blocked", code)
	return nil
}
func (e *effects) CountSkipped(ctx context.Context, table string, n int) error {
	sc, tb := split(table)
	return e.r.Store.AddSkipped(ctx, e.r.MirrorID, sc, tb, n)
}
func (e *effects) ConsumeApproval(ctx context.Context, table string) error {
	sc, tb := split(table)
	if err := e.r.Store.ConsumeTruncateApproval(ctx, e.r.MirrorID, sc, tb); err != nil {
		return err
	}
	e.s.mu.Lock()
	delete(e.s.approvals, table)
	e.s.mu.Unlock()
	e.s.set(table, "mirrored", "")
	return nil
}
func (e *effects) Journal(ctx context.Context, code, table string, detail any) error {
	return e.r.Store.AppendEvent(ctx, e.r.MirrorID, code, table, detail)
}
func (e *effects) RestartSnapshot(ctx context.Context, table string) error {
	sc, tb := split(table)
	if e.r.Open != nil {
		// the connector of these kinds reads a table again only with a new start of the mirror: a table whose copy is half made when a truncate arrives is blocked, and the mirror
		// pauses before the transaction; it is copied again by a re-snapshot after the stop (review of phase 25 L3)
		if err := e.r.Store.BlockTable(ctx, e.r.MirrorID, sc, tb, "truncate_seen", []byte(`{}`)); err != nil {
			return err
		}
		e.s.set(table, "blocked", "truncate_seen")
		return &PauseError{Table: table, Code: "truncate_seen"}
	}
	if err := e.r.Store.BeginTableSnapshot(ctx, e.r.MirrorID, sc, tb, "incremental"); err != nil {
		return err
	}
	e.s.set(table, "snapshotting", "")
	e.copying[table] = true
	e.sw.Forget(table)
	if e.restart != nil {
		e.restart(table)
	}
	return nil
}

func lenient(state string) bool { return state == "pending" || state == "snapshotting" }

// Run applies the stream of the source to the target until it must stop. A nil return means the context ended or the mirror left the running states; the supervisor decides
// about every other return.
func (r *Runner) Run(parent context.Context) (retErr error) {
	ctx, cancelRun := context.WithCancelCause(parent)
	defer cancelRun(nil)
	defer func() {
		// a table was set snapshotting while the run goes (cdc.snapshot.table): the run ends and starts again with the new copy list
		if errors.Is(context.Cause(ctx), ErrRestart) && parent.Err() == nil && retErr == nil {
			retErr = ErrRestart
		}
	}()
	st := &state{}
	if err := r.refresh(ctx, st); err != nil {
		return err
	}
	if !running(st.m.State) {
		return nil
	}
	tc, err := r.Target(ctx)
	if err != nil {
		return fmt.Errorf("cdcrun: the target session: %w", err)
	}
	defer tc.Close(context.Background())
	var posText string
	var curText *string
	if err := tc.QueryRow(ctx, `SELECT position::text, snapshot_cursors::text FROM kingres_mirror.progress WHERE mirror_id = $1`, r.MirrorID).Scan(&posText, &curText); err != nil {
		return fmt.Errorf("cdcrun: the progress row: %w", err)
	}
	start, err := cdcnative.DecodePosition(posText)
	if err != nil {
		return err
	}
	// a new run raises the term of the progress row before it applies anything (rule C3): an applier of an earlier run, or of a leader that was split off, then meets a term above
	// its own and is fenced (review of phase 25 M5)
	var term int64
	if err := tc.QueryRow(ctx, RaiseTermSQL, r.MirrorID).Scan(&term); err != nil {
		return fmt.Errorf("cdcrun: raising the term of the progress row: %w", err)
	}
	var resume cdcnative.Cursors
	if curText != nil {
		if resume, err = cdcnative.ParseCursors([]byte(*curText)); err != nil {
			return err
		}
	}
	if err := r.rereadFromEmptyToken(ctx, st, start); err != nil {
		return err
	}
	var all, copy []string
	copying := map[string]bool{}
	for n, e := range st.tables {
		switch e.rec.State {
		case "excluded", "released":
		default:
			all = append(all, n)
		}
		if lenient(e.rec.State) {
			copy = append(copy, n)
			copying[n] = true
		}
	}
	if r.Open == nil {
		if fresh := freshCopies(st, copy); len(fresh) > 0 {
			if err := r.emptyTables(ctx, tc, st, fresh); err != nil {
				return err
			}
			resume.Forget(fresh...)
		}
	}
	log := &cdcnative.CursorLog{}
	var op *Opened
	if r.Open != nil {
		op, err = r.Open(ctx, OpenArgs{Mirror: st.m, Start: start, Tables: all, Copy: copy, Reset: func(ctx context.Context, names []string) error { return r.resetCopies(ctx, tc, st, names) }})
	} else {
		var sess *cdcnative.Session
		if sess, err = cdcnative.Open(ctx, r.Dial, cdcnative.SessionOptions{MirrorID: r.MirrorID, Tables: all, Copy: copy, Start: start, Resume: resume, ChunkRows: r.ChunkRows,
			HeartbeatEvery: r.HeartbeatEvery, Log: log}); err == nil {
			op = nativeOpened(sess)
			if len(sess.InsertsOnly) > 0 {
				r.journalLeftOut(ctx, sess.InsertsOnly)
			}
			if len(sess.NotCarried) > 0 {
				// a mirror that an older release started, or one that the person acknowledged: said again at each start, so that nobody takes the NULLs for data
				r.Log.Warn("the values of generated columns are not carried", "mirror", r.MirrorID, "columns", sess.NotCarried)
				_ = r.Store.AppendEvent(ctx, r.MirrorID, "generated_columns_not_carried", "", map[string]any{"columns": sess.NotCarried})
			}
		}
	}
	if err != nil {
		return r.classifyOpen(ctx, st, err)
	}
	defer op.Close()
	if r.Open == nil && r.Dial.Query != nil {
		go r.pollStructure(ctx, st, r.StructurePoll)
	}
	sw := &Switcher{Mark: func(ctx context.Context, name string, at cce.Position) error {
		sc, tb := split(name)
		if err := r.Store.MarkTableMirrored(ctx, r.MirrorID, sc, tb, []byte(cdcnative.EncodePosition(at))); err != nil {
			return err
		}
		st.set(name, "mirrored", "")
		return nil
	}}
	op.SetHooks(sw.SnapshotComplete, func(table string, rows int) {
		if rows > 0 {
			sc, tb := split(table)
			_ = r.Store.AddRows(ctx, r.MirrorID, sc, tb, int64(rows), 0)
		}
	})
	fx := &effects{copying: copying, r: r, s: st, restart: op.Restart, sw: sw}
	gate := &Gate{In: op.Source, Settings: st.settings, Tables: st, Effects: fx}
	store := cdcnative.MirrorStore{MirrorID: r.MirrorID, RestoreEpoch: st.m.RestoreEpoch, Log: log}
	ap := &applier.Applier{Planner: &applier.Planner{Tables: map[int]*applier.Table{}, BatchRows: r.BatchRows}, Store: store, Role: cdcguard.ApplyRole(r.MirrorID), Term: term}
	var lastRefresh time.Time
	sum := &summarizer{store: r.Store, id: r.MirrorID, now: time.Now}
	thr := &throttle{tps: r.MaxTps, now: time.Now}
	var loopSrc cce.Source = gate
	r.flight = &Inflight{Max: r.MaxInflightEvents}
	act := r.Activity
	if act == nil {
		act = NewActivity(time.Now())
	}
	loopSrc = &activitySource{Source: gate, A: act, F: r.flight}
	if ah, ok := op.Source.(interface{ SetAlive(func(time.Time)) }); ok {
		// the runner's own life sign (every 5 s) is a beat of the stream: a source with no heartbeat (Db2) and no change is alive all the same
		ah.SetAlive(act.Beat)
	}
	lp := &applier.Loop{A: ap, Conn: tc, Src: loopSrc, MaxTxns: r.MaxTxns, MaxWait: r.MaxWait,
		OnStructure: func(s *cce.Structure) (*applier.Table, error) {
			name := s.Table.String()
			st.mu.Lock()
			e := st.tables[name]
			st.mu.Unlock()
			if e == nil {
				return nil, nil // a table that is not the mirror's: the gate drops its events; the plan has no table for it
			}
			if e.rec.State == "blocked" && e.rec.BlockedCode == "structure_changed" {
				return nil, nil // its events are skipped or pause the mirror at the gate; the changed structure is not planned. A table blocked by a truncate is planned: the truncate that releases it comes with the stream
			}
			if skip, err := r.checkStructure(ctx, st, name, s); err != nil || skip {
				return nil, err
			}
			tb, _, err := intransfer.TargetTable(ctx, tc, s, e.rec.TargetSchema, e.rec.TargetTable)
			if err != nil {
				return nil, err
			}
			tb.Lenient = lenient(e.rec.State)
			sw.Register(name, tb)
			return tb, nil
		},
		OnGroup: func(res applier.Result) {
			if res.SkippedData > 0 {
				r.Log.Warn("transactions with events were covered by the progress and not applied again", "mirror", r.MirrorID, "count", res.SkippedData, "txns", res.SkippedIDs, "order", hex.EncodeToString(res.Progress.Position.Order))
			}
			if err := sum.committed(ctx, res); err != nil {
				r.Log.Warn("the summary of the mirror could not be written", "mirror", r.MirrorID, "error", err)
			}
			thr.after(ctx, res.Applied)
			if r.Metrics != nil {
				r.Metrics.Applied(r.MirrorID, res)
			}
			r.flight.Committed(res.Progress.Position.Order)
			for n, k := range gate.TakeApplied() {
				sc, tb := split(n)
				_ = r.Store.AddRows(ctx, r.MirrorID, sc, tb, 0, k)
			}
			marked, err := sw.Committed(ctx, res.Progress.Position)
			if err != nil {
				r.Log.Warn("a table could not be recorded as mirrored", "mirror", r.MirrorID, "error", err)
			}
			if len(marked) > 0 || time.Since(lastRefresh) > time.Second { // a table that became mirrored moves the mirror to streaming now, not at the next group
				lastRefresh = time.Now()
				if err := r.refresh(ctx, st); err == nil {
					r.afterGroup(ctx, st)
					st.mu.Lock()
					for n, e := range st.tables {
						if e.rec.State == "snapshotting" && !copying[n] {
							cancelRun(ErrRestart)
						}
					}
					st.mu.Unlock()
				}
			}
		}}
	return r.settle(ctx, st, lp.Run(ctx))
}

// settle turns the end of the applier loop into what the supervisor does next: nil when the run decided (the record says what happens next), ErrRestart or another error for a
// restart. A failure that no restart cures moves the mirror to the state it means, with its code (rule C11 and the table of failures of the design), and ends the run.
func (r *Runner) settle(ctx context.Context, st *state, err error) error {
	switch {
	case err == nil || errors.Is(err, context.Canceled):
		return nil
	}
	if p, ok := IsPause(err); ok {
		_, terr := r.Store.SystemTransition(ctx, r.MirrorID, cdcmirror.Paused, "table_blocked", p.Table+" "+p.Code)
		if terr != nil {
			return terr
		}
		return nil
	}
	if tbl, code, ok := Anomaly(err); ok {
		_ = r.Store.AppendEvent(ctx, r.MirrorID, "anomaly", tbl, map[string]string{"code": code, "error": clip(err.Error())})
		return r.onAnomaly(ctx, st, tbl, code)
	}
	var nk *cdcnative.NoKeyError
	if errors.As(err, &nk) {
		return r.blockNoKey(ctx, st, nk.Table)
	}
	var ee *cdcnative.ErrRestoreEpoch
	if errors.As(err, &ee) {
		_, _ = r.Store.SystemTransition(ctx, r.MirrorID, cdcmirror.Broken, "restore_epoch_changed", coded("restore_epoch_changed", ee.Error()))
		return nil
	}
	if errors.Is(err, applier.ErrFenced) {
		return nil // a newer leader holds the mirror
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23503" && r.OnCutoverViolation != nil {
		st.mu.Lock()
		cur := st.m.State
		st.mu.Unlock()
		if cur == "cutover" {
			// a writer above the level met a foreign key that the cutover made: the keys go, the run starts again, the finish refuses the writer's transaction (review M7)
			if herr := r.OnCutoverViolation(ctx, r.MirrorID); herr != nil {
				return herr
			}
			return ErrRestart
		}
	}
	if v, ok := Classify(err); ok {
		return r.stop(ctx, st, v)
	}
	return err
}

// CodeRowTooLarge is the code of a mirror that the runner stopped because one row does not fit in a frame (review M4).
const CodeRowTooLarge = "row_too_large"

// RunnerProblem recognizes a failure of the runner that a retry cannot cure and says how the administrator cures it: the mirror is paused with the code and the text instead
// of being started again in a loop. The runner names the table and the largest column in its message.
func RunnerProblem(err error) (code, detail string, ok bool) {
	var fe *cdcframe.Error
	if !errors.As(err, &fe) || fe.Code != CodeRowTooLarge {
		return "", "", false
	}
	return CodeRowTooLarge, clip(fe.Message + " (raise cdc.frameMaxBytes, at most 64 MiB, and the frame bound of the runner's own unit, or exclude the column from the mirror, then resume)"), true
}

func running(state string) bool {
	switch state {
	case "snapshotting", "streaming", "degraded", "cutover": // the stream goes on during a cutover: the level is proved on it
		return true
	}
	return false
}

// afterGroup moves the mirror between snapshotting, streaming and degraded as its tables change (section 6).
func (r *Runner) afterGroup(ctx context.Context, s *state) {
	s.mu.Lock()
	m := s.m
	var ts []cdcmirror.Table
	for n, e := range s.tables {
		ts = append(ts, cdcmirror.Table{Name: n, State: cdcmirror.TableState(e.rec.State)})
	}
	s.mu.Unlock()
	want := cdcmirror.MirrorStateAfterTables(cdcmirror.OnBlocked(m.OnBlockedTable), ts)
	if string(want) != m.State && running(m.State) && m.State != "cutover" {
		if _, err := r.Store.SystemTransition(ctx, r.MirrorID, want, "tables_changed", ""); err != nil {
			r.Log.Warn("the state of the mirror could not be moved", "mirror", r.MirrorID, "error", err)
		}
	}
}

// onAnomaly blocks the table an anomaly names (the gate then pauses the mirror, or skips its events under onBlockedTable = skip) and restarts the run; an anomaly that names
// no table pauses the mirror with its code.
func (r *Runner) onAnomaly(ctx context.Context, s *state, table, code string) error {
	if table == "" {
		_, err := r.Store.SystemTransition(ctx, r.MirrorID, cdcmirror.Paused, code, coded(code, ""))
		return err
	}
	sc, tb := split(table)
	if err := r.Store.BlockTable(ctx, r.MirrorID, sc, tb, code, []byte(`{}`)); err != nil {
		return err
	}
	if cdcmirror.OnBlocked(s.settings().OnBlocked) == cdcmirror.BlockedSkip {
		return ErrRestart
	}
	_, err := r.Store.SystemTransition(ctx, r.MirrorID, cdcmirror.Paused, "table_blocked", table+" "+code)
	return err
}

// codeLeftOut is the journal code of the tables whose updates and deletes are not mirrored.
const codeLeftOut = "updates_deletes_left_out"

// journalLeftOut says once for a mirror that the updates and deletes of its tables without a primary key are left out: a mirror that 0.6.0 started said nothing.
func (r *Runner) journalLeftOut(ctx context.Context, tables []string) {
	r.Log.Warn("updates and deletes of tables without a primary key are not mirrored", "mirror", r.MirrorID, "tables", tables)
	if has, err := r.Store.HasEvent(ctx, r.MirrorID, codeLeftOut); err != nil || has {
		return
	}
	_ = r.Store.AppendEvent(ctx, r.MirrorID, codeLeftOut, "", map[string]any{"tables": tables,
		"text": "These tables have no primary key: their inserts are mirrored, and their UPDATE and DELETE are left out of the target."})
}

// CodeNoKey is the code of a table that cannot be copied because it has no key (a mirror that an older release started; the preflight refuses such a table now).
const CodeNoKey = "tables_without_key"

// blockNoKey blocks a table without a key: no restart can copy it, so the run must not repeat for ever. The mirror pauses (or goes on without the table under
// onBlockedTable = skip); the table can be excluded, and the mirror can be stopped and removed.
func (r *Runner) blockNoKey(ctx context.Context, st *state, table string) error {
	_ = r.Store.AppendEvent(ctx, r.MirrorID, CodeNoKey, table, map[string]string{"error": "The table " + table + " has no key that the copy can use (no primary key, or a deferrable one), so it cannot be copied. Exclude the table and resume the mirror, " +
		"or stop the mirror, add a primary key at the source and start a new mirror."})
	return r.onAnomaly(ctx, st, table, CodeNoKey)
}

// classifyOpen turns the failure of the start into the state it means: a slot that is gone is position_lost (C11), a code of the runner or a refusal of the target is its verdict;
// anything else is returned for a retry.
func (r *Runner) classifyOpen(ctx context.Context, st *state, err error) error {
	var nk *cdcnative.NoKeyError
	if errors.As(err, &nk) {
		return r.blockNoKey(ctx, st, nk.Table)
	}
	if v, ok := Classify(err); ok {
		return r.stop(ctx, st, v)
	}
	return err
}

// slotGone says whether the error is the PostgreSQL text of a replication slot that no longer exists or no longer holds the log (rule C11).
func slotGone(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "replication slot") && (strings.Contains(msg, "does not exist") || strings.Contains(msg, "invalidated") || strings.Contains(msg, "can no longer get changes"))
}

// emptyTables empties the target tables of the named source tables as the applier role (the guard refuses everyone else).
func (r *Runner) emptyTables(ctx context.Context, tc *pgx.Conn, s *state, names []string) error {
	role, err := sqlx.NewIdent(cdcguard.ApplyRole(r.MirrorID))
	if err != nil {
		return err
	}
	for _, n := range names {
		s.mu.Lock()
		e := s.tables[n]
		s.mu.Unlock()
		if e == nil {
			continue
		}
		q, err := sqlx.QualifiedIdent(e.rec.TargetSchema, e.rec.TargetTable)
		if err != nil {
			return err
		}
		for _, stmt := range []string{"SET ROLE " + role.String(), "TRUNCATE " + q.String(), "RESET ROLE"} {
			if _, err := tc.Exec(ctx, stmt); err != nil {
				_, _ = tc.Exec(context.WithoutCancel(ctx), "RESET ROLE")
				return fmt.Errorf("emptying %s: %w", n, err)
			}
		}
	}
	return nil
}

// rereadFromEmptyToken sets every mirrored table of a kind that the runner process reads back to snapshotting when the progress row has no token. Without a token the connector
// reads every table again, so a table that was marked mirrored before (an older version marked it at its last snapshot row) would take the rows as strict statements and keep
// the rows that were deleted at the source meanwhile; as a snapshotting table it is emptied with the others and copied again (review of phase 25, H3).
func (r *Runner) rereadFromEmptyToken(ctx context.Context, s *state, start cce.Position) error {
	if r.Open == nil || len(start.Token) > 0 {
		return nil
	}
	s.mu.Lock()
	var names []string
	for n, e := range s.tables {
		if e.rec.State == "mirrored" {
			names = append(names, n)
		}
	}
	s.mu.Unlock()
	sort.Strings(names)
	for _, n := range names {
		sc, tb := split(n)
		if err := r.Store.BeginTableSnapshot(ctx, r.MirrorID, sc, tb, "initial"); err != nil {
			return err
		}
		s.set(n, "snapshotting", "")
	}
	return nil
}

// freshCopies are the tables that the native reader is to copy from their first row: a table with no row copied (a first start, or a table that was set snapshotting again by
// cdc.snapshot.table) may hold rows of the stream or of an earlier copy, which the copy that begins now covers. They are emptied, and their cursors forgotten, before the applier
// applies anything of this run, so the statements of the stream never meet a table that is emptied under them (review of phase 25 M2).
func freshCopies(s *state, copy []string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, n := range copy {
		if e := s.tables[n]; e != nil && e.rec.RowsCopied == 0 {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// RaiseTermSQL raises the term of the progress row of a mirror by one and returns it, as the service role.
const RaiseTermSQL = `UPDATE kingres_mirror.progress SET term = term + 1, updated_at = now() WHERE mirror_id = $1 RETURNING term`

// resetCopies empties the target tables of a snapshot that begins again from the first row and sets their rows-copied counters to zero, so that the attempts that failed before
// it are not counted twice.
func (r *Runner) resetCopies(ctx context.Context, tc *pgx.Conn, s *state, names []string) error {
	if err := r.emptyTables(ctx, tc, s, names); err != nil {
		return err
	}
	z := r.Store
	for _, n := range names {
		sc, tb := split(n)
		if err := z.ResetRowsCopied(ctx, r.MirrorID, sc, tb); err != nil {
			return err
		}
	}
	return nil
}
