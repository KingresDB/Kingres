// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgoutput

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestXLogDataAndKeepalive(t *testing.T) {
	ts := Micros(time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))
	payload := []byte("B-and-more")
	m, err := ParseCopyData((&enc{}).u8('w').u64(0x100).u64(0x200).u64(uint64(ts)).raw(payload).bytes())
	if err != nil {
		t.Fatal(err)
	}
	x := m.(XLogData)
	if x.WALStart != 0x100 || x.WALEnd != 0x200 || !x.Sent.Equal(Time(ts)) || string(x.Data) != string(payload) {
		t.Errorf("%+v", x)
	}
	// The data of a message with no payload is empty, not an error: the server may send the header alone.
	if m, err := ParseCopyData((&enc{}).u8('w').u64(1).u64(2).u64(3).bytes()); err != nil || len(m.(XLogData).Data) != 0 {
		t.Errorf("%v %v", m, err)
	}
	k, err := ParseCopyData((&enc{}).u8('k').u64(0x300).u64(uint64(ts)).u8(1).bytes())
	if err != nil || !reflect.DeepEqual(k, Keepalive{WALEnd: 0x300, Sent: Time(ts), ReplyRequested: true}) {
		t.Errorf("%+v %v", k, err)
	}
	k, err = ParseCopyData((&enc{}).u8('k').u64(0x300).u64(uint64(ts)).u8(0).bytes())
	if err != nil || k.(Keepalive).ReplyRequested {
		t.Errorf("%+v %v", k, err)
	}
}

func TestCutAndUnknownCopyMessagesAreErrors(t *testing.T) {
	for _, m := range [][]byte{
		(&enc{}).u8('w').u64(1).u64(2).u64(3).raw([]byte("x")).bytes(),
		(&enc{}).u8('k').u64(1).u64(2).u8(1).bytes(),
	} {
		for n := 0; n < len(m); n++ {
			if n >= 25 && m[0] == 'w' { // the payload of data may be cut anywhere: it is the next layer's to check
				continue
			}
			if got, err := ParseCopyData(m[:n]); err == nil {
				t.Errorf("%q cut at %d: %+v", m[0:1], n, got)
			}
		}
	}
	if _, err := ParseCopyData((&enc{}).u8('k').u64(1).u64(2).u8(1).u8(9).bytes()); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a byte too many after a keepalive: %v", err)
	}
	for _, tag := range []byte{'r', 'B', 'x', 0} {
		if _, err := ParseCopyData([]byte{tag, 1, 2, 3}); !errors.Is(err, ErrCorrupt) {
			t.Errorf("type %q: %v", tag, err)
		}
	}
}

func TestStatusUpdateEncoding(t *testing.T) {
	ts := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	got := StatusUpdate{Written: 0x30, Flushed: 0x20, Applied: 0x10, Time: ts, ReplyRequested: true}.Encode()
	want := (&enc{}).u8('r').u64(0x30).u64(0x20).u64(0x10).u64(uint64(Micros(ts))).u8(1).bytes()
	if string(got) != string(want) || len(got) != 34 {
		t.Errorf("% x\nwant % x", got, want)
	}
	if got := (StatusUpdate{}).Encode(); got[33] != 0 {
		t.Error("no reply requested")
	}
}
