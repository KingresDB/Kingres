// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package pgnative is the native PostgreSQL adapter of the common change-event format (cdc design, section 4 and E1): it turns the messages that internal/pgoutput
// decodes (protocol version 1, whole committed transactions) into cce items, so the applier no longer knows the wire format. Phase 24's incoming receiver and phase
// 25's PostgreSQL mirror use the same code.
package pgnative

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
)

// Messages is the stream of decoded messages and the way back to the slot. Next returns a nil message for a keepalive, with the WAL end the walsender reported.
type Messages interface {
	Next(ctx context.Context) (msg pgoutput.Message, walEnd pgoutput.LSN, err error)
	// Ack tells the slot that everything up to lsn is safe (the standby status update). The adapter calls it only for positions of transactions whose cluster
	// transaction committed (rule R9).
	Ack(ctx context.Context, lsn pgoutput.LSN) error
	Close() error
}

// TypeName gives the type of a column as the source's catalog prints it; the receiver supplies it from a read-only session of the source (nil: the oid in text).
type TypeName func(oid uint32, typmod int32) string

// Source is a cce.Source over Messages.
type Source struct {
	hello cce.Hello
	m     Messages
	types TypeName
	// HeartbeatEvery is the longest an idle stream goes without a heartbeat (default 60 s).
	HeartbeatEvery time.Duration
	// SignalPrefix is the prefix of the logical messages that become cce.Signal items (phase 25: "kingres-cdc"); empty: no message is delivered.
	SignalPrefix string

	queue   []cce.Item
	seq     uint64
	inTx    bool
	cur     *cce.Txn
	rels    map[uint32]*pgoutput.Relation
	digests map[uint32][32]byte
	structs map[uint32]*cce.Structure
	ends    map[uint64]pgoutput.LSN
	// acked is the highest end LSN that the slot was told; an idle stream is not given another heartbeat for a position that is acknowledged already.
	acked    pgoutput.LSN
	lastBeat time.Time
	lastEnd  pgoutput.LSN
}

// New makes the source; hello carries the producer's identity (sourceId is the system identifier of the source server).
func New(m Messages, hello cce.Hello, types TypeName) *Source {
	hello.Version, hello.Producer, hello.Kind = cce.Version, "native-pg", cce.KindPostgres
	return &Source{hello: hello, m: m, types: types, HeartbeatEvery: time.Minute, rels: map[uint32]*pgoutput.Relation{}, digests: map[uint32][32]byte{},
		structs: map[uint32]*cce.Structure{}, ends: map[uint64]pgoutput.LSN{}}
}

// Hello implements cce.Source.
func (s *Source) Hello() cce.Hello { return s.hello }

// Close implements cce.Source.
func (s *Source) Close() error { return s.m.Close() }

// Ack implements cce.Source: the slot is told the end LSN of the last committed transaction up to upToSeq.
func (s *Source) Ack(ctx context.Context, upToSeq uint64) error {
	var best uint64
	var lsn pgoutput.LSN
	for q, l := range s.ends {
		if q <= upToSeq {
			if q > best {
				best, lsn = q, l
			}
			delete(s.ends, q)
		}
	}
	if best == 0 {
		return nil
	}
	s.acked = max(s.acked, lsn)
	return s.m.Ack(ctx, lsn)
}

// Next implements cce.Source.
func (s *Source) Next(ctx context.Context) (cce.Item, error) {
	for {
		if len(s.queue) > 0 {
			it := s.queue[0]
			s.queue = s.queue[1:]
			return it, nil
		}
		msg, end, err := s.m.Next(ctx)
		if err != nil {
			return nil, err
		}
		if end > s.lastEnd {
			s.lastEnd = end
		}
		if msg == nil {
			if !s.inTx && s.lastEnd > 0 && time.Since(s.lastBeat) >= s.HeartbeatEvery && s.lastEnd > max(s.lastCommitEnd(), s.acked) {
				s.lastBeat = time.Now()
				s.seq++
				s.ends[s.seq] = s.lastEnd
				return &cce.Heartbeat{Position: cce.PostgresPosition(uint64(s.lastEnd)), CommitTime: time.Now(), Seq: s.seq}, nil
			}
			continue
		}
		if err := s.handle(msg); err != nil {
			return nil, err
		}
	}
}

func (s *Source) lastCommitEnd() pgoutput.LSN {
	var m pgoutput.LSN
	for _, l := range s.ends {
		m = max(m, l)
	}
	return m
}

func (s *Source) typeName(oid uint32, mod int32) string {
	if s.types != nil {
		return s.types(oid, mod)
	}
	return strconv.FormatUint(uint64(oid), 10)
}

func (s *Source) handle(msg pgoutput.Message) error {
	switch m := msg.(type) {
	case *pgoutput.Relation:
		st := s.structure(m)
		d := st.Digest()
		if old, ok := s.digests[m.ID]; !ok || old != d || s.structs[m.ID] == nil {
			s.digests[m.ID] = d
			s.structs[m.ID] = st
			s.queue = append(s.queue, st)
		}
		s.rels[m.ID] = m
	case pgoutput.LogicalMessage:
		// only the messages of the feature, and only the non-transactional ones (they are sent where they are in the log, between the transactions that committed before
		// and after them); a message of anything else is not for this stream
		if !m.Transactional && s.SignalPrefix != "" && m.Prefix == s.SignalPrefix {
			s.queue = append(s.queue, &cce.Signal{Prefix: m.Prefix, Content: append([]byte(nil), m.Content...), Position: cce.PostgresPosition(uint64(m.LSN) + 1)})
		}
	case pgoutput.Begin:
		s.inTx = true
		s.cur = &cce.Txn{ID: strconv.FormatUint(uint64(m.XID), 10), CommitTime: m.Time, Final: true}
	case pgoutput.Insert:
		return s.event(cce.OpInsert, m.Relation, nil, m.New, 0)
	case pgoutput.Update:
		return s.event(cce.OpUpdate, m.Relation, m.Old, m.New, m.OldKind)
	case pgoutput.Delete:
		return s.event(cce.OpDelete, m.Relation, m.Old, nil, m.OldKind)
	case pgoutput.Truncate:
		if s.cur == nil {
			return fmt.Errorf("pgnative: a truncate outside a transaction")
		}
		for _, id := range m.Relations {
			s.cur.Events = append(s.cur.Events, cce.Event{Ord: len(s.cur.Events), Op: cce.OpTruncate, StructureID: int(id)})
		}
	case pgoutput.Commit:
		if s.cur == nil {
			return fmt.Errorf("pgnative: a commit without a begin")
		}
		s.seq++
		s.cur.Seq = s.seq
		s.cur.Position = cce.PostgresPosition(uint64(m.EndLSN))
		s.cur.CommitTime = m.Time
		s.ends[s.seq] = m.EndLSN
		s.queue = append(s.queue, s.cur)
		s.cur, s.inTx = nil, false
	}
	return nil
}

func (s *Source) structure(r *pgoutput.Relation) *cce.Structure {
	st := &cce.Structure{ID: int(r.ID), Table: cce.TableName{Schema: r.Namespace, Name: r.Name}}
	key := 0
	for i, c := range r.Columns {
		col := cce.Column{Name: c.Name, Ordinal: i + 1, SourceType: s.typeName(c.TypeOID, c.TypeMod), Nullable: true}
		if c.Key {
			key++
			col.KeyOrdinal = key
		}
		st.Columns = append(st.Columns, col)
	}
	return st
}

func (s *Source) row(rel *pgoutput.Relation, t pgoutput.Tuple, keyOnly bool) (cce.Row, error) {
	r := make(cce.Row, len(rel.Columns))
	for i := range r {
		if i >= len(t) {
			r[i] = cce.U
			continue
		}
		f := t[i]
		switch f.Kind {
		case pgoutput.KindText:
			r[i] = cce.T(string(f.Data))
		case pgoutput.KindNull:
			r[i] = cce.N
			if keyOnly && !rel.Columns[i].Key {
				r[i] = cce.U
			}
		case pgoutput.KindUnchanged:
			r[i] = cce.U
		default:
			return nil, fmt.Errorf("pgnative: a column of %s.%s arrived in a form that is not text", rel.Namespace, rel.Name)
		}
	}
	return r, nil
}

func (s *Source) event(op cce.Op, relID uint32, old, new pgoutput.Tuple, oldKind byte) error {
	if s.cur == nil {
		return io.ErrUnexpectedEOF
	}
	rel := s.rels[relID]
	if rel == nil {
		return fmt.Errorf("pgnative: a change for relation %d that was not described", relID)
	}
	ev := cce.Event{Ord: len(s.cur.Events), Op: op, StructureID: int(relID)}
	var err error
	if old != nil {
		if ev.Before, err = s.row(rel, old, oldKind == 'K'); err != nil {
			return err
		}
	}
	if new != nil {
		if ev.After, err = s.row(rel, new, false); err != nil {
			return err
		}
	}
	s.cur.Events = append(s.cur.Events, ev)
	return nil
}
