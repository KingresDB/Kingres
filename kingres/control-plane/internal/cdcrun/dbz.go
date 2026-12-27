// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// The reading side of the Debezium kinds (design section 8): the runner process is a JVM that the keeper starts by connecting to the socket of the package, and
// cdcframe.Client is the cce.Source that talks to it. This file adapts that source to the run loop of this package (the snapshot, the positions that the connector gives a
// snapshot, the answer to the level of a cutover).

// SnapshotOrder is the order that stands for the snapshot of a kind that has orders. The connector gives a snapshot no position of its own: the rows are the state at the point
// where the stream starts, and the first transaction of the stream is above it. The applier needs an order that rises with every group (a transaction that is not above the
// committed order is a replay and is dropped), so the snapshot's transactions get an order below every real one of the kind: zero bytes but the last eight, which count the
// transactions. For the kinds whose real order is a number that a new database can still have below the count (an Oracle SCN, a SQL Server or Db2 commit LSN) the order is one
// byte longer, the first byte 0 for the snapshot and 1 for the stream (MarkOrder), so no real order, however small, is below a snapshot order (review of phase 25, M4). For
// MySQL and MariaDB a real order has a non-zero byte in its first four (a binlog file number), or is a StreamOrder.
func SnapshotOrder(kind cce.Kind, n uint64) []byte {
	w := 12
	switch kind {
	case cce.KindSQLServer:
		w = 11
	case cce.KindDB2:
		w = 17
	case cce.KindOracle:
		w = 9
	}
	b := make([]byte, w)
	binary.BigEndian.PutUint64(b[w-8:], n)
	return b
}

// positionalKind says whether the order of the kind is the source's own number (SCN or commit LSN), carried with the leading byte of MarkOrder.
func positionalKind(kind cce.Kind) bool {
	return kind == cce.KindOracle || kind == cce.KindDB2 || kind == cce.KindSQLServer
}

// realOrderWidth is the width of the order that the runner's positions carry for a positional kind.
func realOrderWidth(kind cce.Kind) int {
	switch kind {
	case cce.KindSQLServer:
		return 10
	case cce.KindDB2:
		return 16
	}
	return 8
}

// MarkOrder gives an order of the stream of a positional kind the leading byte 1, so that it is above every snapshot order. An order that is not of the width of the kind
// (it is marked already, or it is empty) is returned as it is.
func MarkOrder(kind cce.Kind, order []byte) []byte {
	if !positionalKind(kind) || len(order) != realOrderWidth(kind) {
		return order
	}
	return append([]byte{1}, order...)
}

// StreamOrder is the order of a transaction or heartbeat of the stream of a kind whose positions have none of their own (MySQL with GTID, MariaDB): the first four bytes are
// 0 0 0 1, so it is above every snapshot order, and the last eight count the items. The order only fences the progress row and orders the applier's groups; whether a
// transaction was applied already is decided by the executed GTID set (cce.Covered).
func StreamOrder(kind cce.Kind, n uint64) []byte {
	b := SnapshotOrder(kind, n)
	b[len(b)-9] = 1
	return b
}

// orderCounter reads the counter of an order made by SnapshotOrder or StreamOrder: the number, and whether it is a stream order.
func orderCounter(o []byte) (n uint64, stream, ok bool) {
	if len(o) < 9 {
		return 0, false, false
	}
	for _, c := range o[:len(o)-9] {
		if c != 0 {
			return 0, false, false
		}
	}
	if o[len(o)-9] > 1 {
		return 0, false, false
	}
	return binary.BigEndian.Uint64(o[len(o)-8:]), o[len(o)-9] == 1, true
}

// DebeziumConfig is what the opener needs from the process around it.
type DebeziumConfig struct {
	// Dial opens a connection to the runner (a unix socket); the process on the other end is the runner of one mirror.
	Dial func(ctx context.Context) (io.ReadWriteCloser, error)
	// Start builds the Start frame of a mirror: its kind, the properties of the closed list (the password in them is in memory only), the tables and the token to resume
	// from (nil for the first start).
	Start func(ctx context.Context, m cdcstore.Mirror, tables []string, token []byte) (cdcframe.StartFrame, error)
	// SpoolDir is the directory of the disk spool of a mirror ("" turns the spool off); SpoolQuota the bound of the receiver in bytes (0: the default).
	SpoolDir   func(mirrorID int64) string
	SpoolQuota int64
	// FrameMax, when set, gives cdc.frameMaxBytes at the time of each open (0: the default of the client).
	FrameMax func(ctx context.Context) int
	// SpoolLimits, when set, gives the quota and the memory bound of the spool at the time of each open (the cluster settings liveTransfer.spoolQuotaBytes and
	// liveTransfer.spoolMemBytes); 0 keeps the value above or the default.
	SpoolLimits func(ctx context.Context) (quota, mem int64)
	Log         *slog.Logger
	// Journal, when set, writes an event of a mirror (something the runner did to the data).
	Journal func(ctx context.Context, mirrorID int64, code, table string, detail any) error
}

// Debezium opens the sources of the Debezium kinds and keeps the live session of each mirror, for the proof of the level.
type Debezium struct {
	Config DebeziumConfig

	mu       sync.Mutex
	sessions map[int64]*DbzSession
}

// Session is the live session of a mirror, or nil when none is open.
func (d *Debezium) Session(mirrorID int64) *DbzSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sessions[mirrorID]
}

// Open implements the Open of Runner.
func (d *Debezium) Open(ctx context.Context, a OpenArgs) (*Opened, error) {
	if len(a.Start.Token) == 0 && len(a.Copy) > 0 && a.Reset != nil {
		// a start that never reached the stream (a first start, or a crash during the snapshot): the connector reads every table again, so the target begins empty
		if err := a.Reset(ctx, a.Copy); err != nil {
			return nil, fmt.Errorf("emptying the tables before the snapshot: %w", err)
		}
	}
	sf, err := d.Config.Start(ctx, a.Mirror, a.Tables, a.Start.Token)
	if err != nil {
		return nil, err
	}
	conn, err := d.Config.Dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("the runner of the change data capture package cannot be reached: %w", err)
	}
	s := &DbzSession{mirror: a.Mirror.ID, nameCase: a.Mirror.NameCase, kind: sf.Kind, levels: map[string]chan levelAnswer{}, copying: map[string]bool{}, journal: d.Config.Journal, log: d.Config.Log}
	for _, t := range a.Copy {
		s.copying[t] = true
	}
	opts := cdcframe.Options{Start: &sf, Handler: s.handle}
	if d.Config.SpoolDir != nil {
		if dir := d.Config.SpoolDir(a.Mirror.ID); dir != "" {
			_ = cdcframe.CleanSpool(dir)
			opts.SpoolDir = dir
		}
	}
	opts.SpoolQuota = d.Config.SpoolQuota
	if d.Config.FrameMax != nil {
		opts.MaxFrame = d.Config.FrameMax(ctx)
	}
	if d.Config.SpoolLimits != nil {
		if q, m := d.Config.SpoolLimits(ctx); q > 0 || m > 0 {
			if q > 0 {
				opts.SpoolQuota = q
			}
			opts.SpoolMemBytes = m
		}
	}
	cli, err := cdcframe.Open(ctx, conn, opts)
	if err != nil {
		return nil, err
	}
	s.cli = cli
	s.next, s.streamNext = 1, 1
	if n, stream, ok := orderCounter(a.Start.Order); ok {
		// the counters go on above the committed order: a snapshot that is read again after a crash must not be taken for a replay
		if stream {
			s.streamNext = n + 1
		} else {
			s.next = n + 1
		}
	}
	s.start = a.Start
	d.mu.Lock()
	if d.sessions == nil {
		d.sessions = map[int64]*DbzSession{}
	}
	d.sessions[a.Mirror.ID] = s
	d.mu.Unlock()
	return &Opened{
		Source: s,
		SetHooks: func(onComplete func(string, cce.Position), onChunk func(string, int)) {
			s.onComplete, s.onChunk = onComplete, onChunk
		},
		Restart: func(table string) {
			if d.Config.Log != nil {
				d.Config.Log.Warn("a table of a mirror of this kind is read again only by a new start of the mirror", "mirror", a.Mirror.ID, "table", table)
			}
		},
		Closer: func() error {
			d.mu.Lock()
			if d.sessions[a.Mirror.ID] == s {
				delete(d.sessions, a.Mirror.ID)
			}
			d.mu.Unlock()
			return s.cli.Close()
		},
	}, nil
}

// journalRetry is the pause before an event of a mirror is written again.
var journalRetry = 5 * time.Second

func (s *DbzSession) writeJournal(v *cdcframe.Journal) {
	var err error
	for attempt := 0; attempt < 6; attempt++ {
		if attempt > 0 {
			time.Sleep(journalRetry)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err = s.journal(ctx, s.mirror, v.Code, v.Table, map[string]any{"column": v.Column, "written": "0001-01-01"})
		cancel()
		if err == nil {
			return
		}
	}
	if s.log != nil {
		s.log.Warn("an event of a mirror could not be written", "mirror", s.mirror, "code", v.Code, "table", v.Table, "column", v.Column, "error", err.Error())
	}
}

type levelAnswer struct {
	readPosition string
	unprovable   bool
	reason       string
}

// DbzSession is one open session with a runner. It is the cce.Source of the run loop: it passes the items of the client and corrects what the connector leaves out of the
// position of a snapshot.
type DbzSession struct {
	cli      *cdcframe.Client
	mirror   int64
	kind     cce.Kind
	start    cce.Position
	nameCase string // the mirror's nameCase: the target names of the columns of the kinds that fold

	mu         sync.Mutex
	levels     map[string]chan levelAnswer
	copying    map[string]bool    // tables whose snapshot is not complete yet
	next       uint64             // the next snapshot order
	streamNext uint64             // the next order of a stream item that has none of its own (GTID kinds)
	conv       map[int]*tableConv // by structure id
	lastOrder  []byte             // the order of the last transaction or heartbeat handed to the applier
	lastSnap   cce.Position
	snapOver   bool
	complete   []string // tables whose last snapshot row was seen, reported when the stream starts
	onComplete func(table string, at cce.Position)
	onChunk    func(table string, rows int)
	onAlive    func(time.Time)
	journal    func(context.Context, int64, string, string, any) error
	log        *slog.Logger
}

// SetAlive sets the function that is called at every life sign of the runner (the cutover's proof that the stream is alive).
func (s *DbzSession) SetAlive(f func(time.Time)) {
	s.mu.Lock()
	s.onAlive = f
	s.mu.Unlock()
}

var _ cce.Source = (*DbzSession)(nil)

func (s *DbzSession) handle(f cdcframe.Frame) {
	switch v := f.(type) {
	case *cdcframe.Journal:
		if s.journal == nil {
			return
		}
		// beside the frame reader, which must not wait for the metadata database; the runner sends it once, so it is tried again here
		go s.writeJournal(v)
	case *cdcframe.LevelReached:
		s.answer(v.Nonce, levelAnswer{readPosition: v.ReadPosition})
	case *cdcframe.LevelUnprovable:
		s.answer(v.Nonce, levelAnswer{unprovable: true, reason: v.Reason})
	case *cdcframe.Alive:
		s.mu.Lock()
		f := s.onAlive
		s.mu.Unlock()
		if f != nil {
			f(time.Now())
		}
	}
}

func (s *DbzSession) answer(nonce string, a levelAnswer) {
	s.mu.Lock()
	ch := s.levels[nonce]
	s.mu.Unlock()
	if ch != nil {
		select {
		case ch <- a:
		default:
		}
	}
}

// Hello implements cce.Source.
func (s *DbzSession) Hello() cce.Hello { return s.cli.Hello() }

// Ack implements cce.Source.
func (s *DbzSession) Ack(ctx context.Context, up uint64) error { return s.cli.Ack(ctx, up) }

// Close implements cce.Source.
func (s *DbzSession) Close() error { return s.cli.Close() }

func isSnapshot(t *cce.Txn) bool {
	if t.EventCount() == 0 {
		return false
	}
	if t.Spooled == nil {
		for _, e := range t.Events {
			if e.Op != cce.OpRead || e.Snapshot == nil {
				return false
			}
		}
		return true
	}
	errNot := errors.New("not a snapshot")
	return t.EachEvent(func(e *cce.Event) error {
		if e.Op != cce.OpRead || e.Snapshot == nil {
			return errNot
		}
		return nil
	}) == nil
}

// Next implements cce.Source. A transaction of the snapshot gets the next order of SnapshotOrder and no token (a restart before the stream starts reads everything again, never
// from the connector's own half-made snapshot offset); the table of the last row of a snapshot is reported complete at that transaction's position; the first transaction or
// heartbeat of the stream reports the tables that sent no row (empty tables) complete at the position of the last snapshot transaction.
func (s *DbzSession) Next(ctx context.Context) (cce.Item, error) {
	for {
		it, err := s.cli.Next(ctx)
		if err != nil {
			return it, err
		}
		switch v := it.(type) {
		case *cce.Structure:
			folded, ferr := cce.FoldColumnNames(s.kind, s.nameCase, v)
			if ferr != nil { // a DDL made two columns one name on the target: the table cannot go on (rule C8)
				return nil, &PauseError{Table: v.Table.String(), Code: "structure_changed"}
			}
			v = folded
			s.mu.Lock()
			if s.conv == nil {
				s.conv = map[int]*tableConv{}
			}
			s.conv[v.ID] = buildConv(s.kind, v)
			s.mu.Unlock()
			return v, nil
		case *cce.Txn:
			if err := s.convertTxn(v); err != nil {
				return nil, err
			}
			if isSnapshot(v) {
				s.noteSnapshot(v)
				return v, nil
			}
			if v.Final {
				s.stamp(&v.Position)
				s.streamStarted(v.Position)
			}
			return v, nil
		case *cce.Heartbeat:
			if len(v.Position.Order) == 0 && v.Position.GTID == "" {
				continue // a position of the snapshot phase: it moves nothing
			}
			s.stamp(&v.Position)
			s.streamStarted(v.Position)
			return v, nil
		}
		return it, nil
	}
}

// stamp gives a position of the stream that has a GTID and no order the next StreamOrder and remembers the last order handed out.
func (s *DbzSession) stamp(p *cce.Position) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.Kind != "" && len(p.Order) == 0 && p.GTID != "" {
		p.Order = StreamOrder(s.kind, s.streamNext)
		s.streamNext++
	}
	p.Order = MarkOrder(s.kind, p.Order)
	if len(p.Order) > 0 {
		s.lastOrder = append(s.lastOrder[:0], p.Order...)
	}
}

// LastOrder is the order of the last transaction or heartbeat handed to the applier (nil before the first).
func (s *DbzSession) LastOrder() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.lastOrder...)
}

// Kind is the kind of the session's source.
func (s *DbzSession) Kind() cce.Kind { return s.kind }

// noteSnapshot gives a transaction of the snapshot its order and counts its rows. The tables whose last row it carries are remembered as complete, but they are reported only
// when the stream starts (streamStarted): a table that is marked mirrored before the connector has a position of the stream would be strict after a crash, while the
// connector reads every table again from an empty token (review of phase 25, H3).
func (s *DbzSession) noteSnapshot(v *cce.Txn) {
	v.Position = cce.Position{Kind: s.kind, Order: SnapshotOrder(s.kind, s.next)}
	s.mu.Lock()
	s.next++
	s.lastSnap = v.Position
	s.lastOrder = append(s.lastOrder[:0], v.Position.Order...)
	rows := map[string]int{}
	_ = v.EachEvent(func(e *cce.Event) error {
		rows[e.Snapshot.ID]++
		if e.Snapshot.Last && s.copying[e.Snapshot.ID] {
			delete(s.copying, e.Snapshot.ID)
			s.complete = append(s.complete, e.Snapshot.ID)
		}
		return nil
	})
	s.mu.Unlock()
	for t, n := range rows {
		if s.onChunk != nil {
			s.onChunk(t, n)
		}
	}
}

// streamStarted ends the snapshot at the first transaction or heartbeat of the stream, at its position: every table of the snapshot (the tables that sent no row were empty)
// is complete at that position, so it becomes mirrored only after a commit that carries the position of the stream, and a crash before that finds it still snapshotting.
func (s *DbzSession) streamStarted(at cce.Position) {
	s.mu.Lock()
	if s.snapOver {
		s.mu.Unlock()
		return
	}
	s.snapOver = true
	done := s.complete
	s.complete = nil
	for t := range s.copying {
		done = append(done, t)
	}
	s.copying = map[string]bool{}
	s.mu.Unlock()
	for _, t := range done {
		if s.onComplete != nil {
			s.onComplete(t, at)
		}
	}
}

// ErrLevelUnprovable is returned by Level for a kind that cannot prove it (Db2, decision P25-17).
var ErrLevelUnprovable = errors.New("the runner of this kind cannot prove the level")

// Level asks the runner whether its reading has passed target (a position of the kind in the text the runner knows) and waits for the answer and for the applier to have
// acknowledged every transaction that the runner sent before it (the client holds nothing that is not acknowledged). It returns the position the runner says it has read.
func (s *DbzSession) Level(ctx context.Context, nonce, target string, wait time.Duration) (string, error) {
	ch := make(chan levelAnswer, 1)
	s.mu.Lock()
	s.levels[nonce] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.levels, nonce)
		s.mu.Unlock()
	}()
	if err := s.cli.Send(cdcframe.NewLevel(nonce, target)); err != nil {
		return "", err
	}
	tctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var a levelAnswer
	select {
	case a = <-ch:
	case <-tctx.Done():
		return "", tctx.Err()
	}
	if a.unprovable {
		return "", fmt.Errorf("%w: %s", ErrLevelUnprovable, a.reason)
	}
	for s.cli.Held() > 0 {
		select {
		case <-time.After(50 * time.Millisecond):
		case <-tctx.Done():
			return "", tctx.Err()
		}
	}
	return a.readPosition, nil
}
