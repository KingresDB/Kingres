// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

func twoGroupCatalog() *catalog {
	nodes := []node{
		{ID: 1, Group: 0, Host: "10.0.0.1", Port: 5432, Role: "primary", Active: true},
		{ID: 2, Group: 1, Host: "10.0.0.2", Port: 5432, Role: "primary", Active: true},
		{ID: 3, Group: 1, Host: "10.0.0.1", Port: 5433, Role: "standby", Active: true},
		{ID: 4, Group: 2, Host: "10.0.0.3", Port: 5432, Role: "primary", Active: false},
	}
	c := &catalog{nodes: nodes, groups: map[int32][]node{}}
	for _, n := range nodes {
		c.groups[n.Group] = append(c.groups[n.Group], n)
	}
	return c
}

var errRefused = &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}

// fakeClock is a clock that a test moves while probes read it.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
	m  time.Duration // the monotonic clock: moved by add, not by a step of the wall clock
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.m += d
	c.mu.Unlock()
}

func (c *fakeClock) mono() time.Duration { c.mu.Lock(); defer c.mu.Unlock(); return c.m }

// step moves the wall clock only (an NTP step, a resume): the monotonic clock does not follow.
func (c *fakeClock) step(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }

func probeStore(clk *fakeClock, probe func(context.Context, string, int) error) *Store {
	s := &Store{opts: Options{Logger: slog.New(slog.DiscardHandler)}, now: clk.now, mono: clk.mono}
	s.probe = probe
	return s
}

// The catalog calls the primary of a group active until a failover moves the role; the overall health must look at the instance as well (issue 65: the container
// of a server was killed and restarted, its kingresd answered heartbeats, its instance did not start, and the cluster stayed "healthy"). One failed connection
// is not enough (M3): the second one in a row, at least one lifetime of an answer later, makes the primary down.
func TestUnreachablePrimariesAreFoundAfterTwoFailuresInARow(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	down := map[string]bool{"10.0.0.2:5432": true}
	clk := newClock()
	s := probeStore(clk, func(_ context.Context, host string, port int) error {
		calls.Add(1)
		mu.Lock()
		defer mu.Unlock()
		if down[host+":"+strconv.Itoa(port)] {
			return fmt.Errorf("failed to connect: %w", errRefused)
		}
		return nil
	})
	cat := twoGroupCatalog()
	if got := s.unreachablePrimaries(context.Background(), cat); len(got) != 0 {
		t.Fatalf("one failed probe made %v down", got)
	}
	if calls.Load() != 2 {
		t.Errorf("%d probes, want one per active primary (2)", calls.Load())
	}
	// Within the lifetime of an answer nothing is asked again.
	if got := s.unreachablePrimaries(context.Background(), cat); len(got) != 0 || calls.Load() != 2 {
		t.Errorf("second look: %v after %d probes", got, calls.Load())
	}
	// The second failure in a row: down.
	clk.add(primaryProbeTTL + time.Second)
	if got := s.unreachablePrimaries(context.Background(), cat); len(got) != 1 || !got[1] {
		t.Fatalf("down groups = %v, want only group 1 (group 2 has no active primary and is the catalog's to report)", got)
	}
	// It stays down for the lifetime of the answer, and nothing is asked in that time.
	n := calls.Load()
	if got := s.unreachablePrimaries(context.Background(), cat); len(got) != 1 || calls.Load() != n {
		t.Errorf("repeated look: %v after %d more probes", got, calls.Load()-n)
	}
	// After it, the primary is back, at once (one answer is enough to be up).
	clk.add(primaryProbeTTL + time.Second)
	mu.Lock()
	down["10.0.0.2:5432"] = false
	mu.Unlock()
	if got := s.unreachablePrimaries(context.Background(), cat); len(got) != 0 {
		t.Errorf("a primary that is back is still down: %v", got)
	}
	// A failure that is not followed by another resets nothing but the count: fail, answer, fail is never down.
	for i, fail := range []bool{true, false, true, false, true} {
		clk.add(primaryProbeTTL + time.Second)
		mu.Lock()
		down["10.0.0.2:5432"] = fail
		mu.Unlock()
		if got := s.unreachablePrimaries(context.Background(), cat); len(got) != 0 {
			t.Errorf("step %d: an alternating primary is down: %v", i, got)
		}
	}
	// A caller that gave up learns nothing and says nothing.
	clk.add(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mu.Lock()
	down["10.0.0.2:5432"] = true
	mu.Unlock()
	for i := 0; i < 3; i++ {
		clk.add(time.Hour)
		if got := s.unreachablePrimaries(ctx, cat); len(got) != 0 {
			t.Errorf("a cancelled look reported %v", got)
		}
	}
}

// What is not a failure of the connection is an answer: the primary is up (M3).
func TestOnlyFailuresOfTheConnectionCountAsDown(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		down bool
	}{
		"refused":                       {fmt.Errorf("failed to connect to `host=10.0.0.2`: %w", errRefused), true},
		"timeout at dial":               {&net.OpError{Op: "dial", Err: timeoutErr{}}, true},
		"deadline exceeded":             {fmt.Errorf("x: %w", context.DeadlineExceeded), true},
		"closed by the peer":            {fmt.Errorf("x: %w", io.EOF), true},
		"cut off":                       {io.ErrUnexpectedEOF, true},
		"starting up":                   {&pgconn.PgError{Code: "57P03", Message: "the database system is starting up"}, true},
		"password rejected":             {&pgconn.PgError{Code: "28P01", Message: "password authentication failed"}, false},
		"pg_hba rejects":                {&pgconn.PgError{Code: "28000", Message: "no pg_hba.conf entry"}, false},
		"too many clients":              {&pgconn.PgError{Code: "53300", Message: "sorry, too many clients already"}, false},
		"tls alert":                     {&net.OpError{Op: "remote error", Err: errors.New("tls: bad certificate")}, false},
		"no certificate to present":     {fmt.Errorf("%w: no certificate for the node connection", store.ErrUnavailable), false},
		"no descriptor left (EMFILE)":   {&net.OpError{Op: "dial", Net: "tcp", Err: syscall.EMFILE}, false},
		"no file table room (ENFILE)":   {&net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("socket: %w", syscall.ENFILE)}, false},
		"no local port (EADDRNOTAVAIL)": {&net.OpError{Op: "dial", Net: "tcp", Err: syscall.EADDRNOTAVAIL}, false},
		"no buffers (ENOBUFS)":          {&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ENOBUFS}, false},
		"invalid port":                  {errors.New("invalid port 0 for node x"), false},
		"no error":                      {nil, false},
	} {
		if got := connectionFailure(tc.err); got != tc.down {
			t.Errorf("%s: down=%v, want %v", name, got, tc.down)
		}
	}
	// And through the probe: any number of rejected logins never makes a primary down.
	clk := newClock()
	s := probeStore(clk, func(context.Context, string, int) error {
		return &pgconn.PgError{Code: "28P01", Message: "password authentication failed"}
	})
	for i := 0; i < 5; i++ {
		clk.add(primaryProbeTTL + time.Second)
		if got := s.unreachablePrimaries(context.Background(), twoGroupCatalog()); len(got) != 0 {
			t.Fatalf("round %d: a primary that rejects the login is down: %v", i, got)
		}
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// Concurrent summaries share one probe per instance, and no more than primaryProbeParallel run at once (L1).
func TestConcurrentSummariesShareOneProbe(t *testing.T) {
	var calls, running, peak atomic.Int32
	release := make(chan struct{})
	clk := newClock()
	s := probeStore(clk, func(context.Context, string, int) error {
		calls.Add(1)
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		<-release
		running.Add(-1)
		return nil
	})
	cat := twoGroupCatalog()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); s.unreachablePrimaries(context.Background(), cat) }()
	}
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // anything extra would have started by now
	close(release)
	wg.Wait()
	if calls.Load() != 2 {
		t.Errorf("%d probes for 20 concurrent summaries of 2 primaries, want 2", calls.Load())
	}

	// Bounded parallelism: many primaries, never more than primaryProbeParallel at a time.
	calls.Store(0)
	peak.Store(0)
	release = make(chan struct{})
	big := &catalog{groups: map[int32][]node{}}
	for g := int32(0); g < 30; g++ {
		n := node{ID: g + 1, Group: g, Host: "10.1.0." + strconv.Itoa(int(g)), Port: 5432, Role: "primary", Active: true}
		big.nodes = append(big.nodes, n)
		big.groups[g] = []node{n}
	}
	done := make(chan struct{})
	go func() { s.unreachablePrimaries(context.Background(), big); close(done) }()
	time.Sleep(200 * time.Millisecond)
	if peak.Load() > primaryProbeParallel {
		t.Errorf("%d probes at once, the limit is %d", peak.Load(), primaryProbeParallel)
	}
	go func() {
		for {
			select {
			case release <- struct{}{}:
			case <-done:
				return
			}
		}
	}()
	<-done
	if calls.Load() != 30 || peak.Load() > primaryProbeParallel {
		t.Errorf("calls %d (want 30), peak %d (limit %d)", calls.Load(), peak.Load(), primaryProbeParallel)
	}
}

// A caller whose context ends while it waits for a shared probe leaves, and the probe still ends for the others.
func TestAWaitingCallerCanLeave(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	clk := newClock()
	s := probeStore(clk, func(context.Context, string, int) error {
		started <- struct{}{}
		<-release
		return errRefused
	})
	cat := twoGroupCatalog()
	go s.unreachablePrimaries(context.Background(), cat)
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	begin := time.Now()
	if got := s.unreachablePrimaries(ctx, cat); len(got) != 0 {
		t.Errorf("a caller that left reported %v", got)
	}
	if time.Since(begin) > 3*time.Second {
		t.Error("the waiting caller did not leave")
	}
	close(release)
}

func TestClusterHealthSeesAnUnreachablePrimary(t *testing.T) {
	ok := store.ClusterSummary{MapGroupAvailable: true}
	if got := clusterHealth(ok, 0); got != "healthy" {
		t.Fatalf("nothing wrong: %s", got)
	}
	// A primary that is down in a group without buckets: degraded. This is the line that said "healthy" before.
	if got := clusterHealth(ok, 1); got != "degraded" {
		t.Errorf("an unreachable primary without buckets: %s", got)
	}
	// With buckets in it they are unavailable (the caller counts them): critical, as for any group without a primary.
	withBuckets := ok
	withBuckets.Buckets.Unavailable = 8
	if got := clusterHealth(withBuckets, 1); got != "critical" {
		t.Errorf("an unreachable primary with buckets: %s", got)
	}
	noMap := store.ClusterSummary{MapGroupAvailable: false}
	if got := clusterHealth(noMap, 1); got != "critical" {
		t.Errorf("the map group down: %s", got)
	}
}

// L5: the age of an answer is read on the monotonic clock. A step of the wall clock (backwards or forwards) neither keeps a stale answer nor drops a fresh one.
func TestTheProbeCacheFollowsTheMonotonicClock(t *testing.T) {
	clk := newClock()
	var calls atomic.Int32
	s := probeStore(clk, func(context.Context, string, int) error { calls.Add(1); return errRefused })
	cat := twoGroupCatalog()
	s.unreachablePrimaries(context.Background(), cat)
	first := calls.Load()
	clk.step(-time.Hour) // the wall clock jumps back
	s.unreachablePrimaries(context.Background(), cat)
	clk.step(time.Hour * 48) // and far forward
	s.unreachablePrimaries(context.Background(), cat)
	if calls.Load() != first {
		t.Fatalf("a step of the wall clock made a new probe: %d, then %d", first, calls.Load())
	}
	clk.add(primaryProbeTTL + time.Millisecond)
	s.unreachablePrimaries(context.Background(), cat)
	if calls.Load() == first {
		t.Fatal("the answer outlived its time on the monotonic clock")
	}
}
