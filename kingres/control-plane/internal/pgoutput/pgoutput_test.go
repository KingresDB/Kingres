// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgoutput

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"reflect"
	"runtime"
	"testing"
	"time"
)

// enc builds messages in the wire format, the way the server writes them.
type enc struct{ b bytes.Buffer }

func (e *enc) u8(v byte) *enc    { e.b.WriteByte(v); return e }
func (e *enc) u16(v uint16) *enc { _ = binary.Write(&e.b, binary.BigEndian, v); return e }
func (e *enc) u32(v uint32) *enc { _ = binary.Write(&e.b, binary.BigEndian, v); return e }
func (e *enc) u64(v uint64) *enc { _ = binary.Write(&e.b, binary.BigEndian, v); return e }
func (e *enc) cs(s string) *enc  { e.b.WriteString(s); e.b.WriteByte(0); return e }
func (e *enc) raw(p []byte) *enc { e.b.Write(p); return e }
func (e *enc) bytes() []byte     { return append([]byte(nil), e.b.Bytes()...) }

func text(s string) []byte { return (&enc{}).u8('t').u32(uint32(len(s))).raw([]byte(s)).bytes() }

func tuple(fields ...[]byte) []byte {
	e := (&enc{}).u16(uint16(len(fields)))
	for _, f := range fields {
		e.raw(f)
	}
	return e.bytes()
}

var (
	null      = []byte{'n'}
	unchanged = []byte{'u'}
)

func relationMsg(id uint32) []byte {
	return (&enc{}).u8('R').u32(id).cs("public").cs("orders").u8('d').u16(3).
		u8(1).cs("id").u32(23).u32(0xFFFFFFFF).
		u8(0).cs("note").u32(25).u32(0xFFFFFFFF).
		u8(0).cs("amount").u32(1700).u32(0x00060004).bytes()
}

func mustDecode(t *testing.T, d *Decoder, b []byte) Message {
	t.Helper()
	m, err := d.Decode(b)
	if err != nil {
		t.Fatalf("%q: %v", b, err)
	}
	return m
}

func TestEveryMessageOfProtocolVersionOne(t *testing.T) {
	d := NewDecoder()
	ts := Micros(time.Date(2026, 12, 2, 10, 0, 0, 5000, time.UTC))
	if m := mustDecode(t, d, (&enc{}).u8('B').u64(0x16B3748).u64(uint64(ts)).u32(742).bytes()); !reflect.DeepEqual(m,
		Begin{FinalLSN: 0x16B3748, Time: Time(ts), XID: 742}) {
		t.Errorf("begin: %+v", m)
	}
	if m := mustDecode(t, d, (&enc{}).u8('C').u8(0).u64(0x16B3748).u64(0x16B3778).u64(uint64(ts)).bytes()); !reflect.DeepEqual(m,
		Commit{CommitLSN: 0x16B3748, EndLSN: 0x16B3778, Time: Time(ts)}) {
		t.Errorf("commit: %+v", m)
	}
	if m := mustDecode(t, d, (&enc{}).u8('O').u64(77).cs("origin-1").bytes()); !reflect.DeepEqual(m, Origin{CommitLSN: 77, Name: "origin-1"}) {
		t.Errorf("origin: %+v", m)
	}
	rel := mustDecode(t, d, relationMsg(16385)).(*Relation)
	if rel.ID != 16385 || rel.Namespace != "public" || rel.Name != "orders" || rel.Identity != IdentityDefault || len(rel.Columns) != 3 ||
		!rel.Columns[0].Key || rel.Columns[1].Key || rel.Columns[2].Name != "amount" || rel.Columns[2].TypeOID != 1700 || rel.Columns[2].TypeMod != 0x00060004 || rel.Columns[0].TypeMod != -1 {
		t.Errorf("relation: %+v", rel)
	}
	if got, ok := d.Relation(16385); !ok || got != rel {
		t.Error("the relation is not remembered")
	}
	if m := mustDecode(t, d, (&enc{}).u8('Y').u32(16400).cs("public").cs("mood").bytes()); !reflect.DeepEqual(m, Type{OID: 16400, Namespace: "public", Name: "mood"}) {
		t.Errorf("type: %+v", m)
	}
	ins := mustDecode(t, d, (&enc{}).u8('I').u32(16385).u8('N').raw(tuple(text("42"), null, text("12.50"))).bytes()).(Insert)
	if ins.Relation != 16385 || len(ins.New) != 3 || string(ins.New[0].Data) != "42" || ins.New[1].Kind != KindNull || ins.New[1].Data != nil || string(ins.New[2].Data) != "12.50" {
		t.Errorf("insert: %+v", ins)
	}
	// An update with no old tuple, with the old key, and with the whole old row; a value that did not change is not sent.
	u1 := mustDecode(t, d, (&enc{}).u8('U').u32(16385).u8('N').raw(tuple(text("42"), unchanged, text("1"))).bytes()).(Update)
	if u1.OldKind != 0 || u1.Old != nil || u1.New[1].Kind != KindUnchanged {
		t.Errorf("update: %+v", u1)
	}
	u2 := mustDecode(t, d, (&enc{}).u8('U').u32(16385).u8('K').raw(tuple(text("42"), null, null)).u8('N').raw(tuple(text("43"), text("x"), text("1"))).bytes()).(Update)
	if u2.OldKind != 'K' || string(u2.Old[0].Data) != "42" || string(u2.New[0].Data) != "43" {
		t.Errorf("update with a key: %+v", u2)
	}
	u3 := mustDecode(t, d, (&enc{}).u8('U').u32(16385).u8('O').raw(tuple(text("42"), text("a"), text("1"))).u8('N').raw(tuple(text("42"), text("b"), text("1"))).bytes()).(Update)
	if u3.OldKind != 'O' || string(u3.Old[1].Data) != "a" || string(u3.New[1].Data) != "b" {
		t.Errorf("update with the old row: %+v", u3)
	}
	del := mustDecode(t, d, (&enc{}).u8('D').u32(16385).u8('K').raw(tuple(text("42"), null, null)).bytes()).(Delete)
	if del.OldKind != 'K' || string(del.Old[0].Data) != "42" {
		t.Errorf("delete: %+v", del)
	}
	if m := mustDecode(t, d, (&enc{}).u8('T').u32(2).u8(3).u32(16385).u32(16390).bytes()); !reflect.DeepEqual(m,
		Truncate{Cascade: true, RestartIdentity: true, Relations: []uint32{16385, 16390}}) {
		t.Errorf("truncate: %+v", m)
	}
	if m := mustDecode(t, d, (&enc{}).u8('M').u8(1).u64(99).cs("app").u32(3).raw([]byte("abc")).bytes()); !reflect.DeepEqual(m,
		LogicalMessage{Transactional: true, LSN: 99, Prefix: "app", Content: []byte("abc")}) {
		t.Errorf("message: %+v", m)
	}
	// A binary field (a stream that asked for binary), and a text that holds a zero byte inside its length.
	d.Binary = true
	bin := mustDecode(t, d, (&enc{}).u8('I').u32(16385).u8('N').raw(tuple([]byte{'b', 0, 0, 0, 2, 0xFF, 0x00}, text("a\x00b"), null)).bytes()).(Insert)
	if bin.New[0].Kind != KindBinary || !bytes.Equal(bin.New[0].Data, []byte{0xFF, 0}) || string(bin.New[1].Data) != "a\x00b" {
		t.Errorf("fields: %+v", bin.New)
	}
}

// Every message that is cut at any byte is an error, never a panic and never a message; so is a message with a byte too many.
func TestEveryCutAndEveryExtraByteIsAnError(t *testing.T) {
	setup := NewDecoder()
	mustDecode(t, setup, relationMsg(16385))
	msgs := [][]byte{
		(&enc{}).u8('B').u64(1).u64(2).u32(3).bytes(),
		(&enc{}).u8('C').u8(0).u64(1).u64(2).u64(3).bytes(),
		(&enc{}).u8('O').u64(77).cs("o").bytes(),
		relationMsg(16385),
		(&enc{}).u8('Y').u32(1).cs("a").cs("b").bytes(),
		(&enc{}).u8('I').u32(16385).u8('N').raw(tuple(text("42"), null, text("1"))).bytes(),
		(&enc{}).u8('U').u32(16385).u8('K').raw(tuple(text("1"), null, null)).u8('N').raw(tuple(text("2"), text("x"), text("1"))).bytes(),
		(&enc{}).u8('D').u32(16385).u8('O').raw(tuple(text("1"), text("x"), text("1"))).bytes(),
		(&enc{}).u8('T').u32(1).u8(0).u32(16385).bytes(),
		(&enc{}).u8('M').u8(0).u64(1).cs("p").u32(2).raw([]byte("hi")).bytes(),
	}
	for _, m := range msgs {
		d := cloneDecoder(setup)
		if _, err := d.Decode(m); err != nil {
			t.Fatalf("the whole message %q: %v", m, err)
		}
		for n := 0; n < len(m); n++ {
			d := cloneDecoder(setup)
			got, err := d.Decode(m[:n])
			if err == nil || got != nil {
				t.Errorf("%q cut at %d decoded as %+v", m[0:1], n, got)
			}
		}
		d = cloneDecoder(setup)
		if _, err := d.Decode(append(append([]byte(nil), m...), 0)); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%q with a byte too many: %v", m[0:1], err)
		}
	}
}

func cloneDecoder(d *Decoder) *Decoder {
	c := NewDecoder()
	for k, v := range d.rels {
		c.rels[k] = v
	}
	return c
}

// A length that is a lie is refused before anything is allocated for it.
func TestLiesAboutLengthsAreRefused(t *testing.T) {
	d := NewDecoder()
	mustDecode(t, d, relationMsg(16385))
	for name, m := range map[string][]byte{
		"a field of 2 GB":              (&enc{}).u8('I').u32(16385).u8('N').u16(3).u8('t').u32(0x7FFFFFFF).bytes(),
		"a field of negative length":   (&enc{}).u8('I').u32(16385).u8('N').u16(3).u8('t').u32(0xFFFFFFFF).bytes(),
		"a field longer than the rest": (&enc{}).u8('I').u32(16385).u8('N').u16(3).u8('t').u32(1000).raw([]byte("abc")).bytes(),
		"a tuple of 65535 columns":     (&enc{}).u8('I').u32(16385).u8('N').u16(0xFFFF).bytes(),
		"more columns than the table":  (&enc{}).u8('I').u32(16385).u8('N').raw(tuple(null, null, null, null)).bytes(),
		"fewer columns than the table": (&enc{}).u8('I').u32(16385).u8('N').raw(tuple(null)).bytes(),
		"a relation of 65535 columns":  (&enc{}).u8('R').u32(5).cs("a").cs("b").u8('d').u16(0xFFFF).bytes(),
		"a relation of 3000 columns":   (&enc{}).u8('R').u32(5).cs("a").cs("b").u8('d').u16(3000).bytes(),
		"a truncate of 2^31 tables":    (&enc{}).u8('T').u32(0x7FFFFFFF).u8(0).bytes(),
		"a truncate of -1 tables":      (&enc{}).u8('T').u32(0xFFFFFFFF).u8(0).bytes(),
		"a message of 2 GB":            (&enc{}).u8('M').u8(0).u64(1).cs("p").u32(0x7FFFFFFF).bytes(),
		"a text with no end":           (&enc{}).u8('O').u64(1).raw([]byte("abc")).bytes(),
		"a field of an unknown kind":   (&enc{}).u8('I').u32(16385).u8('N').u16(3).u8('x').bytes(),
		"an insert without N":          (&enc{}).u8('I').u32(16385).u8('Q').raw(tuple(null, null, null)).bytes(),
		"an update without N":          (&enc{}).u8('U').u32(16385).u8('Q').raw(tuple(null, null, null)).bytes(),
		"a delete without a key":       (&enc{}).u8('D').u32(16385).u8('N').raw(tuple(null, null, null)).bytes(),
		"a relation never described":   (&enc{}).u8('I').u32(99).u8('N').raw(tuple(null)).bytes(),
		"a replica identity unknown":   (&enc{}).u8('R').u32(5).cs("a").cs("b").u8('z').u16(0).bytes(),
	} {
		if got, err := d.Decode(m); err == nil || got != nil || !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	if _, err := d.Decode(nil); !errors.Is(err, ErrCorrupt) {
		t.Errorf("an empty message: %v", err)
	}
	// The messages of a later protocol version are not guessed at.
	for _, tag := range []byte{'S', 'E', 'c', 'A', 'P', 'Z', 0, 0xFF} {
		if _, err := d.Decode([]byte{tag, 0, 0, 0, 0}); !errors.Is(err, ErrUnsupported) {
			t.Errorf("type %q: %v", tag, err)
		}
	}
}

// A relation that fails to decode does not replace the one that is known, and a changed relation replaces it.
func TestARelationIsReplacedOnlyByAValidOne(t *testing.T) {
	d := NewDecoder()
	first := mustDecode(t, d, relationMsg(7)).(*Relation)
	bad := append(relationMsg(7), 0xAA)
	if _, err := d.Decode(bad); err == nil {
		t.Fatal("a relation with a byte too many")
	}
	if got, _ := d.Relation(7); got != first {
		t.Error("a relation that failed replaced the known one")
	}
	wider := (&enc{}).u8('R').u32(7).cs("public").cs("orders").u8('f').u16(1).u8(1).cs("id").u32(23).u32(0xFFFFFFFF).bytes()
	second := mustDecode(t, d, wider).(*Relation)
	if got, _ := d.Relation(7); got != second || got.Identity != IdentityFull || len(got.Columns) != 1 {
		t.Errorf("the changed relation is not the one in force: %+v", got)
	}
	// A tuple of the old shape no longer fits.
	if _, err := d.Decode((&enc{}).u8('I').u32(7).u8('N').raw(tuple(null, null, null)).bytes()); err == nil {
		t.Error("a tuple of the old relation was accepted")
	}
}

func TestDataIsCopiedOutOfTheMessage(t *testing.T) {
	d := NewDecoder()
	mustDecode(t, d, relationMsg(1))
	msg := (&enc{}).u8('I').u32(1).u8('N').raw(tuple(text("42"), text("note"), null)).bytes()
	m := mustDecode(t, d, msg).(Insert)
	for i := range msg {
		msg[i] = 'X'
	}
	if string(m.New[0].Data) != "42" || string(m.New[1].Data) != "note" {
		t.Errorf("the decoded tuple points into the buffer: %+v", m.New)
	}
}

func TestLSNAndTime(t *testing.T) {
	for _, s := range []string{"0/0", "0/16B3748", "1/0", "FFFFFFFF/FFFFFFFF"} {
		l, err := ParseLSN(s)
		if err != nil || l.String() != s {
			t.Errorf("%s: %v %v", s, l, err)
		}
	}
	for _, s := range []string{"", "1", "g/1", "1/g", "100000000/0", "1/100000000", "/"} {
		if _, err := ParseLSN(s); err == nil {
			t.Errorf("%q parsed", s)
		}
	}
	now := time.Date(2026, 12, 2, 10, 11, 12, 345678000, time.UTC)
	if got := Time(Micros(now)); !got.Equal(now) {
		t.Errorf("%v", got)
	}
	if !Time(0).Equal(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Error("the epoch of PostgreSQL is 2000-01-01")
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(relationMsg(1))
	f.Add((&enc{}).u8('B').u64(1).u64(2).u32(3).bytes())
	f.Add((&enc{}).u8('I').u32(1).u8('N').raw(tuple(text("42"), null, text("1"))).bytes())
	f.Add((&enc{}).u8('U').u32(1).u8('K').raw(tuple(text("1"), null, null)).u8('N').raw(tuple(text("2"), unchanged, text("1"))).bytes())
	f.Add((&enc{}).u8('D').u32(1).u8('O').raw(tuple(text("1"), text("x"), text("1"))).bytes())
	f.Add((&enc{}).u8('T').u32(1).u8(1).u32(1).bytes())
	f.Add((&enc{}).u8('M').u8(1).u64(1).cs("p").u32(2).raw([]byte("hi")).bytes())
	f.Fuzz(func(t *testing.T, b []byte) {
		d := NewDecoder()
		_, _ = d.Decode(relationMsg(1))
		m, err := d.Decode(b)
		if (m == nil) == (err == nil) {
			t.Fatalf("a message and an error together or neither: %v %v", m, err)
		}
		_, _ = ParseCopyData(b)
	})
}

// A message that claims a gigabyte does not make the decoder allocate it: the length is checked against the bytes that are left first.
func TestALieAllocatesNothing(t *testing.T) {
	d := NewDecoder()
	mustDecode(t, d, relationMsg(16385))
	lies := [][]byte{
		(&enc{}).u8('I').u32(16385).u8('N').u16(3).u8('t').u32(MaxFieldBytes).bytes(),
		(&enc{}).u8('M').u8(0).u64(1).cs("p").u32(MaxFieldBytes).bytes(),
		(&enc{}).u8('T').u32(MaxTruncated).u8(0).bytes(),
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := 0; i < 20; i++ {
		for _, m := range lies {
			if _, err := d.Decode(m); err == nil {
				t.Fatal("a lie was decoded")
			}
		}
	}
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 8<<20 {
		t.Errorf("the decoder allocated %d bytes for messages of a few bytes", got)
	}
}

// What is remembered is bounded: past the number of relations or of columns the stream is refused, and a changed relation does not count twice.
func TestWhatTheDecoderRemembersIsBounded(t *testing.T) {
	d := NewDecoder()
	one := func(id uint32) []byte {
		return (&enc{}).u8('R').u32(id).cs("p").cs("t").u8('d').u16(1).u8(0).cs("c").u32(23).u32(0xFFFFFFFF).bytes()
	}
	for i := uint32(0); i < MaxRelations; i++ {
		if _, err := d.Decode(one(i)); err != nil {
			t.Fatalf("relation %d: %v", i, err)
		}
	}
	if _, err := d.Decode(one(MaxRelations + 1)); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a relation past the bound: %v", err)
	}
	if _, ok := d.Relation(MaxRelations + 1); ok {
		t.Error("it was remembered")
	}
	// A relation that is described again replaces its place.
	if _, err := d.Decode(one(5)); err != nil {
		t.Errorf("a relation described again: %v", err)
	}
	// Columns: wide relations fill the bound before the count of relations does.
	d = NewDecoder()
	wide := func(id uint32) []byte {
		e := (&enc{}).u8('R').u32(id).cs("p").cs("t").u8('d').u16(MaxColumns)
		for i := 0; i < MaxColumns; i++ {
			e.u8(0).cs("c").u32(23).u32(0)
		}
		return e.bytes()
	}
	var failedAt uint32
	for i := uint32(0); i < 1000; i++ {
		if _, err := d.Decode(wide(i)); err != nil {
			failedAt = i
			break
		}
	}
	if failedAt == 0 || int(failedAt)*MaxColumns > MaxRememberedColumns || (int(failedAt)+1)*MaxColumns <= MaxRememberedColumns {
		t.Errorf("the columns bound failed at relation %d", failedAt)
	}
}

// A value that is never unchanged, and a binary field that was not asked for, are refused where they stand.
func TestFieldKindsWhereTheyAreNotAllowed(t *testing.T) {
	d := NewDecoder()
	mustDecode(t, d, relationMsg(1))
	bin := []byte{'b', 0, 0, 0, 1, 7}
	for name, m := range map[string][]byte{
		"unchanged in an insert":    (&enc{}).u8('I').u32(1).u8('N').raw(tuple(text("1"), unchanged, null)).bytes(),
		"unchanged in a delete":     (&enc{}).u8('D').u32(1).u8('K').raw(tuple(text("1"), unchanged, null)).bytes(),
		"unchanged in an old tuple": (&enc{}).u8('U').u32(1).u8('O').raw(tuple(text("1"), unchanged, null)).u8('N').raw(tuple(text("1"), null, null)).bytes(),
		"binary, not asked for":     (&enc{}).u8('I').u32(1).u8('N').raw(tuple(bin, null, null)).bytes(),
	} {
		if _, err := d.Decode(m); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Where they are allowed they are accepted.
	if _, err := d.Decode((&enc{}).u8('U').u32(1).u8('N').raw(tuple(text("1"), unchanged, null)).bytes()); err != nil {
		t.Errorf("unchanged in the new tuple of an update: %v", err)
	}
	d.Binary = true
	if _, err := d.Decode((&enc{}).u8('I').u32(1).u8('N').raw(tuple(bin, null, null)).bytes()); err != nil {
		t.Errorf("binary, asked for: %v", err)
	}
}

func TestTimeIsClamped(t *testing.T) {
	for _, us := range []int64{math.MaxInt64, math.MinInt64, math.MaxInt64 / 2, math.MinInt64 / 2} {
		got := Time(us)
		if us > 0 && got.Before(epoch) || us < 0 && got.After(epoch) {
			t.Errorf("%d wrapped round to %v", us, got)
		}
	}
	if !Time(math.MaxInt64).Equal(Time(math.MaxInt64 / 1000)) {
		t.Error("the limit is the largest a duration holds")
	}
}
