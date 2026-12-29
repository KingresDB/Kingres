// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce/pgnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
)

// Dialer opens the three connections a native mirror uses on its source: a plain session for the chunk reads and the marks, a second plain session that writes the marks (so a
// chunk read and a mark are never on one session), and the replication connection of the slot. The caller builds them from the source record and its secret (the
// secret never reaches this package).
type Dialer struct {
	Query       func(ctx context.Context) (*pgx.Conn, error)
	Replication func(ctx context.Context) (*pgconn.PgConn, error)
}

// SessionOptions are what a session starts from.
type SessionOptions struct {
	MirrorID int64
	// Tables are the source names "schema.table" of the tables of the publication.
	Tables []string
	// Copy are the tables whose snapshot is run (the others only stream).
	Copy []string
	// Start is the position the stream starts from: the committed position of the progress row (the consistent point of the slot on a first start).
	Start cce.Position
	// Resume is the snapshot state read from the progress row.
	Resume Cursors
	// ChunkRows is the rows of a chunk (cdc.snapshot.chunkRows); HeartbeatEvery the idle heartbeat.
	ChunkRows      int
	HeartbeatEvery time.Duration
	Log            *CursorLog
}

// Session is an open native source: the Merger to hand to the applier loop, the facts of the source, and the closer of the three connections.
type Session struct {
	Merger *Merger
	Source *pgnative.Source
	Emit   PGEmitter
	Level  *LevelTracker
	// NotCarried are the generated columns (schema.table.column) of the tables of the mirror whose values the stream does not bring.
	NotCarried []string
	// InsertsOnly are the tables with a replica identity index and no primary key: their updates and deletes are not published.
	InsertsOnly []string
	closes      []func()
}

// Close ends the connections.
func (s *Session) Close() {
	if s.Merger != nil {
		_ = s.Merger.Close()
	}
	for _, c := range s.closes {
		c()
	}
}

// ErrNoStartPosition: the mirror has no position to start from.
var ErrNoStartPosition = errors.New("cdcnative: the mirror has no start position")

// Open connects, starts the slot's stream at the position, and starts the incremental snapshot of the tables to copy. It is the body of the keeper's start of a native mirror.
func Open(ctx context.Context, d Dialer, o SessionOptions) (*Session, error) {
	lsn, ok := cce.OrderLSN(o.Start.Order)
	if !ok {
		return nil, ErrNoStartPosition
	}
	s := &Session{Level: &LevelTracker{}}
	fail := func(err error) (*Session, error) { s.Close(); return nil, err }
	rc, err := d.Query(ctx)
	if err != nil {
		return nil, fmt.Errorf("cdcnative: the reading session: %w", err)
	}
	s.closes = append(s.closes, func() { _ = rc.Close(context.Background()) })
	if err := PrepareSession(ctx, rc); err != nil {
		return fail(err)
	}
	ec, err := d.Query(ctx)
	if err != nil {
		return fail(fmt.Errorf("cdcnative: the session of the marks: %w", err))
	}
	s.closes = append(s.closes, func() { _ = ec.Close(context.Background()) })
	_, facts, err := intransfer.ReadSourceFacts(ctx, rc, intransfer.Selection{Tables: o.Tables, MirrorPublication: SlotName(o.MirrorID)})
	if err != nil {
		return fail(err)
	}
	for _, name := range o.Tables {
		tf, _ := facts.Table(name)
		if tf.Identity == 'i' && tf.HasKey && !tf.PrimaryKey {
			s.InsertsOnly = append(s.InsertsOnly, name)
		}
		for _, c := range tf.Columns {
			if c.Generated && !(c.Stored && facts.PublishesGenerated) {
				s.NotCarried = append(s.NotCarried, name+"."+c.Name)
			}
		}
	}
	rpc, err := d.Replication(ctx)
	if err != nil {
		return fail(fmt.Errorf("cdcnative: the replication connection: %w", err))
	}
	rcv := intransfer.NewReceiver(rpc)
	s.closes = append(s.closes, func() { _ = rpc.Close(context.Background()) })
	cmd, err := StartCommand(o.MirrorID, lsn)
	if err != nil {
		return fail(err)
	}
	if err := rcv.Start(ctx, cmd); err != nil {
		return fail(err)
	}
	hb := o.HeartbeatEvery
	if hb <= 0 {
		hb = 10 * time.Second
	}
	cs := pgnative.New(rcv, cce.Hello{SourceID: fmt.Sprintf("mirror-%d", o.MirrorID)}, facts.TypeNamer())
	cs.HeartbeatEvery = hb
	cs.SignalPrefix = Prefix
	s.Source = cs
	s.Emit = PGEmitter{C: ec}
	s.Merger = &Merger{OnLevel: s.Level.Seen, In: cs, Mirror: o.MirrorID, Marks: s.Emit, Chunks: &PGChunks{C: rc, Facts: facts}, ChunkRows: o.ChunkRows, Log: o.Log, Resume: o.Resume}
	if err := s.Merger.Start(ctx, o.Copy); err != nil {
		return fail(err)
	}
	return s, nil
}
