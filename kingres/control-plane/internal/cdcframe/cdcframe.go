// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdcframe is the cluster side of the transport between kingresd and the Debezium runner of phase 25 (cdc design, section 8, "The transport from
// the runner to kingresd"): a 4 byte big-endian length followed by a JSON payload. It reads the runner's frames and produces the types of internal/cce
// (Structure, Txn, Heartbeat, Hello), and it writes the frames that the applier sends (Hello, Start, Observe, Ack, Level, Signal, Keepalive, Stop).
//
// The decoder is strict about everything the applier's decisions rest on (a position that does not parse for its kind, a row that does not match its
// shape, a heartbeat without a sequence number) and ignores nothing silently: a frame type it does not know comes back as *Unknown, and the consumer
// decides (the CCE says a consumer ignores items it does not know).
package cdcframe

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// DefaultMaxFrame is cdc.frameMaxBytes (default 8 MiB); the setting allows up to MaxFrameLimit.
const (
	DefaultMaxFrame = 8 << 20
	MaxFrameLimit   = 64 << 20
)

// ErrFrameTooLarge is returned for a frame above the bound: the connection must be closed (the design says a frame over the bound closes it).
var ErrFrameTooLarge = errors.New("cdcframe: frame above the bound")

// Reader reads the length-prefixed payloads of a connection.
type Reader struct {
	r   io.Reader
	max int
	buf []byte
}

// NewReader returns a reader with the bound max (at most MaxFrameLimit; zero means DefaultMaxFrame).
func NewReader(r io.Reader, max int) *Reader {
	if max <= 0 {
		max = DefaultMaxFrame
	}
	if max > MaxFrameLimit {
		max = MaxFrameLimit
	}
	return &Reader{r: r, max: max}
}

// Payload returns the next payload; io.EOF at a clean end, io.ErrUnexpectedEOF inside a frame. The slice is valid until the next call.
func (r *Reader) Payload() ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(r.r, h[:]); err != nil {
		return nil, err // io.EOF when nothing was read
	}
	n := binary.BigEndian.Uint32(h[:])
	if n > uint32(r.max) {
		return nil, fmt.Errorf("%w: %d bytes, bound %d", ErrFrameTooLarge, n, r.max)
	}
	if cap(r.buf) < int(n) {
		r.buf = make([]byte, n)
	}
	b := r.buf[:n]
	if _, err := io.ReadFull(r.r, b); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return b, nil
}

// Next reads and decodes one frame.
func (r *Reader) Next() (Frame, error) {
	b, err := r.Payload()
	if err != nil {
		return nil, err
	}
	return Decode(b)
}

// Frame is one decoded frame of the runner: cce.Hello (a value), *cce.Structure, *cce.Txn, *cce.Heartbeat, or one of the types of this package.
type Frame any

// Ready is sent by the runner once it has accepted the properties of Start (or Observe): the kind and the capabilities of the producer for it. The Hello of
// the runner is sent before Start, so it cannot carry them (design section 4, Hello; the capability levelAnswer is absent for Db2, decision P25-17).
type Ready struct {
	Kind         cce.Kind
	Capabilities []string
	// SourceVersion and SourceID are filled when the runner knows them (it does not in the first version; the observer session reads them with Head).
	SourceVersion string
	SourceID      string
}

// Has reports whether a capability is listed.
func (r *Ready) Has(c string) bool {
	for _, x := range r.Capabilities {
		if x == c {
			return true
		}
	}
	return false
}

// ApplyTo returns hello completed with what Ready says.
func (r *Ready) ApplyTo(h cce.Hello) cce.Hello {
	h.Kind = r.Kind
	h.Capabilities = append([]string(nil), r.Capabilities...)
	if r.SourceVersion != "" {
		h.SourceVersion = r.SourceVersion
	}
	if r.SourceID != "" {
		h.SourceID = r.SourceID
	}
	return h
}

// SchemaChange is informational (the structure of a data event is what the shape check uses). A truncate arrives as an Event with Op t, not here.
type SchemaChange struct {
	Table    string
	Kind     string // create, alter, drop, truncate, rename, other
	Text     string
	Position cce.Position
}

// SnapshotMark reports the progress of a snapshot: Type is the notification's type (STARTED, IN_PROGRESS, TABLE_SCAN_COMPLETED, COMPLETED, ABORTED, ...).
type SnapshotMark struct {
	Type          string
	AggregateType string
	Data          map[string]string
}

// LevelReached answers a Level frame: the nonce, and the position the reading has reached in the text of the kind.
type LevelReached struct {
	Nonce        string
	ReadPosition string
}

// LevelUnprovable answers a Level frame of a kind whose level cannot be proved (Db2, decision P25-17): the cluster side then needs the acknowledgement
// level_by_quiet_window and a verification of at least checksums.
type LevelUnprovable struct {
	Nonce  string
	Reason string
}

// Journal is something the runner did to the data that the mirror's journal must show; not part of the stream. Today: the first zero date of a NOT NULL column that it
// wrote as 0001-01-01 (code zero_date_converted; Table is "database.table" of the source).
type Journal struct {
	Code, Table, Column string
}

// Alive is the runner's life sign every 5 s; not part of the stream.
type Alive struct {
	RSSBytes       int64
	QueuedBytes    int64
	ConnectorState string
	LagMillis      int64
}

// Error is a failure the runner reports before it ends; the code is from a closed list (position_lost, engine_failed, unrepresentable_value, ...).
type Error struct {
	Code    string
	Message string
	// ObserveID is the request the error answers, 0 when it ends the session.
	ObserveID uint64
}

func (e *Error) Error() string { return "cdc runner: " + e.Code + ": " + e.Message }

// Retention is the answer to an Observe request for the retention of the source's log (design section 11).
type Retention struct {
	ID uint64
	// OldestLogTime is the time of the oldest log the source still has; zero when the source does not say.
	OldestLogTime time.Time
	// RetentionSeconds is the source's own setting; -1 when it is not a time (Oracle) or unknown.
	RetentionSeconds int64
	// Detail is the kind's own facts as text (names of the files or the jobs), for the console only.
	Detail map[string]string
}

// Head is the answer to an Observe request for the source's head position (the check of C3 and the target of the level).
type Head struct {
	ID       uint64
	Position cce.Position
	// Text is the head in the text of its kind (a GTID set, an SCN, a log sequence number).
	Text string
	// Detail says where the head was read from when the kind has more than one source (SQL Server: log_end_lsn, or the capture's own max LSN, which lags).
	Detail map[string]string
}

// ObservedStructure is the live structure of a table read by an Observe request (not a structure of the stream: it carries the id of the request and its
// ID field is not used).
type ObservedStructure struct {
	ID        uint64
	Structure *cce.Structure
}

// Observed ends the answers to one Observe request.
type Observed struct{ ID uint64 }

// Unknown is a frame type this version does not know; Type and the raw payload are kept.
type Unknown struct {
	Type string
	Raw  json.RawMessage
}

// ---------------------------------------------------------------------------------------------------- wire shapes

type wirePosition struct {
	Kind     string          `json:"kind"`
	GTID     string          `json:"gtid"`
	Order    string          `json:"order"`
	File     string          `json:"file"`
	Pos      *int64          `json:"pos"`
	Token    json.RawMessage `json:"token"`
	Snapshot bool            `json:"snapshot"`
}

type wireEvent struct {
	Op          string            `json:"op"`
	StructureID int               `json:"structureId"`
	Before      []json.RawMessage `json:"before"`
	After       []json.RawMessage `json:"after"`
	Snapshot    *struct {
		Last  bool   `json:"last"`
		Table string `json:"table"`
	} `json:"snapshot"`
	Ord int `json:"ord"`
}

type wireTxn struct {
	TxnID      string        `json:"txnId"`
	Seq        uint64        `json:"seq"`
	Fragment   int           `json:"fragment"`
	Final      bool          `json:"final"`
	CommitTime int64         `json:"commitTime"`
	Position   *wirePosition `json:"position"`
	Events     []wireEvent   `json:"events"`
}

type wireColumn struct {
	Name       string `json:"name"`
	Ordinal    int    `json:"ordinal"`
	SourceType string `json:"sourceType"`
	Length     int    `json:"length"`
	Precision  int    `json:"precision"`
	Scale      int    `json:"scale"`
	Nullable   bool   `json:"nullable"`
	KeyOrdinal int    `json:"keyOrdinal"`
	Generated  bool   `json:"generated"`
	Unsigned   bool   `json:"unsigned"`
	Charset    string `json:"charset"`
	Identity   bool   `json:"identityAlways"`
}

type wireStructure struct {
	ObserveID   *uint64 `json:"observeId"`
	StructureID int     `json:"structureId"`
	Table       struct {
		Schema string `json:"schema"`
		Name   string `json:"name"`
	} `json:"table"`
	Columns []wireColumn `json:"columns"`
	// FromCatalog is set by a runner that read the structure from the source catalog because the connector had not named the table yet (a truncate first); its types are not the connector's.
	FromCatalog bool `json:"fromCatalog"`
}

// Decode decodes one payload.
func Decode(payload []byte) (Frame, error) {
	var head struct {
		T string `json:"t"`
	}
	if err := json.Unmarshal(payload, &head); err != nil {
		return nil, fmt.Errorf("cdcframe: payload is not JSON: %w", err)
	}
	switch head.T {
	case "hello":
		var w struct {
			CCEVersion      int      `json:"cceVersion"`
			Producer        string   `json:"producer"`
			ProducerVersion string   `json:"producerVersion"`
			Kind            string   `json:"kind"`
			SourceVersion   string   `json:"sourceVersion"`
			SourceID        string   `json:"sourceId"`
			Capabilities    []string `json:"capabilities"`
		}
		if err := json.Unmarshal(payload, &w); err != nil {
			return nil, err
		}
		if w.CCEVersion != cce.Version {
			return nil, fmt.Errorf("cdcframe: the producer speaks CCE version %d, this side %d", w.CCEVersion, cce.Version)
		}
		return cce.Hello{Version: w.CCEVersion, Producer: w.Producer, ProducerVersion: w.ProducerVersion, Kind: cce.Kind(w.Kind),
			SourceVersion: w.SourceVersion, SourceID: w.SourceID, Capabilities: w.Capabilities}, nil
	case "ready":
		var w struct {
			Kind          string   `json:"kind"`
			Capabilities  []string `json:"capabilities"`
			SourceVersion string   `json:"sourceVersion"`
			SourceID      string   `json:"sourceId"`
		}
		if err := json.Unmarshal(payload, &w); err != nil {
			return nil, err
		}
		k, err := kindOf(w.Kind)
		if err != nil {
			return nil, err
		}
		return &Ready{Kind: k, Capabilities: w.Capabilities, SourceVersion: w.SourceVersion, SourceID: w.SourceID}, nil
	case "structure":
		var w wireStructure
		if err := json.Unmarshal(payload, &w); err != nil {
			return nil, err
		}
		s, err := decodeStructure(&w)
		if err != nil {
			return nil, err
		}
		if w.ObserveID != nil {
			return &ObservedStructure{ID: *w.ObserveID, Structure: s}, nil
		}
		return s, nil
	case "txn":
		var w wireTxn
		if err := json.Unmarshal(payload, &w); err != nil {
			return nil, err
		}
		return decodeTxn(&w)
	case "heartbeat":
		var w struct {
			Seq        *uint64       `json:"seq"`
			Position   *wirePosition `json:"position"`
			CommitTime int64         `json:"commitTime"`
		}
		if err := json.Unmarshal(payload, &w); err != nil {
			return nil, err
		}
		if w.Seq == nil {
			return nil, errors.New("cdcframe: heartbeat without a sequence number")
		}
		if w.Position == nil {
			return nil, errors.New("cdcframe: heartbeat without a position")
		}
		pos, err := decodePosition(w.Position, true)
		if err != nil {
			return nil, err
		}
		return &cce.Heartbeat{Position: pos, CommitTime: time.UnixMicro(w.CommitTime).UTC(), Seq: *w.Seq}, nil
	case "schemaChange":
		var w struct {
			Table    string        `json:"table"`
			Kind     string        `json:"kind"`
			Text     string        `json:"text"`
			Position *wirePosition `json:"position"`
		}
		if err := json.Unmarshal(payload, &w); err != nil {
			return nil, err
		}
		sc := &SchemaChange{Table: w.Table, Kind: w.Kind, Text: w.Text}
		if w.Position != nil {
			// a DDL position is informational: it need not parse as the position of a transaction (a snapshot DDL has no order yet)
			if p, err := decodePosition(w.Position, true); err == nil {
				sc.Position = p
			}
		}
		return sc, nil
	case "snapshotMark":
		var w struct {
			Type          string         `json:"type"`
			AggregateType string         `json:"aggregateType"`
			Data          map[string]any `json:"data"`
		}
		if err := json.Unmarshal(payload, &w); err != nil {
			return nil, err
		}
		m := &SnapshotMark{Type: w.Type, AggregateType: w.AggregateType, Data: map[string]string{}}
		for k, v := range w.Data {
			m.Data[k] = fmt.Sprint(v)
		}
		return m, nil
	case "levelReached":
		var x struct {
			Nonce        string `json:"nonce"`
			ReadPosition string `json:"readPosition"`
		}
		if err := json.Unmarshal(payload, &x); err != nil {
			return nil, err
		}
		return &LevelReached{Nonce: x.Nonce, ReadPosition: x.ReadPosition}, nil
	case "journal":
		var x struct {
			Code   string `json:"code"`
			Table  string `json:"table"`
			Column string `json:"column"`
		}
		if err := json.Unmarshal(payload, &x); err != nil {
			return nil, err
		}
		if x.Code != "zero_date_converted" {
			return nil, fmt.Errorf("cdcframe: unknown journal code %q", x.Code)
		}
		return &Journal{Code: x.Code, Table: x.Table, Column: x.Column}, nil
	case "levelUnprovable":
		var x struct {
			Nonce  string `json:"nonce"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(payload, &x); err != nil {
			return nil, err
		}
		return &LevelUnprovable{Nonce: x.Nonce, Reason: x.Reason}, nil
	case "alive":
		var x struct {
			RSS    int64  `json:"rssBytes"`
			Queued int64  `json:"queuedBytes"`
			State  string `json:"connectorState"`
			Lag    int64  `json:"lagMillis"`
		}
		if err := json.Unmarshal(payload, &x); err != nil {
			return nil, err
		}
		return &Alive{RSSBytes: x.RSS, QueuedBytes: x.Queued, ConnectorState: x.State, LagMillis: x.Lag}, nil
	case "error":
		var y struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			ID      uint64 `json:"id"`
		}
		if err := json.Unmarshal(payload, &y); err != nil {
			return nil, err
		}
		return &Error{Code: y.Code, Message: y.Message, ObserveID: y.ID}, nil
	case "retention":
		var x struct {
			ID            uint64            `json:"id"`
			OldestLogTime *int64            `json:"oldestLogTime"`
			RetentionSecs *int64            `json:"retentionSeconds"`
			Detail        map[string]string `json:"detail"`
		}
		if err := json.Unmarshal(payload, &x); err != nil {
			return nil, err
		}
		r := &Retention{ID: x.ID, RetentionSeconds: -1, Detail: x.Detail}
		if x.OldestLogTime != nil {
			r.OldestLogTime = time.UnixMicro(*x.OldestLogTime).UTC()
		}
		if x.RetentionSecs != nil {
			r.RetentionSeconds = *x.RetentionSecs
		}
		return r, nil
	case "head":
		var x struct {
			ID       uint64            `json:"id"`
			Position *wirePosition     `json:"position"`
			Text     string            `json:"text"`
			Detail   map[string]string `json:"detail"`
		}
		if err := json.Unmarshal(payload, &x); err != nil {
			return nil, err
		}
		if x.Position == nil {
			return nil, errors.New("cdcframe: head without a position")
		}
		pos, err := decodePosition(x.Position, true)
		if err != nil {
			return nil, err
		}
		return &Head{ID: x.ID, Position: pos, Text: x.Text, Detail: x.Detail}, nil
	case "observed":
		var x struct {
			ID uint64 `json:"id"`
		}
		if err := json.Unmarshal(payload, &x); err != nil {
			return nil, err
		}
		return &Observed{ID: x.ID}, nil
	}
	if f, ok, err := decodeCutoverFrame(head.T, payload); ok {
		return f, err
	}
	return &Unknown{Type: head.T, Raw: append(json.RawMessage(nil), payload...)}, nil
}

func kindOf(s string) (cce.Kind, error) {
	switch k := cce.Kind(s); k {
	case cce.KindMySQL, cce.KindMariaDB, cce.KindSQLServer, cce.KindOracle, cce.KindDB2, cce.KindPostgres:
		return k, nil
	}
	return "", fmt.Errorf("cdcframe: unknown source kind %q", s)
}

func decodeStructure(w *wireStructure) (*cce.Structure, error) {
	if w.Table.Name == "" {
		return nil, errors.New("cdcframe: structure without a table name")
	}
	s := &cce.Structure{ID: w.StructureID, Table: cce.TableName{Schema: w.Table.Schema, Name: w.Table.Name}, FromCatalog: w.FromCatalog}
	seen := map[int]bool{}
	for i, c := range w.Columns {
		if c.Name == "" {
			return nil, fmt.Errorf("cdcframe: structure %s: column %d has no name", s.Table, i+1)
		}
		if c.KeyOrdinal < 0 || c.KeyOrdinal > len(w.Columns) || (c.KeyOrdinal > 0 && seen[c.KeyOrdinal]) {
			return nil, fmt.Errorf("cdcframe: structure %s: bad key ordinal %d on column %s", s.Table, c.KeyOrdinal, c.Name)
		}
		if c.KeyOrdinal > 0 {
			seen[c.KeyOrdinal] = true
		}
		s.Columns = append(s.Columns, cce.Column{Name: c.Name, Ordinal: c.Ordinal, SourceType: c.SourceType, Length: c.Length, Precision: c.Precision,
			Scale: c.Scale, Nullable: c.Nullable, KeyOrdinal: c.KeyOrdinal, Generated: c.Generated, IdentityAlways: c.Identity, Unsigned: c.Unsigned, Charset: c.Charset})
	}
	for n := 1; n <= len(seen); n++ {
		if !seen[n] {
			return nil, fmt.Errorf("cdcframe: structure %s: the key ordinals are not 1..n", s.Table)
		}
	}
	return s, nil
}

func decodeTxn(w *wireTxn) (*cce.Txn, error) {
	if w.TxnID == "" {
		return nil, errors.New("cdcframe: transaction without an id")
	}
	if w.Seq == 0 {
		return nil, fmt.Errorf("cdcframe: transaction %s without a sequence number", w.TxnID)
	}
	t := &cce.Txn{ID: w.TxnID, Seq: w.Seq, Fragment: w.Fragment, Final: w.Final}
	if w.Final {
		if w.Position == nil {
			return nil, fmt.Errorf("cdcframe: final frame of transaction %s without a position", w.TxnID)
		}
		p, err := decodePosition(w.Position, false)
		if err != nil {
			return nil, fmt.Errorf("cdcframe: transaction %s: %w", w.TxnID, err)
		}
		t.Position = p
		t.CommitTime = time.UnixMicro(w.CommitTime).UTC()
	}
	for i := range w.Events {
		e, err := decodeEvent(&w.Events[i])
		if err != nil {
			return nil, fmt.Errorf("cdcframe: transaction %s event %d: %w", w.TxnID, i, err)
		}
		t.Events = append(t.Events, e)
	}
	return t, nil
}

func decodeEvent(w *wireEvent) (cce.Event, error) {
	e := cce.Event{Ord: w.Ord, StructureID: w.StructureID}
	switch w.Op {
	case "c", "u", "d", "r", "t":
		e.Op = cce.Op(w.Op[0])
	default:
		return e, fmt.Errorf("unknown operation %q", w.Op)
	}
	var err error
	if e.Before, err = decodeRow(w.Before); err != nil {
		return e, fmt.Errorf("before: %w", err)
	}
	if e.After, err = decodeRow(w.After); err != nil {
		return e, fmt.Errorf("after: %w", err)
	}
	switch e.Op {
	case cce.OpInsert, cce.OpRead:
		if e.After == nil {
			return e, errors.New("an insert or a read without an after image")
		}
	case cce.OpUpdate:
		if e.After == nil {
			return e, errors.New("an update without an after image")
		}
	case cce.OpDelete:
		if e.Before == nil {
			return e, errors.New("a delete without a before image")
		}
	}
	if e.Op == cce.OpRead {
		if w.Snapshot == nil {
			return e, errors.New("a snapshot read without its snapshot reference")
		}
		e.Snapshot = &cce.SnapshotRef{ID: w.Snapshot.Table, Last: w.Snapshot.Last}
	}
	return e, nil
}

// decodeRow reads an array whose elements are a string, null or {"unavailable":true}. A missing array is nil.
func decodeRow(raw []json.RawMessage) (cce.Row, error) {
	if raw == nil {
		return nil, nil
	}
	row := make(cce.Row, len(raw))
	for i, r := range raw {
		r = bytes.TrimSpace(r)
		switch {
		case len(r) == 0:
			return nil, fmt.Errorf("value %d is empty", i)
		case r[0] == '"':
			var s string
			if err := json.Unmarshal(r, &s); err != nil {
				return nil, fmt.Errorf("value %d: %w", i, err)
			}
			row[i] = cce.T(s)
		case string(r) == "null":
			row[i] = cce.N
		case r[0] == '{':
			var m struct {
				Unavailable bool `json:"unavailable"`
			}
			dec := json.NewDecoder(bytes.NewReader(r))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&m); err != nil || !m.Unavailable {
				return nil, fmt.Errorf("value %d: an object that is not the unavailable marker", i)
			}
			row[i] = cce.U
		default:
			return nil, fmt.Errorf("value %d is neither text, null nor the unavailable marker", i)
		}
	}
	return row, nil
}

// decodePosition converts the runner's position of a kind into a cce.Position.
//
//   - Token is the runner's offset map, as JSON, unchanged.
//   - MySQL and MariaDB: GTID is the transaction's own GTID in a Txn, and the executed set (the token's "gtids") in a Heartbeat or a Head; without a GTID
//     (a MySQL source without GTID) Order is (binlog file number u32, position u64), 12 bytes.
//   - SQL Server and Db2: Order is the commit LSN, its hex groups joined and decoded (10 bytes for SQL Server, 16 for Db2: the design says 10 for Db2, which
//     is the width of the replication tables' own column, and the connector's commit_lsn has 16).
//   - Oracle: Order is the commit SCN, 8 bytes big-endian.
//
// A snapshot position (snapshot true) has no order of its own for the kinds that have one: the snapshot is applied as reads, and the first transaction of the
// stream is above it. The position of a heartbeat (idle true) is allowed to carry the executed set instead of a GTID.
func decodePosition(w *wirePosition, idle bool) (cce.Position, error) {
	k, err := kindOf(w.Kind)
	if err != nil {
		return cce.Position{}, err
	}
	p := cce.Position{Kind: k, Token: append([]byte(nil), w.Token...)}
	if len(p.Token) > 16<<10 {
		return p, fmt.Errorf("position token of %d bytes is above 16 KiB", len(p.Token))
	}
	var tok map[string]any
	if len(w.Token) > 0 {
		if err := json.Unmarshal(w.Token, &tok); err != nil {
			return p, fmt.Errorf("position token is not an object: %w", err)
		}
	}
	switch k {
	case cce.KindMySQL, cce.KindMariaDB:
		switch {
		case w.GTID != "":
			p.GTID = w.GTID
		case idle || w.Snapshot:
			if s, ok := tok["gtids"].(string); ok {
				p.GTID = s
			}
		}
		if p.GTID == "" && !w.Snapshot && w.File != "" && w.Pos != nil {
			// a source without GTID: the order is the binlog coordinates
			n, err := binlogFileNumber(w.File)
			if err != nil {
				return p, err
			}
			p.Order = make([]byte, 12)
			binary.BigEndian.PutUint32(p.Order, n)
			binary.BigEndian.PutUint64(p.Order[4:], uint64(*w.Pos))
		}
		if p.GTID == "" && p.Order == nil && !w.Snapshot {
			return p, fmt.Errorf("%s position without a GTID and without binlog coordinates", k)
		}
	case cce.KindSQLServer, cce.KindDB2:
		if w.Order != "" {
			b, err := hexGroups(w.Order)
			if err != nil {
				return p, fmt.Errorf("%s commit LSN %q: %w", k, w.Order, err)
			}
			p.Order = b
		} else if !w.Snapshot && !idle {
			return p, fmt.Errorf("%s position without a commit LSN", k)
		}
	case cce.KindOracle:
		if w.Order != "" {
			n, ok := new(big.Int).SetString(w.Order, 10)
			if !ok || n.Sign() < 0 || n.BitLen() > 64 {
				return p, fmt.Errorf("oracle commit SCN %q is not an unsigned 64-bit decimal", w.Order)
			}
			p.Order = make([]byte, 8)
			binary.BigEndian.PutUint64(p.Order, n.Uint64())
		} else if !w.Snapshot && !idle {
			return p, errors.New("oracle position without a commit SCN")
		}
	case cce.KindPostgres:
		return p, errors.New("the runner does not carry PostgreSQL")
	}
	return p, nil
}

func binlogFileNumber(name string) (uint32, error) {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return 0, fmt.Errorf("binlog file name %q has no number", name)
	}
	n, err := strconv.ParseUint(name[i+1:], 10, 32)
	if err != nil {
		return 0, fmt.Errorf("binlog file name %q: %w", name, err)
	}
	return uint32(n), nil
}

// hexGroups decodes "00000027:00000ac8:0002" (colon separated hex groups of even length) into bytes.
func hexGroups(s string) ([]byte, error) {
	s = strings.ReplaceAll(s, ":", "")
	if s == "" || len(s)%2 != 0 {
		return nil, errors.New("not an even number of hex digits")
	}
	return hex.DecodeString(s)
}
