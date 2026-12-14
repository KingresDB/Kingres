// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcframe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// DefaultSpoolQuota is the bound of the receiver when Options.SpoolQuota is zero: 256 MiB. The cluster setting liveTransfer.spoolQuotaBytes (default 10 GiB)
// is for the disk spool that does not exist yet (see the note on Client).
const DefaultSpoolQuota = 256 << 20

// ErrSpoolQuota is returned by Next when one transaction alone is larger than the quota: it can never be completed, so stopping to read would wait for ever.
var ErrSpoolQuota = errors.New("cdcframe: a transaction is larger than the spool quota")

// ErrSequence is returned when the sequence numbers of the stream do not rise by one.
var ErrSequence = errors.New("cdcframe: sequence numbers do not rise by one")

// Options of Open.
type Options struct {
	// Exactly one of Start and Observe: the second frame of the connection.
	Start   *StartFrame
	Observe *ObserveFrame
	// MaxFrame is cdc.frameMaxBytes; SpoolQuota the bound on the bytes that the receiver holds (fragments of a transaction in assembly plus the transactions
	// delivered and not yet acknowledged); Handler is called, on the reader's goroutine and in order, for every frame that is not an item of the stream
	// (SchemaChange, SnapshotMark, Alive, LevelReached, LevelUnprovable, answers to Observe that nobody waits for). It must not block for long.
	MaxFrame   int
	SpoolQuota int64
	Handler    func(Frame)
	// SpoolDir turns the disk spool on: a transaction that arrives in fragments and grows above SpoolMemBytes (default DefaultSpoolMemBytes) is written to a
	// file in this directory and delivered as a *cce.Txn with Spooled set and no Events; the file is removed when the transaction is acknowledged or the client
	// is closed. The bytes on disk count against SpoolQuota (cluster setting liveTransfer.spoolQuotaBytes, default 10 GiB), so a transaction as large as the
	// quota is the only one that can still stop a mirror. The directory belongs to one mirror and lies in kingresd's own state directory (the kingres-cdc state directory is 0700 for another user; design section 28, decision 4 of the main session); call CleanSpool on it
	// before Open. Without SpoolDir everything is assembled in memory under SpoolQuota as before.
	SpoolDir      string
	SpoolMemBytes int64
	// HandshakeTimeout is the time the runner has to say hello and ready (default 15 s: the runner itself ends 10 s after a missing Start).
	HandshakeTimeout time.Duration
	// OnRows receives the Rows frames of an observer session that carries a Verify (RunObserver).
	OnRows func(*Rows) error
	// KeepaliveEvery is how often the client sends a Keepalive frame (default DefaultKeepaliveEvery). The runner ends after 60 s without any frame from the applier,
	// and a source that is quiet and sends no heartbeat (Db2) makes no acknowledgement either, so without it the runner of an idle mirror is restarted every minute.
	KeepaliveEvery time.Duration
}

type unacked struct {
	seq   uint64
	bytes int64
	spool *spooledTxn // released when the transaction is acknowledged
}

// assembly is a fragmented transaction while the receiver has a spool directory: the raw payloads in memory up to Options.SpoolMemBytes, then a file.
type assembly struct {
	id       string
	seq      uint64
	fragment int
	events   int
	raw      [][]byte
	rawBytes int64
	sp       *spoolFile
}

func (a *assembly) add(payload []byte, events int, dir string, mem int64) error {
	if a.sp == nil && a.rawBytes+int64(len(payload)) > mem {
		sp, err := newSpoolFile(dir)
		if err != nil {
			return err
		}
		for _, r := range a.raw {
			if err := sp.add(r, 0); err != nil {
				sp.abort()
				return err
			}
		}
		a.sp, a.raw, a.rawBytes = sp, nil, 0
		a.sp.events = a.events
	}
	a.events += events
	if a.sp != nil {
		return a.sp.add(payload, events)
	}
	a.raw = append(a.raw, append([]byte(nil), payload...))
	a.rawBytes += int64(len(payload))
	return nil
}

type result struct {
	item cce.Item
	err  error
}

// Client is the applier's side of a runner connection and a cce.Source.
//
// The receiver is bounded: it keeps the fragments of the transaction it is assembling and every transaction it has delivered and that was not acknowledged,
// and when their bytes reach the quota it STOPS READING the connection (it does not call Read at all), so the socket's buffer fills and the runner's write
// blocks, the runner's window fills and the connector blocks (design section 24, "The spool's quota is full"). The runner's window (cdc.inflightBytes) bounds
// what is in flight between the runner and the receiver; this bound is the one on the receiver's memory. A transaction that alone exceeds the quota ends the
// stream with ErrSpoolQuota (waiting could not help).
//
// Not done: the disk spool. Fragments are assembled in memory into one cce.Txn (the type holds its events in a slice), so the quota is a limit on memory and a
// transaction larger than it fails loudly. A spool on disk needs a cce.Txn whose events can be read back one by one; that is a change of internal/cce (noted
// for the owner of that package).
type Client struct {
	rwc     io.ReadWriteCloser
	rd      *Reader
	wr      *Writer
	hello   cce.Hello
	ready   *Ready
	handler func(Frame)
	quota   int64

	spoolDir string
	memBytes int64

	out     chan result
	done    chan struct{}
	ended   chan struct{} // closed when the reader loop has ended (a crash, the end of the connection)
	endOnce sync.Once

	mu      sync.Mutex
	cond    *sync.Cond
	closed  bool
	asm     int64 // bytes of the fragments of the transaction in assembly
	pending []unacked
	held    int64 // asm + the bytes of pending
	err     error // why the reader ended

	obsMu   sync.Mutex
	obsID   uint64
	waiters map[uint64]chan Frame
}

var _ cce.Source = (*Client)(nil)

// Open does the handshake (Hello, Hello, Start or Observe, Ready) and starts the reader.
func Open(ctx context.Context, rwc io.ReadWriteCloser, o Options) (*Client, error) {
	if (o.Start == nil) == (o.Observe == nil) {
		return nil, errors.New("cdcframe: exactly one of Start and Observe")
	}
	if o.SpoolQuota <= 0 {
		o.SpoolQuota = DefaultSpoolQuota
	}
	if o.HandshakeTimeout <= 0 {
		o.HandshakeTimeout = 15 * time.Second
	}
	if o.SpoolMemBytes <= 0 {
		o.SpoolMemBytes = DefaultSpoolMemBytes
	}
	c := &Client{rwc: rwc, rd: NewReader(rwc, o.MaxFrame), wr: NewWriter(rwc, o.MaxFrame), handler: o.Handler, quota: o.SpoolQuota, spoolDir: o.SpoolDir, memBytes: o.SpoolMemBytes,
		out: make(chan result), done: make(chan struct{}), ended: make(chan struct{}), waiters: map[uint64]chan Frame{}}
	c.cond = sync.NewCond(&c.mu)
	if o.Observe != nil {
		c.waiters[o.Observe.ID] = make(chan Frame, 256)
	}
	hctx, cancel := context.WithTimeout(ctx, o.HandshakeTimeout)
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- c.handshake(o) }()
	select {
	case err := <-errc:
		if err != nil {
			rwc.Close()
			return nil, err
		}
	case <-hctx.Done():
		rwc.Close()
		<-errc
		return nil, fmt.Errorf("cdcframe: handshake: %w", hctx.Err())
	}
	go c.loop()
	go c.keepalive(o.KeepaliveEvery)
	return c, nil
}

func (c *Client) handshake(o Options) error {
	if err := c.wr.Write(NewHello()); err != nil {
		return err
	}
	f, err := c.rd.Next()
	if err != nil {
		return fmt.Errorf("cdcframe: waiting for the runner's hello: %w", noEOF(err))
	}
	switch h := f.(type) {
	case cce.Hello:
		c.hello = h
	case *Error:
		return h
	default:
		return fmt.Errorf("cdcframe: the first frame of the runner is %T, not hello", f)
	}
	if o.Start != nil {
		err = c.wr.Write(*o.Start)
	} else {
		err = c.wr.Write(*o.Observe)
	}
	if err != nil {
		return err
	}
	for {
		f, err := c.rd.Next()
		if err != nil {
			return fmt.Errorf("cdcframe: waiting for the runner's ready: %w", noEOF(err))
		}
		switch v := f.(type) {
		case *Ready:
			c.ready = v
			c.hello = v.ApplyTo(c.hello)
			return nil
		case *Error:
			return v
		case *Alive:
		default:
			return fmt.Errorf("cdcframe: %T before ready", f)
		}
	}
}

func noEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// Hello is the description of the producer and the source, completed by Ready.
func (c *Client) Hello() cce.Hello { return c.hello }

// Ready is the runner's statement of its kind and capabilities.
func (c *Client) Ready() *Ready { return c.ready }

// size of a payload as the runner counts it: the JSON bytes and the 4 byte length.
func frameBytes(n int) int64 { return int64(n) + 4 }

func (c *Client) loop() {
	defer close(c.out)
	markEnded := func() { c.endOnce.Do(func() { close(c.ended) }) }
	defer markEnded()
	var cur *cce.Txn
	var asm *assembly
	defer func() { asm.discard() }()
	var lastSeq uint64
	deliver := func(it cce.Item, err error) bool {
		select {
		case c.out <- result{it, err}:
			return true
		case <-c.done:
			return false
		}
	}
	fail := func(err error) {
		c.mu.Lock()
		c.err = err
		c.mu.Unlock()
		markEnded() // before the blocking hand-over: nobody may be reading the stream, and a request waits on this
		deliver(nil, err)
	}
	for {
		// The quota: do not read while the receiver holds its bound.
		c.mu.Lock()
		for c.held >= c.quota && !c.closed {
			if len(c.pending) == 0 {
				c.mu.Unlock()
				fail(ErrSpoolQuota)
				return
			}
			c.cond.Wait()
		}
		closed := c.closed
		c.mu.Unlock()
		if closed {
			return
		}
		payload, err := c.rd.Payload()
		if err != nil {
			fail(err) // io.EOF at a clean end
			return
		}
		n := frameBytes(len(payload))
		fr, err := Decode(payload)
		if err != nil {
			fail(err)
			return
		}
		switch v := fr.(type) {
		case *cce.Structure:
			// A structure may come between the fragments of a transaction: the runner learns of a table at its first event, which can be in a later
			// fragment. It is delivered at once, before the transaction (which is delivered whole at its final fragment), so that the applier knows it
			// when the transaction arrives; the events of earlier fragments name the structures they used by id.
			if !deliver(v, nil) {
				return
			}
		case *cce.Txn:
			var whole *cce.Txn
			var sp *spooledTxn
			if c.spoolDir != "" {
				w, s, done, err := c.assemble(&asm, v, payload)
				if err != nil {
					fail(err)
					return
				}
				if !done {
					c.mu.Lock()
					c.asm += n
					c.held += n
					c.mu.Unlock()
					continue
				}
				whole, sp = w, s
			} else {
				if !v.Final {
					if cur == nil {
						if v.Fragment != 0 {
							fail(fmt.Errorf("cdcframe: transaction %s starts with fragment %d", v.ID, v.Fragment))
							return
						}
						cur = v
					} else {
						if v.ID != cur.ID || v.Seq != cur.Seq || v.Fragment != cur.Fragment+1 {
							fail(fmt.Errorf("cdcframe: fragment %d of %s (seq %d) after fragment %d of %s (seq %d)", v.Fragment, v.ID, v.Seq, cur.Fragment, cur.ID, cur.Seq))
							return
						}
						cur.Events = append(cur.Events, v.Events...)
						cur.Fragment = v.Fragment
					}
					c.mu.Lock()
					c.asm += n
					c.held += n
					c.mu.Unlock()
					continue
				}
				whole = v
				if cur != nil {
					if v.ID != cur.ID || v.Seq != cur.Seq || v.Fragment != cur.Fragment+1 {
						fail(fmt.Errorf("cdcframe: final fragment %d of %s (seq %d) after fragment %d of %s (seq %d)", v.Fragment, v.ID, v.Seq, cur.Fragment, cur.ID, cur.Seq))
						return
					}
					cur.Events = append(cur.Events, v.Events...)
					cur.Position, cur.CommitTime, cur.Final = v.Position, v.CommitTime, true
					whole, cur = cur, nil
					whole.Fragment = 0
				} else if v.Fragment != 0 {
					fail(fmt.Errorf("cdcframe: transaction %s ends with fragment %d and no earlier one", v.ID, v.Fragment))
					return
				}
			}
			if whole.Seq != lastSeq+1 {
				sp.release()
				fail(fmt.Errorf("%w: %d after %d", ErrSequence, whole.Seq, lastSeq))
				return
			}
			lastSeq = whole.Seq
			c.mu.Lock()
			total := c.asm + n
			c.asm = 0
			c.held += n
			if c.closed { // Close has already released the pending ones: this file would stay until CleanSpool (L11)
				c.mu.Unlock()
				sp.release()
				return
			}
			c.pending = append(c.pending, unacked{whole.Seq, total, sp})
			c.mu.Unlock()
			if !deliver(whole, nil) {
				return
			}
		case *cce.Heartbeat:
			if cur != nil || asm != nil {
				fail(errors.New("cdcframe: a heartbeat inside a fragmented transaction"))
				return
			}
			if v.Seq != lastSeq+1 {
				fail(fmt.Errorf("%w: heartbeat %d after %d", ErrSequence, v.Seq, lastSeq))
				return
			}
			lastSeq = v.Seq
			c.mu.Lock()
			c.held += n
			c.pending = append(c.pending, unacked{v.Seq, n, nil})
			c.mu.Unlock()
			if !deliver(v, nil) {
				return
			}
		case *Error:
			if v.ObserveID != 0 && c.route(v.ObserveID, v) {
				continue
			}
			fail(v)
			return
		case *Retention:
			c.routeOrHandle(v.ID, v)
		case *Head:
			c.routeOrHandle(v.ID, v)
		case *ObservedStructure:
			c.routeOrHandle(v.ID, v)
		case *Observed:
			c.routeOrHandle(v.ID, v)
		case *Catalog:
			c.routeOrHandle(v.ID, v)
		case *Writers:
			c.routeOrHandle(v.ID, v)
		case *HeartbeatTable:
			c.routeOrHandle(v.ID, v)
		case *Count:
			c.routeOrHandle(v.ID, v)
		case *Rows:
			// rows are many: the waiter is waited for (an observer session has no stream that this could stop)
			c.obsMu.Lock()
			ch := c.waiters[v.ID]
			c.obsMu.Unlock()
			if ch == nil {
				continue
			}
			select {
			case ch <- v:
			case <-c.done:
				return
			}
		default:
			if c.handler != nil {
				c.handler(fr)
			}
		}
	}
}

func (c *Client) route(id uint64, f Frame) bool {
	c.obsMu.Lock()
	ch := c.waiters[id]
	c.obsMu.Unlock()
	if ch == nil {
		return false
	}
	// A frame is never dropped (L11: a request over 256 tables lost its Observed): the reader waits for a slot. A waiter that has gone away
	// empties its channel when it leaves (drain), so it cannot stop the stream.
	select {
	case ch <- f:
	case <-c.done:
	}
	return true
}

func (c *Client) routeOrHandle(id uint64, f Frame) {
	if !c.route(id, f) && c.handler != nil {
		c.handler(f)
	}
}

// Next returns the next item of the stream: *cce.Structure, *cce.Txn (whole: the fragments are assembled here) or *cce.Heartbeat. io.EOF is a clean end of the
// connection; *Error is a failure the runner reported.
func (c *Client) Next(ctx context.Context) (cce.Item, error) {
	select {
	case r, ok := <-c.out:
		if !ok {
			c.mu.Lock()
			err := c.err
			c.mu.Unlock()
			if err == nil {
				err = io.EOF
			}
			return nil, err
		}
		return r.item, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Ack tells the runner that everything up to upToSeq is committed, and lets the receiver read on.
func (c *Client) Ack(ctx context.Context, upToSeq uint64) error {
	if err := c.wr.Write(NewAck(upToSeq)); err != nil {
		return err
	}
	c.mu.Lock()
	for len(c.pending) > 0 && c.pending[0].seq <= upToSeq {
		c.held -= c.pending[0].bytes
		c.pending[0].spool.release()
		c.pending = c.pending[1:]
	}
	c.cond.Broadcast()
	c.mu.Unlock()
	return nil
}

// Held reports the bytes the receiver holds against its quota (for the metrics and the tests).
func (c *Client) Held() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}

// Send writes any frame of the applier (Level, Signal, Keepalive, Stop, Observe).
func (c *Client) Send(f any) error { return c.wr.Write(f) }

// Close ends the connection; Stop is sent first when the connection is still alive (best effort).
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	for _, p := range c.pending {
		p.spool.release()
	}
	close(c.done)
	c.cond.Broadcast()
	c.mu.Unlock()
	stopped := make(chan struct{})
	go func() { _ = c.wr.Write(Stop); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(time.Second): // a peer that does not read: closing the connection ends the write
	}
	return c.rwc.Close()
}

// ObserveResult is what a read-only session found.
type ObserveResult struct {
	Retention  *Retention
	Head       *Head
	Structures []*cce.Structure
	Catalog    *Catalog
	Writers    *Writers
	Heartbeat  *HeartbeatTable
	Count      *Count
}

// Observe asks a streaming session for read-only facts over its own connection and waits for the answers (the runner answers `Retention`, `Head`, one
// structure per listed table, then `Observed`).
func (c *Client) Observe(ctx context.Context, what, tables []string) (*ObserveResult, error) {
	c.obsMu.Lock()
	c.obsID++
	id := c.obsID
	ch := make(chan Frame, 256)
	c.waiters[id] = ch
	c.obsMu.Unlock()
	defer func() {
		c.obsMu.Lock()
		delete(c.waiters, id)
		c.obsMu.Unlock()
		drain(ch) // the reader may be blocked sending to this waiter: free it
	}()
	if err := c.wr.Write(NewObserve(id, what, tables)); err != nil {
		return nil, err
	}
	return collect(ctx, ch, c.done, c.ended, nil)
}

// ObserveVerifyRows asks a streaming session for the rows of one table (the verification of a cutover); onRows is called for every Rows frame, in order.
func (c *Client) ObserveVerifyRows(ctx context.Context, v VerifySpec, onRows func(*Rows) error) (*ObserveResult, error) {
	c.obsMu.Lock()
	c.obsID++
	id := c.obsID
	ch := make(chan Frame, 256)
	c.waiters[id] = ch
	c.obsMu.Unlock()
	defer func() {
		c.obsMu.Lock()
		delete(c.waiters, id)
		c.obsMu.Unlock()
		drain(ch) // the reader may be blocked sending to this waiter: free it
	}()
	if err := c.wr.Write(NewObserveVerify(id, v)); err != nil {
		return nil, err
	}
	return collect(ctx, ch, c.done, c.ended, onRows)
}

// drain empties a waiter's channel without waiting.
func drain(ch chan Frame) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// collect gathers the answers of one request. ended is closed when the reader loop is gone: what it had already delivered is still read, and then the
// request fails with the reason the reader ended (L11: it used to wait for ever for a ctx without a deadline).
func collect(ctx context.Context, ch chan Frame, done, ended chan struct{}, onRows func(*Rows) error) (*ObserveResult, error) {
	r := &ObserveResult{}
	finishing := false
	for {
		var f Frame
		if finishing {
			select {
			case f = <-ch:
			default:
				return nil, io.ErrUnexpectedEOF
			}
		} else {
			select {
			case f = <-ch:
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-done:
				return nil, io.ErrClosedPipe
			case <-ended:
				finishing = true
				continue
			}
		}
		{
			switch v := f.(type) {
			case *Retention:
				r.Retention = v
			case *Head:
				r.Head = v
			case *ObservedStructure:
				r.Structures = append(r.Structures, v.Structure)
			case *Catalog:
				r.Catalog = v
			case *Writers:
				r.Writers = v
			case *HeartbeatTable:
				r.Heartbeat = v
			case *Count:
				r.Count = v
			case *Rows:
				if onRows != nil {
					if err := onRows(v); err != nil {
						return r, err
					}
				}
			case *Observed:
				return r, nil
			case *Error:
				return r, v
			}
		}
	}
}

// RunObserver runs one observer session (design section 8): it opens a connection with an Observe frame in place of Start, collects the answers, stops the
// runner and closes the connection. o.Observe must be set; the credentials are in its Properties.
func RunObserver(ctx context.Context, rwc io.ReadWriteCloser, o Options) (*ObserveResult, error) {
	if o.Observe == nil {
		return nil, errors.New("cdcframe: RunObserver needs an Observe frame")
	}
	c, err := Open(ctx, rwc, o)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.obsMu.Lock()
	ch := c.waiters[o.Observe.ID]
	c.obsMu.Unlock()
	// The stream items of an observer session are none; a frame of the stream means a runner that does not honour Observe.
	type outcome struct {
		r   *ObserveResult
		err error
	}
	oc := make(chan outcome, 1)
	go func() {
		r, err := collect(ctx, ch, c.done, c.ended, o.OnRows)
		oc <- outcome{r, err}
	}()
	for {
		select {
		case x := <-oc:
			return x.r, x.err
		case r, ok := <-c.out:
			if !ok {
				c.mu.Lock()
				err := c.err
				c.mu.Unlock()
				if err == nil {
					err = io.ErrUnexpectedEOF
				}
				return nil, fmt.Errorf("cdcframe: the observer session ended before it answered: %w", err)
			}
			if r.err != nil {
				return nil, r.err
			}
			return nil, fmt.Errorf("cdcframe: the runner streamed %T in an observer session", r.item)
		}
	}
}

// DefaultKeepaliveEvery is the interval of the Keepalive frames: a third of the runner's 60 s limit.
const DefaultKeepaliveEvery = 20 * time.Second

// keepalive sends a Keepalive frame every d until the connection ends or is closed.
func (c *Client) keepalive(d time.Duration) {
	if d <= 0 {
		d = DefaultKeepaliveEvery
	}
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			if c.wr.Write(Keepalive) != nil {
				return
			}
		case <-c.ended:
			return
		case <-c.done:
			return
		}
	}
}
