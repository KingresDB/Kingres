// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"context"
	"errors"
	"io"
	"net"
	"sort"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

// The health probe of the primaries (issue 65).
//
//   - An answer is reused for primaryProbeTTL (the console and monitors ask for the overview every few seconds), and concurrent callers share one probe per
//     instance (no more than one connection to an instance is under way): the summary is also read by the rebalance planner and the database list.
//   - At most primaryProbeParallel probes run at once.
//   - Only a failure at the level of the connection counts (refused, timeout, a closed connection, a server that says it cannot accept connections now): a
//     login that is refused (password, pg_hba, certificate), a server with too many clients and a failure of TLS or of the client's own configuration all show
//     that something answers, and are not "down". A primary is down after primaryProbeFailures such failures in a row, so one lost packet or one busy
//     moment does not turn the status of the cluster.
const (
	primaryProbeTimeout  = 2 * time.Second
	primaryProbeTTL      = 3 * time.Second
	primaryProbeFailures = 2
	primaryProbeParallel = 8
)

// primaryProbeEpoch is the start of the monotonic clock that the age of an answer is read on (time.Since uses the monotonic reading).
var primaryProbeEpoch = time.Now()

// monotonic is the time on the monotonic clock; a test gives another (Store.mono).
func (s *Store) monotonic() time.Duration {
	if s.mono != nil {
		return s.mono()
	}
	return time.Since(primaryProbeEpoch)
}

// probeState is what is known of one instance: the number of connection failures in a row, the time of the latest probe and the probe under way.
type probeState struct {
	at     time.Duration // on the monotonic clock of the process (primaryProbeEpoch), never the wall clock: a step of the clock must not keep or drop an answer
	have   bool          // an answer has been recorded
	fails  int
	err    error
	flight chan struct{} // closed when the probe under way ends; nil when none
}

// probeInstance asks whether an instance accepts a connection now.
func (s *Store) probeInstance(ctx context.Context, host string, port int) error {
	if s.probe != nil {
		return s.probe(ctx, host, port)
	}
	ctx, cancel := context.WithTimeout(ctx, primaryProbeTimeout)
	defer cancel()
	conn, err := s.connectInstance(ctx, host, port)
	if err != nil {
		return err
	}
	return conn.Close(context.WithoutCancel(ctx))
}

// localResourceError says that the failure is of this process or host (no free descriptor, buffer or local port, a refused permission), not of the server.
func localResourceError(err error) bool {
	for _, e := range []error{syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM, syscall.EADDRNOTAVAIL, syscall.EACCES, syscall.EPERM} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// connectionFailure says whether the error means that nothing accepts a connection (as opposed to something answering and saying no).
func connectionFailure(err error) bool {
	if err == nil {
		return false
	}
	if localResourceError(err) {
		return false // our own limits (descriptors, buffers, ports) say nothing about the server
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code == "57P03" // cannot_connect_now: starting up, shutting down; every other server error is an answer
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var oe *net.OpError
	return errors.As(err, &oe) && oe.Op == "dial"
}

// primaryDown tells whether the instance at host:port is down: its latest probe is fresh (it is made now when it is not, or joined when one is under way)
// and primaryProbeFailures in a row failed at the level of the connection. known is false when the caller gave up before an answer. The probe belongs to
// every caller that waits for it, not to the one that started it: it runs on its own and ends by its own time limit, and a caller can leave at any time.
func (s *Store) primaryDown(ctx context.Context, key, host string, port int) (down, known bool) {
	for {
		s.probeMu.Lock()
		if s.probed == nil {
			s.probed = map[string]*probeState{}
		}
		if s.probeSem == nil {
			s.probeSem = make(chan struct{}, primaryProbeParallel)
		}
		st := s.probed[key]
		if st == nil {
			st = &probeState{}
			s.probed[key] = st
		}
		if st.have && s.monotonic()-st.at < primaryProbeTTL {
			d := st.fails >= primaryProbeFailures
			s.probeMu.Unlock()
			return d, true
		}
		f := st.flight
		if f == nil {
			f = make(chan struct{})
			st.flight = f
			go s.runProbe(context.WithoutCancel(ctx), st, f, host, port)
		}
		s.probeMu.Unlock()
		select {
		case <-f:
		case <-ctx.Done():
			return false, false
		}
	}
}

// runProbe makes the probe of one instance (at most primaryProbeParallel at once), records the answer in st and ends the flight f.
func (s *Store) runProbe(ctx context.Context, st *probeState, f chan struct{}, host string, port int) {
	s.probeMu.Lock()
	sem := s.probeSem
	s.probeMu.Unlock()
	sem <- struct{}{}
	err := s.probeInstance(ctx, host, port)
	<-sem

	s.probeMu.Lock()
	was := st.fails >= primaryProbeFailures
	if connectionFailure(err) {
		st.fails++
		st.err = err
	} else {
		st.fails, st.err = 0, nil
	}
	st.at, st.have = s.monotonic(), true
	st.flight = nil
	d := st.fails >= primaryProbeFailures
	lastErr := st.err
	s.probeMu.Unlock()
	close(f)
	if d && !was {
		s.opts.Logger.Warn("the primary of a shard group does not accept connections", "host", host, "port", port, "failures_in_a_row", primaryProbeFailures, "error", lastErr)
	}
}

// unreachablePrimaries returns the catalog groups whose active primary does not accept a connection. The catalog says which instance is the primary of a group; it
// does not say that the instance is up (a server whose container was killed and restarted answers heartbeats while its instance does not start, and until a
// failover moves the role the catalog is unchanged), so the health of the cluster looks at the instances too (issue 65).
func (s *Store) unreachablePrimaries(ctx context.Context, cat *catalog) map[int32]bool {
	down, _ := s.probePrimaries(ctx, cat)
	return down
}

// probePrimaries is unreachablePrimaries that also names the groups whose primary could not be asked (the caller gave up before an answer): their state is
// unknown, which is not the same as up.
func (s *Store) probePrimaries(ctx context.Context, cat *catalog) (down, unknown map[int32]bool) {
	down, unknown = map[int32]bool{}, map[int32]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for g := range cat.groups {
		pr, ok := cat.activePrimary(g)
		if !ok {
			continue // no active primary at all: counted by the catalog already
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, known := s.primaryDown(ctx, pr.Host+":"+strconv.Itoa(pr.Port), pr.Host, pr.Port)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case !known || ctx.Err() != nil:
				unknown[g] = true
			case d:
				down[g] = true
			}
		}()
	}
	wg.Wait()
	return down, unknown
}

// clusterHealth is the overall health of a summary whose servers and buckets are counted. unreachable is the number of groups whose active primary does not
// accept connections: with buckets in them the cluster is critical (those buckets are unavailable, counted by the caller), without them degraded.
func clusterHealth(sum store.ClusterSummary, unreachable int) string {
	switch {
	case sum.Buckets.Unavailable > 0 || !sum.MapGroupAvailable:
		return "critical"
	case unreachable > 0 || sum.Buckets.UnderReplicated > 0 || sum.Buckets.Unknown > 0 || sum.UnderReplicatedGroups > 0 || sum.Servers.Dead > 0 || sum.Servers.Suspect > 0 || sum.Servers.Draining > 0 || sum.Servers.PendingRebalance > 0:
		return "degraded"
	}
	return "healthy"
}

// UnavailablePrimaries returns the shard groups whose active primary does not accept connections (the same probe as the overview: it needs
// primaryProbeFailures failures in a row, so one lost packet raises nothing). The manager leader raises the alert unavailableBuckets for each of them. A group
// whose primary could not be asked is not in the answer: nothing is claimed of it.
func (s *Store) UnavailablePrimaries(ctx context.Context) ([]int32, error) {
	cat, err := s.loadCatalog(ctx)
	if err != nil {
		return nil, err
	}
	down, _ := s.probePrimaries(ctx, cat)
	out := make([]int32, 0, len(down))
	for g := range down {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}
