// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cce is the common change-event format of phases 24 and 25 (cdc design, section 4): the one interface between a source adapter (the native
// PostgreSQL reader of kingresd, or the Debezium runner) and the applier. Everything the applier needs for exactly-once, ordering and the mapping of
// values is here, and nothing of a connector's own types.
//
// The API is small on purpose: Value, Row, Column, Structure, Event, Txn, Position, Item and Source. Version 1.
package cce

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Version is the version of the format.
const Version = 1

// Kind is the kind of a source.
type Kind string

// The kinds of source.
const (
	KindPostgres  Kind = "postgres"
	KindMySQL     Kind = "mysql"
	KindMariaDB   Kind = "mariadb"
	KindSQLServer Kind = "sqlserver"
	KindOracle    Kind = "oracle"
	KindDB2       Kind = "db2"
)

// State says what a Value holds.
type State uint8

const (
	// Text: the value is the canonical text of its family.
	Text State = iota
	// Null: the SQL null.
	Null
	// Unavailable: the source did not send the value (an unchanged TOAST value). The applier never writes it.
	Unavailable
)

// Value is one value of a row: text in the canonical form of its family (design section 4, "Values"), a null, or the marker Unavailable.
type Value struct {
	S     string
	State State
}

// T is a text value, N a null and U the unavailable marker.
func T(s string) Value { return Value{S: s} }

// N is the null value.
var N = Value{State: Null}

// U is the value the source did not send.
var U = Value{State: Unavailable}

// Row is an array of values parallel to the columns of its Structure.
type Row []Value

// Op is the kind of an event.
type Op byte

// The operations.
const (
	OpInsert   Op = 'c'
	OpUpdate   Op = 'u'
	OpDelete   Op = 'd'
	OpRead     Op = 'r' // a row of a snapshot: always an upsert
	OpTruncate Op = 't'
)

// Column describes one column of a table as the source has it.
type Column struct {
	Name       string
	Ordinal    int
	SourceType string
	Length     int
	Precision  int
	Scale      int
	Nullable   bool
	// KeyOrdinal is the place of the column in the key, counted from 1; 0 when the column is not part of the key.
	KeyOrdinal int
	Generated  bool
	// IdentityAlways: GENERATED ALWAYS AS IDENTITY on the target; written by an insert (OVERRIDING SYSTEM VALUE) and never in the SET of an update (PostgreSQL refuses it).
	IdentityAlways bool
	Unsigned       bool
	Charset        string
	// SourceName is the name of the column at the source when Name is the folded target name (Oracle and Db2 upper-case names, see FoldColumnNames); empty when the two are the same.
	SourceName string
}

// TableName is a table as the source spells it.
type TableName struct{ Schema, Name string }

func (t TableName) String() string { return t.Schema + "." + t.Name }

// Structure describes a table before its first event and again when it changes. ID is local to the connection.
type Structure struct {
	ID      int
	Table   TableName
	Columns []Column
	// FromCatalog says the producer read this structure from the catalog of the source (a truncate was the first event of the table in its process), not from the connector: the type texts and
	// lengths can differ from the connector's, so it is planned but never recorded or compared by the shape check (C8).
	FromCatalog bool
}

// Key returns the indexes of the key columns in key order; empty when the table has no key (rule T-key of phase 25).
func (s *Structure) Key() []int {
	var idx []int
	for n := 1; ; n++ {
		found := false
		for i, c := range s.Columns {
			if c.KeyOrdinal == n {
				idx = append(idx, i)
				found = true
				break
			}
		}
		if !found {
			return idx
		}
	}
}

// Digest is the SHA-256 of the canonical list of the columns (names, order, types, nullability, key places); two structures that agree in it are the same
// for the shape check (C8). The table name is not part of it.
func (s *Structure) Digest() [32]byte {
	var b bytes.Buffer
	for _, c := range s.Columns {
		fmt.Fprintf(&b, "%d\x00%s\x00%s\x00%d\x00%d\x00%d\x00%t\x00%d\x00%t\x00%t\x00%s\x1e", c.Ordinal, c.Source(), c.SourceType, c.Length, c.Precision, c.Scale, c.Nullable, c.KeyOrdinal, c.Generated, c.Unsigned, c.Charset)
	}
	return sha256.Sum256(b.Bytes())
}

// Event is one change inside a transaction.
type Event struct {
	// Ord is the place in the transaction, from 0.
	Ord         int
	Op          Op
	StructureID int
	// Before is present when the source gives it; After is the new row (insert, update, read). The key is read from After, and from Before when the key changed.
	Before, After Row
	// Snapshot is set for OpRead.
	Snapshot *SnapshotRef
}

// SnapshotRef says which snapshot a read row belongs to.
type SnapshotRef struct {
	ID   string
	Last bool // the last row of the snapshot of the table
}

// Position is the place of a transaction in the source's log (design section 4, "Position"). For the ordered kinds it is Order, a byte string compared as bytes.
type Position struct {
	Kind  Kind
	Order []byte
	// Ties are the ids of the transactions already applied at exactly Order (Oracle, DB2, and MySQL or MariaDB without a GTID: the binary log position of a transaction and of a heartbeat can be one byte string).
	Ties []string
	// GTID is the executed set (MySQL) or the per-domain map (MariaDB), in the text of the kind.
	GTID string
	// Token is the resume point of the producer, JSON, at most 16 KiB.
	Token []byte
}

// LSNOrder is the Order of a PostgreSQL position: the commit end LSN, 8 bytes big-endian.
func LSNOrder(lsn uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, lsn)
	return b
}

// OrderLSN reads an Order made by LSNOrder.
func OrderLSN(b []byte) (uint64, bool) {
	if len(b) != 8 {
		return 0, false
	}
	return binary.BigEndian.Uint64(b), true
}

// PostgresPosition is the position of a PostgreSQL transaction; the token is the text of the LSN.
func PostgresPosition(lsn uint64) Position {
	return Position{Kind: KindPostgres, Order: LSNOrder(lsn), Token: []byte(strconv.Quote(fmt.Sprintf("%X/%X", uint32(lsn>>32), uint32(lsn))))}
}

// Covered says whether the transaction at txn is already in a state whose progress is progress (it is skipped, never applied twice). It is implemented for the
// kinds whose rule is a comparison of Order: PostgreSQL, SQL Server, MySQL without GTID; Oracle and DB2 also look at the ties of an equal order. MySQL with GTID and
// MariaDB use the executed set (GTIDContains).
func Covered(progress, txn Position, txnID string) (bool, error) {
	if progress.Kind != txn.Kind {
		return false, fmt.Errorf("cce: positions of different kinds (%s, %s)", progress.Kind, txn.Kind)
	}
	switch txn.Kind {
	case KindPostgres, KindSQLServer:
		return bytes.Compare(txn.Order, progress.Order) <= 0, nil
	case KindOracle, KindDB2:
		switch c := bytes.Compare(txn.Order, progress.Order); {
		case c < 0:
			return true, nil
		case c == 0:
			for _, id := range progress.Ties {
				if id == txnID {
					return true, nil
				}
			}
		}
		return false, nil
	case KindMySQL, KindMariaDB:
		if txn.GTID == "" {
			if len(txn.Order) == 0 {
				// an anonymous transaction of a source with gtid_mode ON_PERMISSIVE has no position this rule can compare; an empty order is below every other and would be taken for applied
				return false, ErrNoPosition
			}
			// the snapshot's transactions and a source without GTID: the order. A binary log position is not one per transaction: a transaction is placed at the position of its
			// BEGIN, and a heartbeat that the connector fires at the GTID event of the next transaction is placed at the end of that event, which is the same byte (observed
			// at the MySQL trial, p25cut). So at an equal order only the ids that were applied there are covered, as for Oracle and Db2.
			switch c := bytes.Compare(txn.Order, progress.Order); {
			case c < 0:
				return true, nil
			case c == 0:
				for _, id := range progress.Ties {
					if id == txnID {
						return true, nil
					}
				}
			}
			return false, nil
		}
		// the executed set rule (gtid.go): a member of the progress's set is applied already
		return GTIDContains(txn.Kind, progress.GTID, txn.GTID)
	}
	return false, fmt.Errorf("cce: unknown kind %q", txn.Kind)
}

// Txn is one committed source transaction. A transaction larger than the frame limit arrives in fragments in order; the applier applies at Final.
type Txn struct {
	ID         string
	Position   Position
	CommitTime time.Time
	// Seq is local to the connection and rises by one per transaction; Ack names the last one whose cluster transaction committed.
	Seq    uint64
	Events []Event
	// Spooled is set instead of Events for a transaction too large to hold in memory: its events are read back one by one (see spooled.go). Use EachEvent.
	Spooled  SpooledEvents
	Fragment int
	Final    bool
}

// Heartbeat moves the position of an idle source. Sent only when the producer holds no open or unsent transaction.
type Heartbeat struct {
	Position   Position
	CommitTime time.Time
	// Seq is taken from the same counter as Txn.Seq (it rises by one), so that Ack of a heartbeat lets an idle producer release its window and, for PostgreSQL,
	// advance the slot (without it a database that is idle while others on the server write would keep WAL for ever). Added in version 1 before any consumer shipped.
	Seq uint64
}

// Hello opens a connection.
type Hello struct {
	Version         int
	Producer        string // "native-pg" or "runner"
	ProducerVersion string
	Kind            Kind
	SourceVersion   string
	SourceID        string
	Capabilities    []string
}

// Item is what a Source delivers: *Structure, *Txn or *Heartbeat (further kinds of item are added by phase 25 and are ignored by a consumer that does not know them).
type Item interface{ item() }

// Signal is a message that this product's own writer put into the source's log for the stream to carry in order (PostgreSQL: a non-transactional logical message with
// the prefix of the feature; the watermarks of the incremental snapshot, the marker of the level of a cutover). Position is just after the message, so a transaction
// whose commit ends at the message's own place is before it. A consumer that does not know the item ignores it (Item).
type Signal struct {
	Prefix   string
	Content  []byte
	Position Position
}

func (*Signal) item()    {}
func (*Structure) item() {}
func (*Txn) item()       {}
func (*Heartbeat) item() {}

// NextTies is the set of transaction ids that the progress covers at its order after the transactions of one group were applied (Oracle and DB2, whose commit order is
// shared by several transactions, so an order alone does not say which of them are in). It holds the ids of the group's transactions whose order is the last one's,
// and, when that order is the order the progress held before, the ids it held. MySQL and MariaDB positions that have no GTID (the binary log coordinates, the snapshot) are tied the same way. For every other kind it is nil.
func NextTies(prev Position, group []*Txn) []string {
	if len(group) == 0 {
		return nil
	}
	last := group[len(group)-1].Position
	if last.Kind != KindOracle && last.Kind != KindDB2 && !((last.Kind == KindMySQL || last.Kind == KindMariaDB) && last.GTID == "") {
		return nil
	}
	var ties []string
	if bytes.Equal(prev.Order, last.Order) {
		ties = append(ties, prev.Ties...)
	}
	for _, t := range group {
		if bytes.Equal(t.Position.Order, last.Order) {
			dup := false
			for _, id := range ties {
				if id == t.ID {
					dup = true
					break
				}
			}
			if !dup {
				ties = append(ties, t.ID)
			}
		}
	}
	return ties
}

// ErrNoPosition is returned by Covered for a transaction that has neither a GTID nor an order (an anonymous transaction of a MySQL source whose gtid_mode is not ON): it cannot
// be told from one that was applied, so it is never taken for covered.
var ErrNoPosition = errors.New("cce: the transaction has no position (a source with gtid_mode other than ON)")
