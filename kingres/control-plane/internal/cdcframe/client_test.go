// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcframe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// fakeRunner is the runner's side of a connection: it answers the handshake and then writes what the test says.
type fakeRunner struct {
	t  *testing.T
	rd *Reader
	wr *Writer
	c  net.Conn
}

func newPair(t *testing.T) (*fakeRunner, net.Conn) {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	return &fakeRunner{t: t, rd: NewReader(a, 0), wr: NewWriter(a, 0), c: a}, b
}

// drain reads and drops what the applier sends (acks, stop), as a socket buffer would.
func (f *fakeRunner) drain() {
	go func() {
		for {
			if _, err := f.rd.Payload(); err != nil {
				return
			}
		}
	}()
}

func (f *fakeRunner) handshake(kind string, secondFrame string) {
	f.t.Helper()
	p, err := f.rd.Payload()
	if err != nil || !strings.Contains(string(p), `"t":"hello"`) {
		f.t.Errorf("first frame of the applier: %s %v", p, err)
		return
	}
	_ = f.wr.Write(map[string]any{"t": "hello", "cceVersion": 1, "producer": "runner", "producerVersion": "0.1.0"})
	p, err = f.rd.Payload()
	if err != nil || !strings.Contains(string(p), `"t":"`+secondFrame+`"`) {
		f.t.Errorf("second frame of the applier: %s %v", p, err)
		return
	}
	_ = f.wr.Write(map[string]any{"t": "ready", "kind": kind, "capabilities": []string{"txnMetadata"}})
}

func txnFrame(seq uint64, fragment int, final bool, payloadLen int) map[string]any {
	m := map[string]any{"t": "txn", "txnId": fmt.Sprintf("t%d", seq), "seq": seq, "fragment": fragment, "final": final,
		"events": []any{map[string]any{"op": "c", "structureId": 1, "ord": 0, "after": []any{strings.Repeat("x", payloadLen)}}}}
	if final {
		m["commitTime"] = 1797000000000000
		m["position"] = map[string]any{"kind": "oracle", "order": fmt.Sprint(1000 + seq), "token": map[string]any{}}
	}
	return m
}

var structureFrame = map[string]any{"t": "structure", "structureId": 1, "table": map[string]any{"schema": "s", "name": "t"},
	"columns": []any{map[string]any{"name": "a", "ordinal": 1, "sourceType": "VARCHAR", "keyOrdinal": 1}}}

func startOpts() Options {
	s := NewStart(cce.KindOracle, "m1", nil, map[string]any{})
	return Options{Start: &s, SpoolQuota: 1 << 20}
}

func TestClientHandshakeAndStream(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		fr.handshake("db2", "start")
		_ = fr.wr.Write(structureFrame)
		_ = fr.wr.Write(txnFrame(1, 0, true, 5))
		_ = fr.wr.Write(map[string]any{"t": "alive", "rssBytes": 1})
		_ = fr.wr.Write(map[string]any{"t": "heartbeat", "seq": 2, "commitTime": 1, "position": map[string]any{"kind": "oracle", "order": "5", "token": map[string]any{}}})
		_ = fr.wr.Write(map[string]any{"t": "levelUnprovable", "nonce": "n", "reason": "db2_no_heartbeat"})
		fr.c.Close()
	}()
	var seen []Frame
	var mu sync.Mutex
	o := startOpts()
	o.Handler = func(f Frame) { mu.Lock(); seen = append(seen, f); mu.Unlock() }
	c, err := Open(context.Background(), conn, o)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if h := c.Hello(); h.Kind != cce.KindDB2 || h.Producer != "runner" || len(h.Capabilities) != 1 {
		t.Fatalf("%+v", h)
	}
	ctx := context.Background()
	var types []string
	for {
		it, err := c.Next(ctx)
		if err != nil {
			if err.Error() != "EOF" {
				t.Fatal(err)
			}
			break
		}
		types = append(types, fmt.Sprintf("%T", it))
	}
	if strings.Join(types, ",") != "*cce.Structure,*cce.Txn,*cce.Heartbeat" {
		t.Fatal(types)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("handler saw %v", seen)
	}
	if u, ok := seen[1].(*LevelUnprovable); !ok || u.Reason != "db2_no_heartbeat" {
		t.Fatalf("%+v", seen[1])
	}
}

// The receiver stops reading at the quota: with nothing acknowledged the runner's writes block after about the quota, and an Ack lets them go on.
func TestReceiverStopsReadingAtTheQuota(t *testing.T) {
	fr, conn := newPair(t)
	const frameSize = 4096
	var written atomic.Int64
	go func() {
		fr.handshake("oracle", "start")
		fr.drain()
		_ = fr.wr.Write(structureFrame)
		for i := uint64(1); i <= 40; i++ {
			if err := fr.wr.Write(txnFrame(i, 0, true, frameSize)); err != nil {
				return
			}
			written.Add(1)
		}
	}()
	o := startOpts()
	o.SpoolQuota = 4 * (frameSize + 300) // about four frames
	c, err := Open(context.Background(), conn, o)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var got []uint64
	// take items as they come and never acknowledge: the loop of the applier is this consumer
	take := func(n int) {
		for i := 0; i < n; i++ {
			it, err := c.Next(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tx, ok := it.(*cce.Txn); ok {
				got = append(got, tx.Seq)
			}
		}
	}
	take(1 + 3) // the structure and three transactions (a fourth may be read at the quota)
	time.Sleep(300 * time.Millisecond)
	w1 := written.Load()
	if w1 >= 40 || w1 > 8 {
		t.Fatalf("the runner wrote %d frames although the receiver holds its quota and acknowledged nothing", w1)
	}
	if c.Held() < o.SpoolQuota-2*(frameSize+300) {
		t.Fatalf("held %d below the quota %d with the reader stopped", c.Held(), o.SpoolQuota)
	}
	time.Sleep(300 * time.Millisecond)
	if w2 := written.Load(); w2 != w1 {
		t.Fatalf("the runner still writes: %d then %d", w1, w2)
	}
	// acknowledge everything delivered: the reader goes on
	if err := c.Ack(ctx, got[len(got)-1]); err != nil {
		t.Fatal(err)
	}
	take(1)
	deadline := time.Now().Add(10 * time.Second)
	for written.Load() <= w1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if written.Load() <= w1 {
		t.Fatal("an acknowledgement did not release the reader")
	}
	// and everything arrives, in order, when the consumer keeps acknowledging
	for uint64(len(got)) < 40 {
		take(1)
		if err := c.Ack(ctx, got[len(got)-1]); err != nil {
			t.Fatal(err)
		}
	}
	for i, s := range got {
		if s != uint64(i+1) {
			t.Fatalf("order: %v", got)
		}
	}
	if c.Held() != 0 {
		t.Fatalf("held %d after everything was acknowledged", c.Held())
	}
}

func TestFragmentsAreAssembledAndBoundedByTheQuota(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		fr.handshake("oracle", "start")
		fr.drain()
		_ = fr.wr.Write(structureFrame)
		_ = fr.wr.Write(txnFrame(1, 0, false, 100))
		_ = fr.wr.Write(txnFrame(1, 1, false, 100))
		_ = fr.wr.Write(txnFrame(1, 2, true, 100))
		// a transaction that alone is larger than the quota
		for i := 0; i < 40; i++ {
			if fr.wr.Write(txnFrame(2, i, false, 1000)) != nil {
				return
			}
		}
	}()
	o := startOpts()
	o.SpoolQuota = 20000
	c, err := Open(context.Background(), conn, o)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := c.Next(ctx); err != nil { // the structure
		t.Fatal(err)
	}
	it, err := c.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx := it.(*cce.Txn)
	if !tx.Final || len(tx.Events) != 3 || tx.Seq != 1 || tx.Position.Kind != cce.KindOracle {
		t.Fatalf("%+v", tx)
	}
	if err := c.Ack(ctx, 1); err != nil {
		t.Fatal(err)
	}
	_, err = c.Next(ctx)
	if !errors.Is(err, ErrSpoolQuota) {
		t.Fatalf("want ErrSpoolQuota, got %v", err)
	}
}

func TestFragmentOrderAndSequenceAreChecked(t *testing.T) {
	cases := map[string][]map[string]any{
		"fragment out of order": {txnFrame(1, 0, false, 1), txnFrame(1, 2, true, 1)},
		"another transaction":   {txnFrame(1, 0, false, 1), txnFrame(2, 1, true, 1)},
		"a gap in seq":          {txnFrame(1, 0, true, 1), txnFrame(3, 0, true, 1)},
		"first seq not 1":       {txnFrame(2, 0, true, 1)},
		"heartbeat inside":      {txnFrame(1, 0, false, 1), map[string]any{"t": "heartbeat", "seq": 2, "position": map[string]any{"kind": "oracle", "order": "5", "token": map[string]any{}}, "commitTime": 1}},
		"snapshot chunk inside": {txnFrame(1, 0, false, 1), txnFrame(1, 0, true, 1)},
	}
	for name, frames := range cases {
		frames := frames
		t.Run(name, func(t *testing.T) {
			fr, conn := newPair(t)
			go func() {
				fr.handshake("oracle", "start")
				for _, f := range frames {
					if fr.wr.Write(f) != nil {
						return
					}
				}
			}()
			c, err := Open(context.Background(), conn, startOpts())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for {
				if _, err := c.Next(ctx); err != nil {
					if err.Error() == "EOF" || errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("no error: %v", err)
					}
					return
				}
			}
		})
	}
}

func TestRunnerErrorEndsTheStream(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		fr.handshake("mysql", "start")
		_ = fr.wr.Write(map[string]any{"t": "error", "code": "position_lost", "message": "binlog purged"})
	}()
	c, err := Open(context.Background(), conn, startOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.Next(context.Background())
	var e *Error
	if !errors.As(err, &e) || e.Code != "position_lost" {
		t.Fatalf("%v", err)
	}
}

func TestErrorBeforeReadyIsReturnedByOpen(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		p, _ := fr.rd.Payload()
		_ = p
		_ = fr.wr.Write(map[string]any{"t": "hello", "cceVersion": 1, "producer": "runner"})
		_, _ = fr.rd.Payload()
		_ = fr.wr.Write(map[string]any{"t": "error", "code": "property_rejected", "message": "no tables"})
	}()
	_, err := Open(context.Background(), conn, startOpts())
	var e *Error
	if !errors.As(err, &e) || e.Code != "property_rejected" {
		t.Fatalf("%v", err)
	}
}

func TestHandshakeTimeout(t *testing.T) {
	_, conn := newPair(t) // the runner never answers
	o := startOpts()
	o.HandshakeTimeout = 200 * time.Millisecond
	// the pipe has no reader: the hello write blocks, so the timeout must close the connection
	if _, err := Open(context.Background(), conn, o); err == nil {
		t.Fatal("no error")
	}
}

func TestObserverSession(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		fr.handshake("sqlserver", "observe")
		_ = fr.wr.Write(map[string]any{"t": "retention", "id": 9, "oldestLogTime": 1797000000000000, "retentionSeconds": 259200})
		_ = fr.wr.Write(map[string]any{"t": "head", "id": 9, "text": "0000002a:00000010:0001",
			"position": map[string]any{"kind": "sqlserver", "order": "0000002a:00000010:0001", "token": map[string]any{}}})
		s := map[string]any{}
		for k, v := range structureFrame {
			s[k] = v
		}
		s["observeId"] = 9
		_ = fr.wr.Write(s)
		_ = fr.wr.Write(map[string]any{"t": "observed", "id": 9})
		// the runner ends after observed: read until the applier says stop
		_, _ = fr.rd.Payload()
	}()
	ob := NewObserveSession(9, cce.KindSQLServer, "m1", map[string]any{"host": "h"}, []string{ObserveRetention, ObserveHead, ObserveStructure}, []string{"dbo.t"})
	r, err := RunObserver(context.Background(), conn, Options{Observe: &ob})
	if err != nil {
		t.Fatal(err)
	}
	if r.Retention == nil || r.Retention.RetentionSeconds != 259200 || r.Head == nil || len(r.Head.Position.Order) != 10 || len(r.Structures) != 1 || r.Structures[0].Table.Name != "t" {
		t.Fatalf("%+v", r)
	}
}

func TestObserveInsideAStreamingSession(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		fr.handshake("mysql", "start")
		p, err := fr.rd.Payload() // the observe frame
		if err != nil || !strings.Contains(string(p), `"t":"observe"`) {
			return
		}
		_ = fr.wr.Write(map[string]any{"t": "retention", "id": 1, "retentionSeconds": 100})
		_ = fr.wr.Write(map[string]any{"t": "error", "id": 1, "code": "observe_failed", "message": "x"})
	}()
	c, err := Open(context.Background(), conn, startOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// the stream is read by a consumer, as the loop of the applier does
	go func() {
		for {
			if _, err := c.Next(ctx); err != nil {
				return
			}
		}
	}()
	r, err := c.Observe(ctx, []string{ObserveRetention}, nil)
	var e *Error
	if !errors.As(err, &e) || e.Code != "observe_failed" || r == nil || r.Retention == nil {
		t.Fatalf("%+v %v", r, err)
	}
}

// H2: a runner cannot know that a later event of a large transaction touches a table that has no structure yet, so a Structure may arrive between the
// fragments of a transaction. It is delivered at once (before the transaction, which is delivered whole at its final fragment), in memory and with the spool.
func TestStructureBetweenFragmentsIsDelivered(t *testing.T) {
	second := map[string]any{"t": "structure", "structureId": 2, "table": map[string]any{"schema": "s", "name": "u"},
		"columns": []any{map[string]any{"name": "a", "ordinal": 1, "sourceType": "VARCHAR", "keyOrdinal": 1}}}
	for _, spool := range []bool{false, true} {
		name := "memory"
		if spool {
			name = "spool"
		}
		t.Run(name, func(t *testing.T) {
			fr, conn := newPair(t)
			go func() {
				fr.handshake("oracle", "start")
				fr.drain()
				_ = fr.wr.Write(structureFrame)
				_ = fr.wr.Write(txnFrame(1, 0, false, 100))
				_ = fr.wr.Write(second)
				_ = fr.wr.Write(txnFrame(1, 1, false, 100))
				_ = fr.wr.Write(second)
				_ = fr.wr.Write(txnFrame(1, 2, true, 100))
				_ = fr.wr.Write(txnFrame(2, 0, true, 100))
			}()
			o := startOpts()
			if spool {
				o.SpoolDir, o.SpoolMemBytes = t.TempDir(), 16<<10
			}
			c, err := Open(context.Background(), conn, o)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var got []string
			for len(got) < 5 {
				it, err := c.Next(ctx)
				if err != nil {
					t.Fatalf("after %v: %v", got, err)
				}
				switch v := it.(type) {
				case *cce.Structure:
					got = append(got, fmt.Sprintf("structure%d", v.ID))
				case *cce.Txn:
					got = append(got, fmt.Sprintf("txn%d/%d", v.Seq, len(v.Events)))
				}
			}
			want := []string{"structure1", "structure2", "structure2", "txn1/3", "txn2/1"}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("got %v want %v", got, want)
			}
		})
	}
}

// L11: a request without a deadline does not wait for ever when the runner's connection ends.
func TestObserveFailsWhenTheReaderEnds(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		fr.handshake("mysql", "start")
		_, _ = fr.rd.Payload() // the observe frame
		_ = fr.c.Close()       // the runner crashes
	}()
	c, err := Open(context.Background(), conn, startOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	res := make(chan error, 1)
	go func() {
		_, err := c.Observe(context.Background(), []string{ObserveRetention}, nil)
		res <- err
	}()
	select {
	case err := <-res:
		if err == nil {
			t.Fatal("no error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Observe without a deadline did not return after the reader ended")
	}
}

// L11: a request that is answered with more than 256 frames loses none of them, and its Observed arrives.
func TestObserveOfManyTablesLosesNoFrame(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		fr.handshake("mysql", "start")
		_, _ = fr.rd.Payload()
		for i := 0; i < 400; i++ {
			s := map[string]any{}
			for k, v := range structureFrame {
				s[k] = v
			}
			s["observeId"] = 1
			_ = fr.wr.Write(s)
		}
		_ = fr.wr.Write(map[string]any{"t": "observed", "id": 1})
	}()
	c, err := Open(context.Background(), conn, startOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := c.Observe(ctx, []string{ObserveStructure}, []string{"s.t"})
	if err != nil || len(r.Structures) != 400 {
		t.Fatalf("%v %v", r, err)
	}
}

func TestAStructureFrameKeepsTheCatalogMark(t *testing.T) {
	f, err := Decode([]byte(`{"t":"structure","structureId":3,"fromCatalog":true,"table":{"schema":"s","name":"t"},"columns":[{"name":"id","ordinal":1,"sourceType":"INT","keyOrdinal":1}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := f.(*cce.Structure); !ok || !s.FromCatalog {
		t.Fatalf("%#v", f)
	}
	f, _ = Decode([]byte(`{"t":"structure","structureId":4,"table":{"schema":"s","name":"t"},"columns":[{"name":"id","ordinal":1,"sourceType":"INT","keyOrdinal":1}]}`))
	if s := f.(*cce.Structure); s.FromCatalog {
		t.Fatal("not marked")
	}
}

// A quiet source sends nothing to acknowledge, and the runner ends after 60 s without a frame from the applier: the client sends Keepalive by itself (Db2 has no heartbeat).
func TestClientSendsKeepaliveWhenQuiet(t *testing.T) {
	fr, conn := newPair(t)
	got := make(chan string, 8)
	go func() {
		fr.handshake("db2", "start")
		for {
			p, err := fr.rd.Payload()
			if err != nil {
				return
			}
			got <- string(p)
		}
	}()
	o := startOpts()
	o.KeepaliveEvery = 20 * time.Millisecond
	c, err := Open(context.Background(), conn, o)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := 0; i < 2; i++ {
		select {
		case p := <-got:
			if !strings.Contains(p, `"t":"keepalive"`) {
				t.Fatalf("frame of the applier: %s", p)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no keepalive from the client")
		}
	}
}
