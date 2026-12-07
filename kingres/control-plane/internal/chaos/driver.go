// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

// The Go driver of the failover and chaos workloads (design 12.2, decision
// B2). pgbench cannot run them: it ends at the first lost connection. Clients
// are goroutines, issue operations on a fixed open-loop schedule per client,
// reconnect at most once per operation, and record every operation at its
// invocation and its completion with the monotonic clock of the client.

// Conn is one client connection to a register table: the versioned register
// of H-mono (and the single-key mix of W8).
type Conn interface {
	// Read returns the value of the key (0 when the key was never written).
	Read(ctx context.Context, key string) (int64, error)
	// Write sets the key to value.
	Write(ctx context.Context, key string, value int64) error
	Close() error
}

// Dialer opens a connection. Several hosts and target_session_attrs (P5) are
// the dialer's business.
type Dialer func(ctx context.Context) (Conn, error)

// NotSentError marks an error raised before anything was sent (a failed
// dial): the operation certainly did not happen, so it completes as fail.
type NotSentError struct{ Err error }

func (e *NotSentError) Error() string { return "not sent: " + e.Err.Error() }
func (e *NotSentError) Unwrap() error { return e.Err }

// SQLStater is implemented by the error of a database driver that carries a
// SQLSTATE (pgconn.PgError does).
type SQLStater interface{ SQLState() string }

// Classify decides how an operation that returned err completed, and what to
// record as its SQLSTATE and cause. info is never read as fail: only an error
// that the server itself returned for the statement, before any commit, is a
// fail. A lost connection, a timeout, a cancelled context or a server that
// said it is shutting down is info: the statement or the commit may have been
// sent and applied.
func Classify(err error) (t OpType, sqlstate, cause string) {
	if err == nil {
		return OK, "", ""
	}
	var ns *NotSentError
	if errors.As(err, &ns) {
		return Fail, "", "not_sent"
	}
	var st SQLStater
	if errors.As(err, &st) {
		code := st.SQLState()
		switch {
		case strings.HasPrefix(code, "08"): // connection exception
			return Info, code, "connection"
		case strings.HasPrefix(code, "57P"): // shutdown, crash shutdown, cannot connect now
			return Info, code, "shutdown"
		case strings.HasPrefix(code, "XX"): // internal
			return Info, code, "internal"
		case code == "40001" || code == "40P01" || code == "25006" || code == "23505" || strings.HasPrefix(code, "22") || strings.HasPrefix(code, "42") || code == "KS001":
			// serialization failure, deadlock, read-only transaction, a
			// constraint, bad data, bad syntax, and the router's KS001 with
			// the transaction rolled back: the server said it did not happen.
			return Fail, code, "rejected"
		default:
			return Info, code, "unclassified"
		}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return Info, "", "timeout"
	case errors.Is(err, context.Canceled):
		return Info, "", "cancelled"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return Info, "", "connection"
	}
	var ne net.Error
	if errors.As(err, &ne) {
		if ne.Timeout() {
			return Info, "", "timeout"
		}
		return Info, "", "connection"
	}
	return Info, "", "unclassified"
}

// Recorder collects the history. It is safe for many clients.
type Recorder struct {
	mu    sync.Mutex
	start time.Time
	next  int
	ops   []Record
	// counts[second][class] with class "attempt", "ok", "fail:<sqlstate>",
	// "info:<cause>", "late" (measure M2).
	counts map[int64]map[string]int
}

// NewRecorder starts the monotonic clock of a run.
func NewRecorder() *Recorder {
	return &Recorder{start: time.Now(), counts: map[int64]map[string]int{}}
}

func (r *Recorder) now() int64 { return int64(time.Since(r.start)) }

func (r *Recorder) count(ns int64, class string) {
	sec := ns / int64(time.Second)
	m := r.counts[sec]
	if m == nil {
		m = map[string]int{}
		r.counts[sec] = m
	}
	m[class]++
}

// Begin notes the invocation of an operation and returns what to call at its
// completion.
func (r *Recorder) Begin(client int, workload, op, key string, value int64, host string, group int) (done func(value int64, err error)) {
	inv := r.now()
	r.mu.Lock()
	r.next++
	id := r.next
	r.count(inv, "attempt")
	r.mu.Unlock()
	return func(v int64, err error) {
		comp := r.now()
		t, sqlstate, cause := Classify(err)
		rec := Record{Rec: RecOp, ID: id, Client: client, Workload: workload, Op: op, Key: key, Value: value,
			InvokeNs: inv, CompleteNs: comp, Type: t, SQLState: sqlstate, Host: host, Group: group}
		if (op == "read" || op == "nextval") && t == OK {
			rec.Value = v
		}
		if err != nil {
			rec.Error = err.Error()
		}
		r.mu.Lock()
		r.ops = append(r.ops, rec)
		switch t {
		case OK:
			r.count(comp, "ok")
		case Fail:
			r.count(comp, "fail:"+sqlstate)
		default:
			r.count(comp, "info:"+cause)
		}
		r.mu.Unlock()
	}
}

// NoteLate records an operation that was due earlier than it was issued.
func (r *Recorder) NoteLate() {
	r.mu.Lock()
	r.count(r.now(), "late")
	r.mu.Unlock()
}

// History returns the operations in invocation order, with the observations
// the caller adds.
func (r *Recorder) History(obs []Record) *History {
	r.mu.Lock()
	defer r.mu.Unlock()
	ops := append([]Record(nil), r.ops...)
	sort.Slice(ops, func(i, j int) bool { return ops[i].ID < ops[j].ID })
	return &History{Ops: ops, Obs: obs}
}

// SecondCount is one line of the per-second table of M2.
type SecondCount struct {
	Second int64
	Counts map[string]int
}

// PerSecond returns the counts of every second of the run, in order. The
// attempts are always there beside the errors (design 12.2).
func (r *Recorder) PerSecond() []SecondCount {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []SecondCount
	for s, m := range r.counts {
		c := make(map[string]int, len(m))
		for k, v := range m {
			c[k] = v
		}
		out = append(out, SecondCount{s, c})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Second < out[j].Second })
	return out
}

// RegisterConfig describes the H-mono / W8 register workload.
type RegisterConfig struct {
	Workload  string        // WMono
	Clients   int           // goroutines, one connection each
	Keys      int           // keys "k0".."k<Keys-1>"; client i writes the keys with key%Writers == i
	Writers   int           // the first Writers clients write their own keys, the rest read
	Rate      float64       // operations per second per client, open loop
	Duration  time.Duration //
	OpTimeout time.Duration // statement timeout seen by the client
	Seed      uint64
	Host      string
	Group     int
}

func (c RegisterConfig) validate() error {
	switch {
	case c.Workload == "":
		return errors.New("driver: no workload name")
	case c.Clients < 1 || c.Writers < 1 || c.Writers > c.Clients:
		return fmt.Errorf("driver: %d clients with %d writers", c.Clients, c.Writers)
	case c.Keys < c.Writers:
		return fmt.Errorf("driver: %d keys cannot give each of %d writers one", c.Keys, c.Writers)
	case c.Rate <= 0 || c.Duration <= 0 || c.OpTimeout <= 0:
		return errors.New("driver: rate, duration and operation timeout must be positive")
	}
	return nil
}

// RunRegister runs the workload and records into rec. Every client issues an
// operation at fixed times (1/Rate apart) whether or not the previous one has
// finished its reconnect; an operation that starts later than it was due is
// counted as late. A writer writes strictly increasing values per key; a
// reader reads any key. A connection error closes the connection; the next
// operation reconnects once and does not retry the operation.
func RunRegister(ctx context.Context, cfg RegisterConfig, dial Dialer, rec *Recorder) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Duration)
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < cfg.Clients; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(cfg.Seed, uint64(i)+1))
			writer := i < cfg.Writers
			var own []string
			if writer {
				for k := i; k < cfg.Keys; k += cfg.Writers {
					own = append(own, fmt.Sprintf("k%d", k))
				}
			}
			versions := map[string]int64{}
			var conn Conn
			defer func() {
				if conn != nil {
					conn.Close()
				}
			}()
			interval := time.Duration(float64(time.Second) / cfg.Rate)
			// start each client at a different offset inside the first interval
			due := time.Now().Add(time.Duration(rng.Int64N(int64(interval))))
			for n := 0; ; n++ {
				if wait := time.Until(due); wait > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(wait):
					}
				} else if -wait > interval {
					rec.NoteLate()
				}
				if ctx.Err() != nil {
					return
				}
				due = due.Add(interval)
				var key, op string
				var val int64
				if writer {
					key = own[rng.IntN(len(own))]
					versions[key]++
					op, val = "write", versions[key]
				} else {
					key = fmt.Sprintf("k%d", rng.IntN(cfg.Keys))
					op = "read"
				}
				done := rec.Begin(i, cfg.Workload, op, key, val, cfg.Host, cfg.Group)
				octx, ocancel := context.WithTimeout(context.Background(), cfg.OpTimeout)
				var err error
				if conn == nil {
					conn, err = dial(octx)
					if err != nil {
						err = &NotSentError{err}
					}
				}
				var got int64
				if err == nil {
					if writer {
						err = conn.Write(octx, key, val)
					} else {
						got, err = conn.Read(octx, key)
					}
				}
				ocancel()
				if err != nil {
					if t, _, _ := Classify(err); t == Info && conn != nil {
						conn.Close() // never reused after an indeterminate result
						conn = nil
					}
				}
				done(got, err)
			}
		}(i)
	}
	wg.Wait()
	return nil
}

// NewRecorderAt starts the monotonic clock of a run at an earlier instant, so
// that a recorder created after the environment's clock began reads the same
// elapsed time as the environment (the checker compares the two).
func NewRecorderAt(start time.Time) *Recorder {
	return &Recorder{start: start, counts: map[int64]map[string]int{}}
}
