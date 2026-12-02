// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package pgoutput decodes the messages of the logical replication protocol of PostgreSQL (the output plugin pgoutput, protocol version
// 1) and the two framing messages of the replication connection (WAL data and keepalive), and encodes the status update that answers
// them. It is pure: bytes in, values out, no connection and no clock. The input comes from another server and is never trusted: every
// length is checked against the bytes that are left before anything is allocated, a message that is cut, too large, unknown or
// inconsistent with the relation it names is an error and never a panic, and the decoder is fuzzed.
package pgoutput

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// LSN is a position in the WAL of the other server.
type LSN uint64

// String writes the position as PostgreSQL does, "X/Y" in hexadecimal.
func (l LSN) String() string { return fmt.Sprintf("%X/%X", uint32(l>>32), uint32(l)) }

// ParseLSN reads "X/Y".
func ParseLSN(s string) (LSN, error) {
	hi, lo, ok := strings.Cut(s, "/")
	if !ok {
		return 0, fmt.Errorf("pgoutput: %q is not a WAL position", s)
	}
	h, err1 := strconv.ParseUint(hi, 16, 32)
	l, err2 := strconv.ParseUint(lo, 16, 32)
	if err1 != nil || err2 != nil {
		return 0, fmt.Errorf("pgoutput: %q is not a WAL position", s)
	}
	return LSN(h<<32 | l), nil
}

// The limits of what the decoder accepts. They are the limits of PostgreSQL where it has one, and a bound that keeps one message from
// taking the memory of the process where it has not.
const (
	// MaxColumns is the largest number of columns of a table (MaxTupleAttributeNumber).
	MaxColumns = 1664
	// MaxFieldBytes is the largest value of one field that the decoder accepts (the largest value of PostgreSQL is 1 GiB).
	MaxFieldBytes = 1 << 30
	// MaxRelations is the largest number of relations the decoder remembers, and MaxRememberedColumns the largest number of columns of
	// all of them together (a relation takes about 50 bytes a column): a stream that describes more is refused, not remembered.
	MaxRelations         = 1 << 15
	MaxRememberedColumns = 1 << 19
	// MaxTruncated is the largest number of tables of one TRUNCATE.
	MaxTruncated = 1 << 16
)

// ErrUnsupported is a message type that protocol version 1 does not have (a streaming message, which version 2 sends, is one).
var ErrUnsupported = errors.New("pgoutput: unsupported message")

// ErrCorrupt is a message that is cut, has a length that does not fit, or does not match what came before.
var ErrCorrupt = errors.New("pgoutput: corrupt message")

func corrupt(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrCorrupt, fmt.Sprintf(format, a...))
}

// epoch is the zero of the timestamps of PostgreSQL.
var epoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// Time converts a timestamp of PostgreSQL (microseconds since 2000-01-01) to a time.
func Time(us int64) time.Time {
	// A duration holds 292 years in either direction; a timestamp of PostgreSQL that is further away (a hostile or damaged one) is
	// clamped to the limit and does not wrap round to a time in another century.
	const limit = math.MaxInt64 / int64(time.Microsecond)
	if us > limit {
		us = limit
	} else if us < -limit {
		us = -limit
	}
	return epoch.Add(time.Duration(us) * time.Microsecond)
}

// Micros converts a time to a timestamp of PostgreSQL.
func Micros(t time.Time) int64 { return t.Sub(epoch).Microseconds() }

// Message is a decoded message of the stream.
type Message interface{ message() }

// Begin starts a transaction. The stream sends whole transactions in the order of their commits.
type Begin struct {
	FinalLSN LSN
	Time     time.Time
	XID      uint32
}

// Commit ends a transaction.
type Commit struct {
	Flags     uint8
	CommitLSN LSN
	EndLSN    LSN
	Time      time.Time
}

// Origin names the origin of the transaction that follows (a change that was replicated from elsewhere).
type Origin struct {
	CommitLSN LSN
	Name      string
}

// Column is one column of a relation.
type Column struct {
	// Key is true for a column of the replica identity.
	Key     bool
	Name    string
	TypeOID uint32
	TypeMod int32
}

// The replica identity of a relation.
const (
	IdentityDefault = 'd'
	IdentityNothing = 'n'
	IdentityFull    = 'f'
	IdentityIndex   = 'i'
)

// Relation describes a table before the first change of it (and again when it changes).
type Relation struct {
	ID        uint32
	Namespace string
	Name      string
	Identity  byte
	Columns   []Column
}

// Type describes a data type that a relation uses and that is not built in.
type Type struct {
	OID       uint32
	Namespace string
	Name      string
}

// The kinds of a field of a tuple.
const (
	// KindNull is a null.
	KindNull = 'n'
	// KindUnchanged is a TOAST value that did not change and is not sent.
	KindUnchanged = 'u'
	// KindText is the text form of the value.
	KindText = 't'
	// KindBinary is the binary form (a subscription that asked for it).
	KindBinary = 'b'
)

// Field is one value of a tuple.
type Field struct {
	Kind byte
	// Data is the value; nil for a null or an unchanged value. It is a copy: it does not point into the message.
	Data []byte
}

// Tuple is a row.
type Tuple []Field

// Insert is a new row.
type Insert struct {
	Relation uint32
	New      Tuple
}

// Update is a changed row. Old is the old key (only the columns of the replica identity are filled, the others are null) or the whole
// old row, when the identity asks for it and the key or the row changed; OldKind says which of the two it is ('K' or 'O'), 0 when none.
type Update struct {
	Relation uint32
	OldKind  byte
	Old      Tuple
	New      Tuple
}

// Delete is a removed row; Old is the key or the whole row, as OldKind ('K' or 'O') says.
type Delete struct {
	Relation uint32
	OldKind  byte
	Old      Tuple
}

// Truncate empties tables.
type Truncate struct {
	Cascade         bool
	RestartIdentity bool
	Relations       []uint32
}

// LogicalMessage is a message that a user wrote into the WAL with pg_logical_emit_message.
type LogicalMessage struct {
	Transactional bool
	LSN           LSN
	Prefix        string
	Content       []byte
}

func (Begin) message()          {}
func (Commit) message()         {}
func (Origin) message()         {}
func (*Relation) message()      {}
func (Type) message()           {}
func (Insert) message()         {}
func (Update) message()         {}
func (Delete) message()         {}
func (Truncate) message()       {}
func (LogicalMessage) message() {}

// reader reads the fields of a message and remembers the first error, so a decoder reads like the format and checks once.
type reader struct {
	b   []byte
	err error
}

func (r *reader) fail(format string, a ...any) {
	if r.err == nil {
		r.err = corrupt(format, a...)
	}
}

func (r *reader) need(n int) bool {
	if r.err != nil {
		return false
	}
	if n < 0 || len(r.b) < n {
		r.fail("the message ends %d bytes short", n-len(r.b))
		return false
	}
	return true
}

func (r *reader) u8() uint8 {
	if !r.need(1) {
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}

func (r *reader) u16() uint16 {
	if !r.need(2) {
		return 0
	}
	v := binary.BigEndian.Uint16(r.b)
	r.b = r.b[2:]
	return v
}

func (r *reader) u32() uint32 {
	if !r.need(4) {
		return 0
	}
	v := binary.BigEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

func (r *reader) i32() int32 { return int32(r.u32()) }

func (r *reader) u64() uint64 {
	if !r.need(8) {
		return 0
	}
	v := binary.BigEndian.Uint64(r.b)
	r.b = r.b[8:]
	return v
}

func (r *reader) i64() int64 { return int64(r.u64()) }

// cstring reads a text that ends with a zero byte.
func (r *reader) cstring() string {
	if r.err != nil {
		return ""
	}
	for i, c := range r.b {
		if c == 0 {
			s := string(r.b[:i])
			r.b = r.b[i+1:]
			return s
		}
	}
	r.fail("a text has no end")
	return ""
}

func (r *reader) bytes(n int) []byte {
	if !r.need(n) {
		return nil
	}
	out := append([]byte(nil), r.b[:n]...)
	r.b = r.b[n:]
	return out
}

// tupleKinds says which kinds of field a tuple may hold where it stands. A new row and an old key or row never carry the marker of an
// unchanged TOAST value (only the new tuple of an update does), and a binary field is allowed only when the stream asked for binary.
type tupleKinds struct{ unchanged, binary bool }

func (r *reader) tuple(rel *Relation, allow tupleKinds) Tuple {
	n := int(r.u16())
	if r.err != nil {
		return nil
	}
	if n > MaxColumns {
		r.fail("a tuple of %d columns", n)
		return nil
	}
	if rel != nil && n != len(rel.Columns) {
		r.fail("a tuple of %d columns for a relation of %d", n, len(rel.Columns))
		return nil
	}
	// Each field takes at least one byte, so a count above what is left is a lie that is refused before anything is allocated.
	if n > len(r.b) {
		r.fail("a tuple of %d columns in %d bytes", n, len(r.b))
		return nil
	}
	t := make(Tuple, 0, n)
	for i := 0; i < n && r.err == nil; i++ {
		k := r.u8()
		switch k {
		case KindNull:
			t = append(t, Field{Kind: k})
		case KindUnchanged:
			if !allow.unchanged {
				r.fail("an unchanged value where a value is always sent")
				break
			}
			t = append(t, Field{Kind: k})
		case KindText, KindBinary:
			if k == KindBinary && !allow.binary {
				r.fail("a binary field in a stream that did not ask for binary")
				break
			}
			l := r.i32()
			if r.err != nil {
				break
			}
			if l < 0 || l > MaxFieldBytes {
				r.fail("a field of %d bytes", l)
				break
			}
			t = append(t, Field{Kind: k, Data: r.bytes(int(l))})
		default:
			r.fail("a field of kind %#02x", k)
		}
	}
	if r.err != nil {
		return nil
	}
	return t
}

// Decoder decodes the messages of one stream. It remembers the relations that the stream described, because a change names its table by
// the number of the relation and a tuple must have the columns of it.
type Decoder struct {
	rels map[uint32]*Relation
	cols int
	// Binary allows fields in binary form, which only a stream that asked for them (the option binary) carries.
	Binary bool
}

// NewDecoder returns a decoder for protocol version 1 with no relation known.
func NewDecoder() *Decoder { return &Decoder{rels: map[uint32]*Relation{}} }

// Relation returns the relation of the stream with the given number.
func (d *Decoder) Relation(id uint32) (*Relation, bool) { r, ok := d.rels[id]; return r, ok }

// Decode reads one message, the payload of a WAL data message of the replication connection. A message that is not valid is an error and
// changes nothing: a Relation message that fails does not replace the relation it would have replaced.
func (d *Decoder) Decode(b []byte) (Message, error) {
	if len(b) == 0 {
		return nil, corrupt("an empty message")
	}
	r := &reader{b: b[1:]}
	var m Message
	switch b[0] {
	case 'B':
		v := Begin{FinalLSN: LSN(r.u64())}
		v.Time = Time(r.i64())
		v.XID = r.u32()
		m = v
	case 'C':
		v := Commit{Flags: r.u8(), CommitLSN: LSN(r.u64()), EndLSN: LSN(r.u64())}
		v.Time = Time(r.i64())
		m = v
	case 'O':
		m = Origin{CommitLSN: LSN(r.u64()), Name: r.cstring()}
	case 'R':
		rel := &Relation{ID: r.u32(), Namespace: r.cstring(), Name: r.cstring(), Identity: r.u8()}
		n := int(r.u16())
		if r.err == nil {
			switch {
			case n > MaxColumns:
				r.fail("a relation of %d columns", n)
			case n > len(r.b):
				r.fail("a relation of %d columns in %d bytes", n, len(r.b))
			}
		}
		for i := 0; i < n && r.err == nil; i++ {
			flags := r.u8()
			rel.Columns = append(rel.Columns, Column{Key: flags&1 != 0, Name: r.cstring(), TypeOID: r.u32(), TypeMod: r.i32()})
		}
		switch rel.Identity {
		case IdentityDefault, IdentityNothing, IdentityFull, IdentityIndex:
		default:
			r.fail("a replica identity %#02x", rel.Identity)
		}
		old, known := d.rels[rel.ID]
		total := d.cols + len(rel.Columns)
		if known {
			total -= len(old.Columns)
		}
		if r.err == nil && ((!known && len(d.rels) >= MaxRelations) || total > MaxRememberedColumns) {
			r.fail("the stream describes more than %d relations or %d columns", MaxRelations, MaxRememberedColumns)
		}
		if r.err == nil && len(r.b) == 0 {
			d.rels[rel.ID] = rel
			d.cols = total
		}
		m = rel
	case 'Y':
		m = Type{OID: r.u32(), Namespace: r.cstring(), Name: r.cstring()}
	case 'I':
		id := r.u32()
		rel := d.known(r, id)
		if r.u8() != 'N' {
			r.fail("an insert without a new tuple")
		}
		m = Insert{Relation: id, New: r.tuple(rel, tupleKinds{binary: d.Binary})}
	case 'U':
		id := r.u32()
		rel := d.known(r, id)
		v := Update{Relation: id}
		k := r.u8()
		if k == 'K' || k == 'O' {
			v.OldKind = k
			v.Old = r.tuple(rel, tupleKinds{binary: d.Binary})
			k = r.u8()
		}
		if k != 'N' {
			r.fail("an update without a new tuple")
		}
		v.New = r.tuple(rel, tupleKinds{unchanged: true, binary: d.Binary})
		m = v
	case 'D':
		id := r.u32()
		rel := d.known(r, id)
		v := Delete{Relation: id, OldKind: r.u8()}
		if v.OldKind != 'K' && v.OldKind != 'O' {
			r.fail("a delete without a key or an old tuple")
		}
		v.Old = r.tuple(rel, tupleKinds{binary: d.Binary})
		m = v
	case 'T':
		n := int(r.u32())
		flags := r.u8()
		v := Truncate{Cascade: flags&1 != 0, RestartIdentity: flags&2 != 0}
		if r.err == nil && (n < 0 || n > MaxTruncated || n*4 > len(r.b)) {
			r.fail("a truncate of %d tables", n)
		}
		for i := 0; i < n && r.err == nil; i++ {
			v.Relations = append(v.Relations, r.u32())
		}
		m = v
	case 'M':
		v := LogicalMessage{Transactional: r.u8()&1 != 0, LSN: LSN(r.u64()), Prefix: r.cstring()}
		l := r.i32()
		if r.err == nil && (l < 0 || l > MaxFieldBytes) {
			r.fail("a message of %d bytes", l)
		}
		v.Content = r.bytes(int(l))
		m = v
	default:
		return nil, fmt.Errorf("%w: type %q", ErrUnsupported, b[0])
	}
	if r.err != nil {
		return nil, r.err
	}
	if len(r.b) != 0 {
		return nil, corrupt("%d bytes after the end of a %q message", len(r.b), b[0])
	}
	return m, nil
}

// known returns the relation that a change names, and fails the read when the stream never described it.
func (d *Decoder) known(r *reader, id uint32) *Relation {
	if r.err != nil {
		return nil
	}
	rel, ok := d.rels[id]
	if !ok {
		r.fail("a change of relation %d, which the stream did not describe", id)
		return nil
	}
	return rel
}
