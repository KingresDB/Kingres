// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcframe

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

const goldenGlob = "../../../cdc/runner/testdata/golden/*/*.jsonl"

// legacyHeartbeats lists the corpora recorded before the runner numbered its heartbeats (cce.Heartbeat.Seq); their heartbeats must be refused with exactly
// that reason. Empty a name from this list when the corpus is re-recorded.
var legacyHeartbeats = map[string]bool{}

type corpusStats struct {
	txns, finals, heartbeats, structures, unavailable, reads, truncates, schemaChanges, marks, levels, hellos, observer int
}

func decodeCorpus(t *testing.T, path string) corpusStats {
	t.Helper()
	dir := filepath.Base(filepath.Dir(path))
	kind := strings.SplitN(dir, "-", 2)[0]
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	var st corpusStats
	var lastSeq uint64
	structs := map[int]*cce.Structure{}
	line := 0
	for sc.Scan() {
		line++
		fr, err := Decode(sc.Bytes())
		if err != nil {
			if legacyHeartbeats[dir] && strings.Contains(err.Error(), "heartbeat without a sequence number") {
				st.heartbeats++
				continue
			}
			t.Fatalf("%s:%d: %v", path, line, err)
		}
		switch v := fr.(type) {
		case cce.Hello:
			st.hellos++
			if v.Producer != "runner" || v.Version != cce.Version {
				t.Fatalf("%s:%d: hello %+v", path, line, v)
			}
		case *cce.Structure:
			st.structures++
			structs[v.ID] = v
			if len(v.Columns) == 0 {
				t.Fatalf("%s:%d: structure without columns", path, line)
			}
		case *cce.Heartbeat:
			st.heartbeats++
			if v.Seq == 0 || v.Seq <= lastSeq && lastSeq != 0 && v.Seq != lastSeq+1 {
				t.Fatalf("%s:%d: heartbeat seq %d after %d", path, line, v.Seq, lastSeq)
			}
			lastSeq = v.Seq
			checkPosition(t, path, line, kind, v.Position, true)
			if v.CommitTime.IsZero() || v.CommitTime.Year() < 2026 {
				t.Fatalf("%s:%d: heartbeat time %v", path, line, v.CommitTime)
			}
		case *cce.Txn:
			st.txns++
			if v.Final {
				st.finals++
				if v.Seq != lastSeq+1 && lastSeq != 0 && !legacyHeartbeats[dir] {
					t.Fatalf("%s:%d: seq %d after %d (the counter rises by one)", path, line, v.Seq, lastSeq)
				}
				lastSeq = v.Seq
				checkPosition(t, path, line, kind, v.Position, false)
				if v.CommitTime.IsZero() {
					t.Fatalf("%s:%d: no commit time", path, line)
				}
			}
			for i, e := range v.Events {
				if e.Ord != i && v.Fragment == 0 {
					t.Fatalf("%s:%d: event %d has ord %d", path, line, i, e.Ord)
				}
				if e.Op == cce.OpTruncate {
					st.truncates++
					continue
				}
				s := structs[e.StructureID]
				if s == nil {
					t.Fatalf("%s:%d: event of structure %d that was never described", path, line, e.StructureID)
				}
				for _, r := range []cce.Row{e.Before, e.After} {
					if r != nil && len(r) != len(s.Columns) {
						t.Fatalf("%s:%d: row of %d values for %d columns of %s", path, line, len(r), len(s.Columns), s.Table)
					}
					for _, x := range r {
						if x.State == cce.Unavailable {
							st.unavailable++
						}
					}
				}
				if e.Op == cce.OpRead {
					st.reads++
				}
			}
		case *SchemaChange:
			st.schemaChanges++
		case *SnapshotMark:
			st.marks++
		case *Ready:
			if v.Kind == "" || !v.Has("txnMetadata") || (v.Kind == cce.KindDB2) == v.Has("levelAnswer") {
				t.Fatalf("%s:%d: ready %+v", path, line, v)
			}
		case *Retention, *Head, *ObservedStructure, *Observed, *Catalog, *Writers, *Count, *Rows:
			st.observer++
		case *LevelReached:
			st.levels++
			if v.Nonce == "" || v.ReadPosition == "" {
				t.Fatalf("%s:%d: level answer %+v", path, line, v)
			}
		case *LevelUnprovable: // only Db2 answers a level frame so (P25-17)
			if kind != string(cce.KindDB2) || v.Nonce == "" || v.Reason == "" {
				t.Fatalf("%s:%d: level unprovable %+v for %s", path, line, v, kind)
			}
		case *Unknown:
			t.Fatalf("%s:%d: frame type %q is not known to the decoder", path, line, v.Type)
		default:
			t.Fatalf("%s:%d: unexpected %T", path, line, fr)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return st
}

func checkPosition(t *testing.T, path string, line int, kind string, p cce.Position, idle bool) {
	t.Helper()
	if string(p.Kind) != kind {
		t.Fatalf("%s:%d: position kind %s in a %s corpus", path, line, p.Kind, kind)
	}
	if len(p.Token) == 0 {
		t.Fatalf("%s:%d: position without a token", path, line)
	}
	switch p.Kind {
	case cce.KindMySQL, cce.KindMariaDB:
		if p.GTID == "" {
			t.Fatalf("%s:%d: %s position without a GTID", path, line, kind)
		}
		if !idle && strings.ContainsAny(p.GTID, ",") && p.Kind == cce.KindMySQL {
			t.Fatalf("%s:%d: a transaction's GTID is its own, not a set: %q", path, line, p.GTID)
		}
	case cce.KindSQLServer:
		if p.Order != nil && len(p.Order) != 10 {
			t.Fatalf("%s:%d: sqlserver order of %d bytes", path, line, len(p.Order))
		}
	case cce.KindOracle:
		if p.Order != nil && len(p.Order) != 8 {
			t.Fatalf("%s:%d: oracle order of %d bytes", path, line, len(p.Order))
		}
		if len(p.Ties) != 0 {
			t.Fatalf("%s:%d: ties belong to the progress, not to a transaction's position", path, line)
		}
	case cce.KindDB2:
		if p.Order != nil && len(p.Order) != 16 {
			t.Fatalf("%s:%d: db2 order of %d bytes", path, line, len(p.Order))
		}
	}
}

func TestGoldenCorpora(t *testing.T) {
	files, err := filepath.Glob(goldenGlob)
	if err != nil || len(files) == 0 {
		t.Fatalf("no golden files (%v)", err)
	}
	kinds := map[string]bool{}
	total := corpusStats{}
	for _, f := range files {
		f := f
		name := filepath.Base(filepath.Dir(f)) + "/" + filepath.Base(f)
		t.Run(name, func(t *testing.T) {
			st := decodeCorpus(t, f)
			if strings.Contains(name, "/observer") {
				if st.observer < 2 { // the sequence corpora hold one catalog frame and its observed
					t.Fatalf("observer corpus too thin: %+v", st)
				}
				return
			}
			if st.hellos != 1 || (st.finals == 0 && st.levels == 0) || (st.structures == 0 && st.levels == 0) {
				t.Fatalf("corpus too thin: %+v", st)
			}
			total.unavailable += st.unavailable
			total.heartbeats += st.heartbeats
			total.reads += st.reads
			total.levels += st.levels
			total.finals += st.finals
		})
		kinds[strings.SplitN(filepath.Base(filepath.Dir(f)), "-", 2)[0]] = true
	}
	for _, k := range []string{"mysql", "mariadb", "sqlserver", "oracle", "db2"} {
		if !kinds[k] {
			t.Errorf("no golden corpus for %s", k)
		}
	}
	if total.unavailable == 0 {
		t.Error("no corpus carries the unavailable marker")
	}
	if total.heartbeats == 0 || total.reads == 0 || total.levels == 0 {
		t.Errorf("the corpora lack heartbeats, snapshot reads or level answers: %+v", total)
	}
}

func decode(t *testing.T, s string) Frame {
	t.Helper()
	f, err := Decode([]byte(s))
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return f
}

func TestPositionPerKind(t *testing.T) {
	// SQL Server: the commit LSN, 10 bytes
	h := decode(t, `{"t":"heartbeat","seq":4,"commitTime":1797000000000000,"position":{"kind":"sqlserver","order":"00000027:00000ac8:0002","token":{"commit_lsn":"00000027:00000ac8:0002"}}}`).(*cce.Heartbeat)
	if h.Seq != 4 || !bytes.Equal(h.Position.Order, []byte{0, 0, 0, 0x27, 0, 0, 0x0a, 0xc8, 0, 2}) {
		t.Fatalf("%+v", h)
	}
	if !h.CommitTime.Equal(time.UnixMicro(1797000000000000)) {
		t.Fatal(h.CommitTime)
	}
	// Oracle: the SCN in 8 bytes, big endian
	h = decode(t, `{"t":"heartbeat","seq":5,"commitTime":1,"position":{"kind":"oracle","order":"2310068","token":{"scn":"2310060"}}}`).(*cce.Heartbeat)
	if v := binary.BigEndian.Uint64(h.Position.Order); v != 2310068 {
		t.Fatal(v)
	}
	// the order compares as bytes in the order of the numbers
	a := decode(t, `{"t":"heartbeat","seq":6,"commitTime":1,"position":{"kind":"oracle","order":"255","token":{}}}`).(*cce.Heartbeat)
	b := decode(t, `{"t":"heartbeat","seq":7,"commitTime":1,"position":{"kind":"oracle","order":"256","token":{}}}`).(*cce.Heartbeat)
	if bytes.Compare(a.Position.Order, b.Position.Order) >= 0 {
		t.Fatal("255 must sort before 256")
	}
	// MySQL without GTID: file number and position
	x := decode(t, `{"t":"txn","txnId":"pos-mysql-bin.000012:154","seq":1,"fragment":0,"final":true,"commitTime":5,"position":{"kind":"mysql","file":"mysql-bin.000012","pos":154,"token":{"file":"mysql-bin.000012","pos":154}},"events":[]}`).(*cce.Txn)
	if len(x.Position.Order) != 12 || binary.BigEndian.Uint32(x.Position.Order) != 12 || binary.BigEndian.Uint64(x.Position.Order[4:]) != 154 || x.Position.GTID != "" {
		t.Fatalf("%+v", x.Position)
	}
	// a snapshot position of SQL Server has no order
	x = decode(t, `{"t":"txn","txnId":"snapshot-1","seq":1,"fragment":0,"final":true,"commitTime":5,"position":{"kind":"sqlserver","snapshot":true,"token":{"snapshot":"TRUE"}},"events":[]}`).(*cce.Txn)
	if x.Position.Order != nil {
		t.Fatal("a snapshot has no order")
	}
	// MySQL transaction: its own GTID; heartbeat: the executed set
	x = decode(t, `{"t":"txn","txnId":"u:13","seq":2,"fragment":0,"final":true,"commitTime":5,"position":{"kind":"mysql","gtid":"u:13","token":{"gtids":"u:1-12"}},"events":[]}`).(*cce.Txn)
	if x.Position.GTID != "u:13" {
		t.Fatal(x.Position.GTID)
	}
	h = decode(t, `{"t":"heartbeat","seq":3,"commitTime":5,"position":{"kind":"mariadb","token":{"gtids":"0-2-46","file":"m.000002","pos":9},"file":"m.000002","pos":9}}`).(*cce.Heartbeat)
	if h.Position.GTID != "0-2-46" {
		t.Fatal(h.Position.GTID)
	}
}

func TestRowsAndMarker(t *testing.T) {
	x := decode(t, `{"t":"txn","txnId":"t","seq":1,"fragment":0,"final":true,"commitTime":1,"position":{"kind":"db2","order":"00000000:000025c9:0000000000054961","token":{}},"events":[{"op":"c","structureId":1,"after":["1",null,{"unavailable":true},""],"ord":0}]}`).(*cce.Txn)
	r := x.Events[0].After
	if r[0] != cce.T("1") || r[1] != cce.N || r[2] != cce.U || r[3] != cce.T("") {
		t.Fatalf("%+v", r)
	}
	if len(x.Position.Order) != 16 {
		t.Fatal(len(x.Position.Order))
	}
}

func TestRefusals(t *testing.T) {
	bad := map[string]string{
		"not json":                  `{`,
		"heartbeat without seq":     `{"t":"heartbeat","commitTime":1,"position":{"kind":"mysql","gtid":"a:1","token":{}}}`,
		"final without position":    `{"t":"txn","txnId":"t","seq":1,"final":true,"events":[]}`,
		"no seq":                    `{"t":"txn","txnId":"t","final":true,"position":{"kind":"mysql","gtid":"a:1","token":{}},"events":[]}`,
		"unknown op":                `{"t":"txn","txnId":"t","seq":1,"final":false,"events":[{"op":"x","structureId":1}]}`,
		"insert without after":      `{"t":"txn","txnId":"t","seq":1,"final":false,"events":[{"op":"c","structureId":1}]}`,
		"delete without before":     `{"t":"txn","txnId":"t","seq":1,"final":false,"events":[{"op":"d","structureId":1,"after":["1"]}]}`,
		"read without snapshot":     `{"t":"txn","txnId":"t","seq":1,"final":false,"events":[{"op":"r","structureId":1,"after":["1"]}]}`,
		"a number as a value":       `{"t":"txn","txnId":"t","seq":1,"final":false,"events":[{"op":"c","structureId":1,"after":[1]}]}`,
		"another object as a value": `{"t":"txn","txnId":"t","seq":1,"final":false,"events":[{"op":"c","structureId":1,"after":[{"unavailable":false}]}]}`,
		"bad sqlserver lsn":         `{"t":"heartbeat","seq":1,"commitTime":1,"position":{"kind":"sqlserver","order":"zz","token":{}}}`,
		"oracle scn over 64 bits":   `{"t":"heartbeat","seq":1,"commitTime":1,"position":{"kind":"oracle","order":"18446744073709551616","token":{}}}`,
		"position of postgres":      `{"t":"heartbeat","seq":1,"commitTime":1,"position":{"kind":"postgres","token":{}}}`,
		"unknown kind":              `{"t":"ready","kind":"sybase","capabilities":[]}`,
		"other protocol version":    `{"t":"hello","cceVersion":2,"producer":"runner"}`,
		"duplicate key ordinal":     `{"t":"structure","structureId":1,"table":{"schema":"s","name":"t"},"columns":[{"name":"a","keyOrdinal":1},{"name":"b","keyOrdinal":1}]}`,
		"gap in key ordinals":       `{"t":"structure","structureId":1,"table":{"schema":"s","name":"t"},"columns":[{"name":"a","keyOrdinal":2}]}`,
		"mysql without coordinates": `{"t":"txn","txnId":"t","seq":1,"final":true,"commitTime":1,"position":{"kind":"mysql","token":{}},"events":[]}`,
	}
	for name, s := range bad {
		if f, err := Decode([]byte(s)); err == nil {
			t.Errorf("%s: decoded as %T", name, f)
		}
	}
}

func TestUnknownFrameIsKept(t *testing.T) {
	u, ok := decode(t, `{"t":"future","x":1}`).(*Unknown)
	if !ok || u.Type != "future" || !strings.Contains(string(u.Raw), `"x":1`) {
		t.Fatalf("%+v", u)
	}
}

func TestStructureMapsEveryField(t *testing.T) {
	s := decode(t, `{"t":"structure","structureId":3,"table":{"schema":"src","name":"t1"},"columns":[{"name":"id","ordinal":1,"sourceType":"INT","nullable":false,"keyOrdinal":1,"unsigned":true},{"name":"v","ordinal":2,"sourceType":"VARCHAR","length":50,"precision":50,"nullable":true,"charset":"utf8mb4","generated":true}]}`).(*cce.Structure)
	if s.ID != 3 || s.Table.String() != "src.t1" || len(s.Key()) != 1 || !s.Columns[0].Unsigned || s.Columns[1].Charset != "utf8mb4" || !s.Columns[1].Generated || s.Columns[1].Length != 50 {
		t.Fatalf("%+v", s)
	}
}

func TestObserverAnswers(t *testing.T) {
	r := decode(t, `{"t":"retention","id":7,"oldestLogTime":1797000000000000,"retentionSeconds":259200,"detail":{"file":"mysql-bin.000001"}}`).(*Retention)
	if r.ID != 7 || r.RetentionSeconds != 259200 || r.OldestLogTime.IsZero() || r.Detail["file"] == "" {
		t.Fatalf("%+v", r)
	}
	r = decode(t, `{"t":"retention","id":8}`).(*Retention)
	if !r.OldestLogTime.IsZero() || r.RetentionSeconds != -1 {
		t.Fatalf("%+v", r)
	}
	h := decode(t, `{"t":"head","id":7,"text":"2315358","position":{"kind":"oracle","order":"2315358","token":{"scn":"2315358"}}}`).(*Head)
	if h.ID != 7 || h.Text != "2315358" || len(h.Position.Order) != 8 {
		t.Fatalf("%+v", h)
	}
	if o := decode(t, `{"t":"observed","id":7}`).(*Observed); o.ID != 7 {
		t.Fatal(o)
	}
}

func TestReadyAndLevelFrames(t *testing.T) {
	rd := decode(t, `{"t":"ready","kind":"db2","capabilities":["txnMetadata"]}`).(*Ready)
	if rd.Has("levelAnswer") || !rd.Has("txnMetadata") {
		t.Fatal(rd)
	}
	h := rd.ApplyTo(cce.Hello{Version: 1, Producer: "runner"})
	if h.Kind != cce.KindDB2 || len(h.Capabilities) != 1 {
		t.Fatal(h)
	}
	u := decode(t, `{"t":"levelUnprovable","nonce":"n1","reason":"db2_no_heartbeat"}`).(*LevelUnprovable)
	if u.Nonce != "n1" || u.Reason != "db2_no_heartbeat" {
		t.Fatal(u)
	}
}

func TestFramingRoundTripAndBounds(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf, 1024)
	for _, f := range []any{NewHello(), NewAck(5), NewLevel("n", "0-1-5"), Keepalive} {
		if err := w.Write(f); err != nil {
			t.Fatal(err)
		}
	}
	rd := NewReader(&buf, 1024)
	var types []string
	for {
		b, err := rd.Payload()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, string(b[6:6+strings.IndexByte(string(b[6:]), '"')]))
	}
	if strings.Join(types, ",") != "hello,ack,level,keepalive" {
		t.Fatal(types)
	}
	// a frame above the bound is refused on both sides
	if err := NewWriter(io.Discard, 8).Write(NewHello()); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("writer: %v", err)
	}
	big := []byte{0, 0, 4, 1} // 1025 bytes announced
	if _, err := NewReader(bytes.NewReader(big), 1024).Payload(); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("reader: %v", err)
	}
	// the limit of the setting is 64 MiB whatever is asked
	if NewReader(nil, 1<<30).max != MaxFrameLimit {
		t.Fatal("the bound must be capped")
	}
	// a cut inside a frame is an unexpected end, a cut between frames is a clean end
	cut := []byte{0, 0, 0, 10, '{', '"'}
	if _, err := NewReader(bytes.NewReader(cut), 0).Payload(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("cut: %v", err)
	}
	if _, err := NewReader(bytes.NewReader([]byte{0, 0}), 0).Payload(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("cut length: %v", err)
	}
	if _, err := NewReader(bytes.NewReader(nil), 0).Payload(); err != io.EOF {
		t.Fatalf("empty: %v", err)
	}
}

func TestStartFrameCarriesToken(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf, 0)
	if err := w.Write(NewStart(cce.KindMySQL, "m1", []byte(`{"file":"a","pos":1}`), map[string]any{"host": "h"})); err != nil {
		t.Fatal(err)
	}
	b, _ := NewReader(&buf, 0).Payload()
	if !strings.Contains(string(b), `"token":{"file":"a","pos":1}`) || !strings.Contains(string(b), `"kind":"mysql"`) {
		t.Fatal(string(b))
	}
	buf.Reset()
	_ = w.Write(NewStart(cce.KindMySQL, "m1", nil, map[string]any{}))
	b, _ = NewReader(&buf, 0).Payload()
	if strings.Contains(string(b), "token") {
		t.Fatal("a first start has no token")
	}
}

func TestAJournalFrameIsDecodedAndItsCodesAreClosed(t *testing.T) {
	j := decode(t, `{"t":"journal","code":"zero_date_converted","table":"src.items","column":"d"}`).(*Journal)
	if j.Code != "zero_date_converted" || j.Table != "src.items" || j.Column != "d" {
		t.Errorf("%+v", j)
	}
	if _, err := Decode([]byte(`{"t":"journal","code":"anything","table":"a","column":"b"}`)); err == nil {
		t.Error("an unknown journal code is refused")
	}
}
