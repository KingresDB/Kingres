// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type pgErr struct{ code string }

func (e pgErr) Error() string    { return "pg " + e.code }
func (e pgErr) SQLState() string { return e.code }

func TestClassify(t *testing.T) {
	cases := []struct {
		err   error
		want  OpType
		cause string
	}{
		{nil, OK, ""},
		{pgErr{"23505"}, Fail, "rejected"},
		{pgErr{"KS001"}, Fail, "rejected"},
		{pgErr{"40001"}, Fail, "rejected"},
		{pgErr{"57P01"}, Info, "shutdown"},
		{pgErr{"08006"}, Info, "connection"},
		{pgErr{"53300"}, Info, "unclassified"}, // an unknown server error is not read as fail
		{fmt.Errorf("wrapped: %w", pgErr{"22012"}), Fail, "rejected"},
		{context.DeadlineExceeded, Info, "timeout"},
		{context.Canceled, Info, "cancelled"},
		{io.EOF, Info, "connection"},
		{&net.OpError{Op: "read", Err: errors.New("reset")}, Info, "connection"},
		{errors.New("something else"), Info, "unclassified"},
		{&NotSentError{errors.New("dial")}, Fail, "not_sent"},
	}
	for _, c := range cases {
		got, _, cause := Classify(c.err)
		if got != c.want || cause != c.cause {
			t.Errorf("%v: %s/%s, want %s/%s", c.err, got, cause, c.want, c.cause)
		}
	}
}

// regStore is a linearizable register store with injectable faults.
type regStore struct {
	mu     sync.Mutex
	m      map[string]int64
	down   atomic.Bool  // dial refused
	lose   atomic.Int64 // every n-th write is applied and then the connection "drops"
	nth    atomic.Int64
	stale  atomic.Bool // reads return the value from before the last write (a broken store)
	prev   map[string]int64
	writes atomic.Int64
}

func newStore() *regStore { return &regStore{m: map[string]int64{}, prev: map[string]int64{}} }

type regConn struct{ s *regStore }

func (c regConn) Read(ctx context.Context, key string) (int64, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.s.stale.Load() {
		return c.s.prev[key], nil
	}
	return c.s.m[key], nil
}

func (c regConn) Write(ctx context.Context, key string, v int64) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.writes.Add(1)
	if n := c.s.lose.Load(); n > 0 && c.s.nth.Add(1)%n == 0 {
		c.s.prev[key] = c.s.m[key]
		c.s.m[key] = v // applied, but the answer is lost
		return io.ErrUnexpectedEOF
	}
	c.s.prev[key] = c.s.m[key]
	c.s.m[key] = v
	return nil
}
func (c regConn) Close() error { return nil }

func (s *regStore) dial(ctx context.Context) (Conn, error) {
	if s.down.Load() {
		return nil, errors.New("connection refused")
	}
	return regConn{s}, nil
}

func smallCfg() RegisterConfig {
	return RegisterConfig{Workload: WMono, Clients: 6, Writers: 2, Keys: 4, Rate: 200, Duration: 400 * time.Millisecond,
		OpTimeout: time.Second, Seed: 1, Host: "h", Group: 0}
}

func TestRegisterRunProducesAHistoryThatPassesBothChecks(t *testing.T) {
	st := newStore()
	st.lose.Store(7) // every seventh write is indeterminate
	rec := NewRecorder()
	if err := RunRegister(context.Background(), smallCfg(), st.dial, rec); err != nil {
		t.Fatal(err)
	}
	h := rec.History(nil)
	var ok, info int
	for _, o := range h.Ops {
		switch o.Type {
		case OK:
			ok++
		case Info:
			info++
		}
	}
	if ok < 100 || info == 0 {
		t.Fatalf("ok %d info %d", ok, info)
	}
	r, err := Check(h, Config{Linearizable: true})
	if err != nil || len(r.Violations) != 0 {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestRegisterRunOnABrokenStoreIsCaught(t *testing.T) {
	st := newStore()
	st.stale.Store(true)
	rec := NewRecorder()
	if err := RunRegister(context.Background(), smallCfg(), st.dial, rec); err != nil {
		t.Fatal(err)
	}
	r, _ := Check(rec.History(nil), Config{Linearizable: true})
	if len(r.Violations) == 0 {
		t.Fatal("a store that serves old values passed the checks")
	}
}

func TestRegisterRunWritesIncreasingVersionsPerKey(t *testing.T) {
	st := newStore()
	rec := NewRecorder()
	if err := RunRegister(context.Background(), smallCfg(), st.dial, rec); err != nil {
		t.Fatal(err)
	}
	last := map[string]int64{}
	for _, o := range rec.History(nil).Ops {
		if o.Op == "write" {
			if o.Value != last[o.Key]+1 {
				t.Fatalf("key %s: %d after %d", o.Key, o.Value, last[o.Key])
			}
			last[o.Key] = o.Value
		}
	}
}

func TestRegisterRunAttemptsDoNotCollapseWhileTheStoreIsDown(t *testing.T) {
	st := newStore()
	st.down.Store(true)
	rec := NewRecorder()
	cfg := smallCfg()
	if err := RunRegister(context.Background(), cfg, st.dial, rec); err != nil {
		t.Fatal(err)
	}
	h := rec.History(nil)
	// open loop: about Clients x Rate x Duration attempts although every one fails
	want := float64(cfg.Clients) * cfg.Rate * cfg.Duration.Seconds()
	if float64(len(h.Ops)) < want*0.6 {
		t.Fatalf("%d attempts, expected about %.0f", len(h.Ops), want)
	}
	for _, o := range h.Ops {
		if o.Type != Fail || o.Error == "" {
			t.Fatalf("a never-sent operation must be fail with its error: %+v", o)
		}
	}
	var attempts int
	for _, s := range rec.PerSecond() {
		attempts += s.Counts["attempt"]
	}
	if attempts != len(h.Ops) {
		t.Fatalf("M2 attempts %d, history %d", attempts, len(h.Ops))
	}
}

func TestRegisterRunReconnectsAfterALostConnection(t *testing.T) {
	st := newStore()
	st.lose.Store(3)
	var dials atomic.Int64
	dial := func(ctx context.Context) (Conn, error) { dials.Add(1); return st.dial(ctx) }
	rec := NewRecorder()
	cfg := smallCfg()
	if err := RunRegister(context.Background(), cfg, dial, rec); err != nil {
		t.Fatal(err)
	}
	if dials.Load() <= int64(cfg.Clients) {
		t.Fatalf("%d dials for %d clients: no reconnect after a lost connection", dials.Load(), cfg.Clients)
	}
}

func TestRegisterConfigRefusals(t *testing.T) {
	for name, mod := range map[string]func(*RegisterConfig){
		"no clients":   func(c *RegisterConfig) { c.Clients = 0 },
		"more writers": func(c *RegisterConfig) { c.Writers = 9 },
		"fewer keys":   func(c *RegisterConfig) { c.Keys = 1 },
		"no rate":      func(c *RegisterConfig) { c.Rate = 0 },
		"no workload":  func(c *RegisterConfig) { c.Workload = "" },
		"no timeout":   func(c *RegisterConfig) { c.OpTimeout = 0 },
	} {
		c := smallCfg()
		mod(&c)
		if err := RunRegister(context.Background(), c, newStore().dial, NewRecorder()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHistoryFromTheDriverRoundTrips(t *testing.T) {
	st := newStore()
	rec := NewRecorder()
	cfg := smallCfg()
	cfg.Duration = 100 * time.Millisecond
	if err := RunRegister(context.Background(), cfg, st.dial, rec); err != nil {
		t.Fatal(err)
	}
	var b bytesBuf
	if err := WriteHistory(&b, rec.History(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadHistory(&b); err != nil {
		t.Fatal(err)
	}
}

type bytesBuf struct{ b []byte }

func (b *bytesBuf) Write(p []byte) (int, error) { b.b = append(b.b, p...); return len(p), nil }
func (b *bytesBuf) Read(p []byte) (int, error) {
	if len(b.b) == 0 {
		return 0, io.EOF
	}
	n := copy(p, b.b)
	b.b = b.b[n:]
	return n, nil
}

// A short smoke run against a real server, when one is given:
// KINGRES_BENCH_PG_DSN="host=... port=... user=... dbname=... sslmode=disable".
func TestRegisterOnARealServer(t *testing.T) {
	dsn := os.Getenv("KINGRES_BENCH_PG_DSN")
	if dsn == "" {
		t.Skip("KINGRES_BENCH_PG_DSN not set")
	}
	ctx := context.Background()
	if err := PgxSetup(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	rec := NewRecorder()
	cfg := smallCfg()
	cfg.Duration = 3 * time.Second
	cfg.Rate = 100
	if err := RunRegister(ctx, cfg, PgxDialer(dsn), rec); err != nil {
		t.Fatal(err)
	}
	h := rec.History(nil)
	var ok int
	for _, o := range h.Ops {
		if o.Type == OK {
			ok++
		}
	}
	if ok < len(h.Ops)*9/10 {
		t.Fatalf("%d of %d operations ok", ok, len(h.Ops))
	}
	if r, err := Check(h, Config{Linearizable: true}); err != nil || len(r.Violations) != 0 {
		t.Fatalf("%v %+v", err, r)
	}
}
