// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdcnative is the PostgreSQL side of the permanent mirror of phase 25 (design sections 7, 9 and 11, build step 4): the incremental snapshot with logical
// messages as watermarks (the DBLog method), the progress row of the mirror with its fence, the preflight of a PostgreSQL source and the observer of its slot. Nothing
// here needs a JVM or the runner; the producer is the native adapter of phase 24 (internal/cce/pgnative).
package cdcnative

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// Prefix is the prefix of the logical messages that the feature writes into the source's log (pgnative.Source.SignalPrefix).
const Prefix = "kingres-cdc"

// The kinds of Mark.
const (
	MarkLow   = "low"   // before a chunk is read
	MarkHigh  = "high"  // after it was read
	MarkLevel = "level" // the marker of the level of a cutover (design section 6)
)

// Mark is the content of a message of the feature. It carries no row and no secret.
type Mark struct {
	Kind   string `json:"k"`
	Mirror int64  `json:"m"`
	ID     uint64 `json:"id,omitempty"`
	Table  string `json:"t,omitempty"`
	Nonce  string `json:"n,omitempty"`
}

// Emitter writes a Mark into the source's log and returns the position it got.
type Emitter interface {
	Emit(ctx context.Context, m Mark) (lsn uint64, err error)
}

// Chunk is one read of a table: rows in key order, the key of the last one, and whether the table has no more.
type Chunk struct {
	Rows    []cce.Row
	LastKey []string
	Last    bool
}

// ChunkSource reads the source's tables on a session of its own (never the stream's).
type ChunkSource interface {
	// Structure is the table as the stream describes it (the columns the stream sends, in its order, with the key).
	Structure(table string) (*cce.Structure, error)
	// ReadChunk reads up to limit rows after the key after (nil: from the start) in key order.
	ReadChunk(ctx context.Context, table string, after []string, limit int) (Chunk, error)
	// ReadRows reads rows by key (a row that is gone is left out): the present state, for a key whose change in the window was a partial update.
	ReadRows(ctx context.Context, table string, keys [][]string) ([]cce.Row, error)
}

// Merger is a cce.Source over the native adapter that runs the incremental snapshot of tables while the stream goes on (design section 7): it writes a low message,
// reads a chunk, writes a high message, and when the stream delivers the high message it emits the chunk's rows as read events (upserts) for every key the stream did not
// change inside the window; the rows of a key that the stream changed in the window are dropped, because the event of the stream is at least as new. The chunk is one
// transaction of the stream, placed where its high message is. The three cases of the method (a change before the low message is in the read, a change inside the window
// is in the stream and the chunk's row is dropped, a change after the high message is a later event) make the table converge.
//
// The sequence numbers of the items are the Merger's own; Ack translates them to the producer's.
type Merger struct {
	In        cce.Source
	Mirror    int64
	Marks     Emitter
	Chunks    ChunkSource
	ChunkRows int
	// OnChunk is called when a chunk was applied-ready (emitted), with the table, the rows it carries, the key of its last row and whether the table is complete.
	OnChunk func(table string, rows int, lastKey []string, last bool)
	// OnLevel is called for a level marker that the stream delivered, with the position after it.
	OnLevel func(Mark, cce.Position)
	// Log, when set, receives the cursors after every chunk (see CursorLog); Resume is the state read from the progress row after a restart.
	Log *CursorLog
	// OnComplete is called when the last chunk of a table was made, with the position of its transaction: the table may become mirrored once the committed position passes it.
	OnComplete func(table string, at cce.Position)
	Resume     Cursors

	queue   []string        // tables still to copy; the first is the one in progress
	done    []string        // tables complete (kept for the cursor log)
	dropped map[string]bool // tables whose snapshot was restarted while a chunk of them was in the window: that chunk is dropped
	cursor  map[string][]string
	want    uint64 // the id of the mark that is expected next (the Merger's own; marks of other ids, written before a restart, are ignored)
	phase   string // "", MarkLow (a low mark was written), MarkHigh (a high mark was written)
	win     *window
	nextID  uint64
	out     []cce.Item
	seq     uint64
	pairs   [][2]uint64 // own seq, producer's seq
	lastIn  uint64
	byID    map[int]*cce.Structure // the stream's structures by their id
	sentOwn map[string]int         // the id of the Structure item the Merger sent for a table
}

type window struct {
	id     uint64
	table  string
	chunk  Chunk
	seen   map[string]bool
	reread map[string][]string
}

// Start gives the tables to copy, in order, and writes the first low mark. It is called once, before Next.
func (m *Merger) Start(ctx context.Context, tables []string) error {
	m.queue = nil
	m.cursor = map[string][]string{}
	m.dropped = map[string]bool{}
	for _, t := range tables {
		if m.Resume.IsDone(t) {
			m.done = append(m.done, t)
			continue
		}
		m.queue = append(m.queue, t)
		if k := m.Resume.Keys[t]; len(k) > 0 {
			m.cursor[t] = append([]string(nil), k...)
		}
	}
	m.byID = map[int]*cce.Structure{}
	m.sentOwn = map[string]int{}
	m.nextID = uint64(time.Now().UnixNano())
	if m.ChunkRows <= 0 {
		m.ChunkRows = 10000
	}
	return m.writeLow(ctx)
}

// Idle reports that every table is complete.
func (m *Merger) Idle() bool { return len(m.queue) == 0 && m.win == nil }

func (m *Merger) writeLow(ctx context.Context) error {
	if len(m.queue) == 0 {
		m.phase, m.want = "", 0
		return nil
	}
	m.nextID++
	m.want, m.phase = m.nextID, MarkLow
	if _, err := m.Marks.Emit(ctx, Mark{Kind: MarkLow, Mirror: m.Mirror, ID: m.want, Table: m.queue[0]}); err != nil {
		return fmt.Errorf("cdcnative: the low mark cannot be written: %w", err)
	}
	return nil
}

// Hello implements cce.Source.
func (m *Merger) Hello() cce.Hello { return m.In.Hello() }

// Close implements cce.Source.
func (m *Merger) Close() error { return m.In.Close() }

// Ack implements cce.Source: the producer is told the last of its own sequence numbers that the acknowledged one covers.
func (m *Merger) Ack(ctx context.Context, up uint64) error {
	var inner uint64
	i := 0
	for ; i < len(m.pairs) && m.pairs[i][0] <= up; i++ {
		inner = max(inner, m.pairs[i][1])
	}
	m.pairs = m.pairs[i:]
	if inner == 0 {
		return nil
	}
	return m.In.Ack(ctx, inner)
}

func (m *Merger) own(inner uint64) uint64 {
	m.seq++
	m.pairs = append(m.pairs, [2]uint64{m.seq, inner})
	return m.seq
}

// Next implements cce.Source.
func (m *Merger) Next(ctx context.Context) (cce.Item, error) {
	for {
		if len(m.out) > 0 {
			it := m.out[0]
			m.out = m.out[1:]
			return it, nil
		}
		it, err := m.In.Next(ctx)
		if err != nil {
			return nil, err
		}
		switch v := it.(type) {
		case *cce.Structure:
			m.byID[v.ID] = v
			return v, nil
		case *cce.Txn:
			m.lastIn = max(m.lastIn, v.Seq)
			m.record(v)
			v.Seq = m.own(v.Seq)
			return v, nil
		case *cce.Heartbeat:
			m.lastIn = max(m.lastIn, v.Seq)
			v.Seq = m.own(v.Seq)
			return v, nil
		case *cce.Signal:
			if v.Prefix != Prefix {
				continue
			}
			if err := m.signal(ctx, v); err != nil {
				return nil, err
			}
		default:
			return it, nil
		}
	}
}

// record notes the keys that a transaction of the stream changed inside the window.
func (m *Merger) record(t *cce.Txn) {
	w := m.win
	if w == nil {
		return
	}
	for _, ev := range t.Events {
		st := m.byID[ev.StructureID]
		if st == nil || st.Table.String() != w.table {
			continue
		}
		switch ev.Op {
		case cce.OpTruncate:
			// every row of the chunk is gone from the source: the chunk is dropped whole (the table's truncate itself is handled by the applier's rule E4)
			for _, r := range w.chunk.Rows {
				w.seen[keyText(st, r)] = true
			}
		default:
			if ev.Before != nil {
				w.seen[keyText(st, ev.Before)] = true
			}
			if ev.After != nil {
				k := keyText(st, ev.After)
				w.seen[k] = true
				if ev.Op == cce.OpUpdate && hasUnavailable(ev.After) {
					w.reread[k] = keyParts(st, ev.After)
				}
			}
		}
	}
}

func (m *Merger) signal(ctx context.Context, s *cce.Signal) error {
	var mk Mark
	if err := json.Unmarshal(s.Content, &mk); err != nil || mk.Mirror != m.Mirror {
		return nil // not ours
	}
	switch mk.Kind {
	case MarkLevel:
		// everything the source committed before the marker was delivered before it: a heartbeat at its place moves the position of an idle mirror up to it, so the
		// committed position passes the marker exactly when every earlier transaction is applied
		m.out = append(m.out, &cce.Heartbeat{Position: s.Position, CommitTime: time.Now(), Seq: m.own(m.lastIn)})
		if m.OnLevel != nil {
			m.OnLevel(mk, s.Position)
		}
	case MarkLow:
		if m.phase != MarkLow || mk.ID != m.want || len(m.queue) == 0 {
			return nil // a mark of an earlier run, replayed
		}
		table := m.queue[0]
		ch, err := m.Chunks.ReadChunk(ctx, table, m.cursor[table], m.ChunkRows)
		if err != nil {
			return fmt.Errorf("cdcnative: a chunk of %s cannot be read: %w", table, err)
		}
		m.win = &window{id: mk.ID, table: table, chunk: ch, seen: map[string]bool{}, reread: map[string][]string{}}
		m.phase = MarkHigh
		if _, err := m.Marks.Emit(ctx, Mark{Kind: MarkHigh, Mirror: m.Mirror, ID: mk.ID, Table: table}); err != nil {
			return fmt.Errorf("cdcnative: the high mark cannot be written: %w", err)
		}
	case MarkHigh:
		if m.phase != MarkHigh || m.win == nil || mk.ID != m.win.id {
			return nil
		}
		return m.close(ctx, s.Position)
	}
	return nil
}

// close ends the window at the high mark: the chunk without the keys of the window, and the rows of the keys that need a read, are one transaction at the mark.
func (m *Merger) close(ctx context.Context, pos cce.Position) error {
	w := m.win
	m.win = nil
	if m.dropped[w.table] {
		// the snapshot of the table was restarted (a truncate arrived) while this chunk was read: its rows are from before it
		delete(m.dropped, w.table)
		return m.writeLow(ctx)
	}
	st, err := m.Chunks.Structure(w.table)
	if err != nil {
		return err
	}
	var rows []cce.Row
	for _, r := range w.chunk.Rows {
		if !w.seen[keyText(st, r)] {
			rows = append(rows, r)
		}
	}
	if len(w.reread) > 0 {
		var keys [][]string
		for _, k := range w.reread {
			keys = append(keys, k)
		}
		got, err := m.Chunks.ReadRows(ctx, w.table, keys)
		if err != nil {
			return fmt.Errorf("cdcnative: a row cannot be read again: %w", err)
		}
		rows = append(rows, got...)
	}
	id, ok := m.sentOwn[w.table]
	if !ok {
		id = 1<<30 + len(m.sentOwn)
		m.sentOwn[w.table] = id
		cp := *st
		cp.ID = id
		m.out = append(m.out, &cp)
	}
	if len(rows) > 0 {
		t := &cce.Txn{ID: fmt.Sprintf("chunk-%d", w.id), Position: pos, CommitTime: time.Now(), Final: true}
		for i, r := range rows {
			t.Events = append(t.Events, cce.Event{Ord: i, Op: cce.OpRead, StructureID: id, After: r, Snapshot: &cce.SnapshotRef{ID: w.table, Last: w.chunk.Last && i == len(rows)-1}})
		}
		t.Seq = m.own(m.lastIn)
		m.out = append(m.out, t)
	} else {
		// nothing to apply: a heartbeat at the mark keeps the chain of positions and lets the producer be told
		m.out = append(m.out, &cce.Heartbeat{Position: pos, CommitTime: time.Now(), Seq: m.own(m.lastIn)})
	}
	if len(w.chunk.LastKey) > 0 {
		m.cursor[w.table] = w.chunk.LastKey
	}
	if m.OnChunk != nil {
		m.OnChunk(w.table, len(rows), w.chunk.LastKey, w.chunk.Last)
	}
	if w.chunk.Last {
		m.queue = m.queue[1:]
		delete(m.cursor, w.table)
		m.done = append(m.done, w.table)
		if m.OnComplete != nil {
			m.OnComplete(w.table, pos)
		}
	}
	if m.Log != nil {
		m.Log.Record(pos.Order, m.snapshotCursors())
	}
	return m.writeLow(ctx)
}

func (m *Merger) snapshotCursors() Cursors {
	c := Cursors{Keys: map[string][]string{}, Done: append([]string(nil), m.done...)}
	for t, k := range m.cursor {
		c.Keys[t] = append([]string(nil), k...)
	}
	return c
}

// Restart starts the snapshot of a table again from its first key (a truncate of the source arrived for a table that is being copied, design E4). The chunk that is in the
// window for it, if any, is dropped; a table that was complete is copied again after the others.
func (m *Merger) Restart(table string) {
	delete(m.cursor, table)
	for i, d := range m.done {
		if d == table {
			m.done = append(m.done[:i], m.done[i+1:]...)
			break
		}
	}
	in := false
	for _, q := range m.queue {
		in = in || q == table
	}
	if !in {
		m.queue = append(m.queue, table)
	}
	if m.win != nil && m.win.table == table {
		m.dropped[table] = true
	}
}

func keyParts(st *cce.Structure, r cce.Row) []string {
	var out []string
	for _, i := range st.Key() {
		if i < len(r) {
			out = append(out, r[i].S)
		}
	}
	return out
}

func keyText(st *cce.Structure, r cce.Row) string { return strings.Join(keyParts(st, r), "\x00") }

func hasUnavailable(r cce.Row) bool {
	for _, v := range r {
		if v.State == cce.Unavailable {
			return true
		}
	}
	return false
}

// ErrNoKey is returned for a table that has no key: it cannot be copied in chunks (rule T-key).
var ErrNoKey = errors.New("cdcnative: the table has no key")

// NoKeyError is ErrNoKey with the table ("schema.table" of the source).
type NoKeyError struct{ Table string }

func (e *NoKeyError) Error() string { return ErrNoKey.Error() + ": " + e.Table }

// Unwrap keeps errors.Is(err, ErrNoKey) true.
func (e *NoKeyError) Unwrap() error { return ErrNoKey }
