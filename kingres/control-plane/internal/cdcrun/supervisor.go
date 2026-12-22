// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdckeeper"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// Supervisor starts and stops the runner and the observer of every PostgreSQL mirror to match its record (design section 18, the keeper's pass by state). The keeper calls
// Reconcile in each pass; the goroutines belong to the leader's context and end with it.
type Supervisor struct {
	Records interface {
		ListMirrors(ctx context.Context) ([]cdcstore.Mirror, error)
	}
	// Runner returns the runner of a mirror, or nil when it is not a mirror this package runs (another source kind: the runner of Debezium is not part of this).
	Runner func(ctx context.Context, m cdcstore.Mirror) (*Runner, error)
	// Observer returns the function that reads the source's slot for a mirror (nil: no observer). It is called every ObserveEvery.
	ObserveSlot func(ctx context.Context, m cdcstore.Mirror) (cdcnative.SlotState, error)
	// MaxRetainedBytes is cdc.maxRetainedWalBytes.
	MaxRetainedBytes func(ctx context.Context) int64
	// OnCutoverViolation is called when the applier of a mirror in a cutover meets a foreign key violation (writers that are not stopped); it drops the cutover's foreign keys.
	OnCutoverViolation func(ctx context.Context, mirrorID int64) error
	// MaxMirrors is cdc.maxMirrors, the most runners at a time (0 or nil: no limit).
	MaxMirrors func(ctx context.Context) int
	// UsesRunner says whether the mirror's reader is a runner (a JVM of the sidecar or the package: a Debezium kind); MaxRunners is the most such runners at a time, the capacity of the
	// runner (the sidecar's maxRunners on Kubernetes); 0 or nil: no limit. A native PostgreSQL mirror counts only against MaxMirrors (ADR 0086).
	UsesRunner func(ctx context.Context, m cdcstore.Mirror) bool
	MaxRunners func(ctx context.Context) int
	// MaxRestarts is cdc.runnerMaxRestarts (0 or nil: DefaultMaxRestarts).
	MaxRestarts func(ctx context.Context) int
	Log         *slog.Logger
	Metrics     *Metrics
	// ObserveEvery is the period of the observer (default 10 s); MinRestart the shortest time between two starts of a runner (default 3 s).
	ObserveEvery time.Duration
	MinRestart   time.Duration

	mu      sync.Mutex
	runs    map[int64]*runState
	obs     map[int64]*obsState
	acts    map[int64]*Activity
	limited map[int64]bool
}

type runState struct {
	cancel context.CancelFunc
	done   chan struct{}
	jvm    bool
}

type obsState struct {
	cancel context.CancelFunc
	mu     sync.Mutex
	last   *cdckeeper.Observation
	at     time.Time
}

// Observed is the keeper's hook: what the observer of a mirror last read, if it read within three periods.
func (s *Supervisor) Observed(id int64) (cdckeeper.Observation, bool) {
	s.mu.Lock()
	o := s.obs[id]
	s.mu.Unlock()
	if o == nil {
		return cdckeeper.Observation{}, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.last == nil || time.Since(o.at) > 3*s.every() {
		return cdckeeper.Observation{}, false
	}
	return *o.last, true
}

func (s *Supervisor) every() time.Duration {
	if s.ObserveEvery > 0 {
		return s.ObserveEvery
	}
	return 10 * time.Second
}

func observing(state string) bool {
	switch state {
	case "snapshotting", "streaming", "degraded", "paused", "broken", "cutover":
		return true
	}
	return false
}

// Reconcile brings the goroutines in line with the records.
func (s *Supervisor) Reconcile(ctx context.Context) error {
	mirrors, err := s.Records.ListMirrors(ctx)
	if err != nil {
		return err
	}
	// which mirrors use a runner is asked before the lock is taken: the answer may read the store, and the lock must not be held across a slow read (it also guards Running(), which
	// the server's report calls)
	uses := map[int64]bool{}
	if s.UsesRunner != nil {
		for _, m := range mirrors {
			if running(m.State) {
				uses[m.ID] = s.UsesRunner(ctx, m)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runs == nil {
		s.runs, s.obs = map[int64]*runState{}, map[int64]*obsState{}
	}
	seen := map[int64]bool{}
	for _, m := range mirrors {
		seen[m.ID] = true
		rs := s.runs[m.ID]
		if rs != nil {
			select {
			case <-rs.done:
				delete(s.runs, m.ID)
				rs = nil
			default:
			}
		}
		if running(m.State) && rs == nil {
			if max := s.maxMirrors(ctx); max > 0 && len(s.runs) >= max {
				// cdc.maxMirrors: a mirror over the limit waits for a free place and is started when another one ends (review of phase 25 M1)
				if !s.limited[m.ID] {
					s.Log.Warn("a mirror waits: the number of running mirrors is at cdc.maxMirrors", "mirror", m.ID, "limit", max)
					if s.limited == nil {
						s.limited = map[int64]bool{}
					}
					s.limited[m.ID] = true
				}
				continue
			}
			jvm := uses[m.ID]
			if max := s.maxRunners(ctx); jvm && max > 0 && s.runnersRunning() >= max {
				if !s.limited[m.ID] {
					s.Log.Warn("a mirror waits: the runners of the sidecar are at their capacity (maxRunners)", "mirror", m.ID, "limit", max)
					if s.limited == nil {
						s.limited = map[int64]bool{}
					}
					s.limited[m.ID] = true
				}
				continue
			}
			delete(s.limited, m.ID)
			r, err := s.Runner(ctx, m)
			if err != nil {
				s.Log.Warn("a mirror cannot be started", "mirror", m.ID, "error", err)
				continue
			}
			if r != nil {
				s.start(ctx, m.ID, r, jvm)
			}
		} else if !running(m.State) && rs != nil {
			rs.cancel()
			<-rs.done
			delete(s.runs, m.ID)
		}
		o := s.obs[m.ID]
		if observing(m.State) && o == nil && s.ObserveSlot != nil {
			s.startObserver(ctx, m)
		} else if !observing(m.State) && o != nil {
			o.cancel()
			delete(s.obs, m.ID)
			if s.Metrics != nil {
				s.Metrics.Forget(m.ID)
			}
		}
	}
	for id, rs := range s.runs {
		if !seen[id] {
			rs.cancel()
			<-rs.done
			delete(s.runs, id)
		}
	}
	return nil
}

func (s *Supervisor) start(ctx context.Context, id int64, r *Runner, jvm bool) {
	rctx, cancel := context.WithCancel(ctx)
	rs := &runState{cancel: cancel, done: make(chan struct{}), jvm: jvm}
	s.runs[id] = rs
	if r.OnCutoverViolation == nil {
		r.OnCutoverViolation = s.OnCutoverViolation
	}
	if r.Activity == nil {
		r.Activity = s.activityLocked(id)
	}
	minGap := s.MinRestart
	if minGap <= 0 {
		minGap = 3 * time.Second
	}
	go func() {
		defer close(rs.done)
		backoff := time.Second
		var limiter restartLimiter
		for rctx.Err() == nil {
			began := time.Now()
			err := r.Run(rctx)
			if err == nil {
				return // the run decided: the record says what happens next
			}
			if !errors.Is(err, ErrRestart) {
				s.Log.Warn("a mirror stopped with an error and is started again", "mirror", id, "error", err)
				_ = r.Store.AppendEvent(rctx, id, "runner_error", "", map[string]string{"error": clip(err.Error())})
				max := DefaultMaxRestarts
				if s.MaxRestarts != nil {
					if v := s.MaxRestarts(rctx); v > 0 {
						max = v
					}
				}
				if limiter.failed(time.Now(), max) {
					// more than cdc.runnerMaxRestarts in an hour: the mirror is paused with the last error and the alert, never restarted for ever
					if perr := pauseFailing(rctx, r, err); perr != nil {
						s.Log.Warn("a mirror whose runner fails could not be paused", "mirror", id, "error", perr)
					} else {
						return
					}
				}
				select {
				case <-time.After(backoff):
				case <-rctx.Done():
					return
				}
				backoff = min(backoff*2, 30*time.Second)
			} else if d := time.Since(began); d < minGap {
				select {
				case <-time.After(minGap - d):
				case <-rctx.Done():
					return
				}
			}
		}
	}()
}

func clip(s string) string {
	if len(s) > 500 {
		return s[:500]
	}
	return s
}

func (s *Supervisor) startObserver(ctx context.Context, m cdcstore.Mirror) {
	octx, cancel := context.WithCancel(ctx)
	o := &obsState{cancel: cancel}
	s.obs[m.ID] = o
	go func() {
		t := time.NewTicker(s.every())
		defer t.Stop()
		for {
			rctx, c := context.WithTimeout(octx, 3*s.every())
			slot, err := s.ObserveSlot(rctx, m)
			c()
			if errors.Is(err, ErrNoSlot) {
				return // nothing to read at a source of this kind
			}
			if err == nil {
				var limit int64 = 20 << 30
				if s.MaxRetainedBytes != nil {
					limit = s.MaxRetainedBytes(octx)
				}
				ob, lag := cdcnative.Observe(slot, limit, false)
				o.mu.Lock()
				o.last, o.at = &ob, time.Now()
				o.mu.Unlock()
				if s.Metrics != nil && lag >= 0 {
					s.Metrics.SetLagBytes(m.ID, lag)
				}
			}
			select {
			case <-t.C:
			case <-octx.Done():
				return
			}
		}
	}()
}

// StopAll ends every goroutine (the leader's term is over).
func (s *Supervisor) StopAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, rs := range s.runs {
		rs.cancel()
		<-rs.done
		delete(s.runs, id)
	}
	for id, o := range s.obs {
		o.cancel()
		delete(s.obs, id)
	}
}

// Activity returns the activity record of a mirror's stream (made on first use, kept across restarts of the runner, so that a restart does not look like a new leader).
func (s *Supervisor) Activity(id int64) *Activity {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activityLocked(id)
}

func (s *Supervisor) activityLocked(id int64) *Activity {
	if s.acts == nil {
		s.acts = map[int64]*Activity{}
	}
	a := s.acts[id]
	if a == nil {
		a = NewActivity(time.Now())
		s.acts[id] = a
	}
	return a
}

func (s *Supervisor) maxMirrors(ctx context.Context) int {
	if s.MaxMirrors == nil {
		return 0
	}
	return s.MaxMirrors(ctx)
}

// ErrNoSlot is returned by ObserveSlot for a mirror whose source has no slot (the kinds of the runner process): its observer ends instead of asking again every period.
var ErrNoSlot = errors.New("cdcrun: the source of the mirror has no slot")

// Running lists the mirrors whose runner this supervisor runs now, in order (the report of listCdcServers).
func (s *Supervisor) Running() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]int64, 0, len(s.runs))
	for id := range s.runs {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (s *Supervisor) maxRunners(ctx context.Context) int {
	if s.MaxRunners == nil {
		return 0
	}
	return s.MaxRunners(ctx)
}

// runnersRunning counts the runs that use a runner; the caller holds s.mu.
func (s *Supervisor) runnersRunning() int {
	n := 0
	for _, rs := range s.runs {
		if rs.jvm {
			n++
		}
	}
	return n
}
