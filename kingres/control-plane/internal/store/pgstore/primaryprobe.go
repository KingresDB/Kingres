// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

// primaryProbeTimeout bounds one probe; primaryProbeTTL is how long an answer is reused (the console and monitors ask for the overview every few seconds).
const (
	primaryProbeTimeout = 2 * time.Second
	primaryProbeTTL     = 3 * time.Second
)

type probeAnswer struct {
	at  time.Time
	err error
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

// unreachablePrimaries returns the catalog groups whose active primary does not accept a connection. The catalog says which instance is the primary of a group; it
// does not say that the instance is up (a server whose container was killed and restarted answers heartbeats while its instance does not start, and until a
// failover moves the role the catalog is unchanged), so the health of the cluster looks at the instances too (issue 65).
func (s *Store) unreachablePrimaries(ctx context.Context, cat *catalog) map[int32]bool {
	down := map[int32]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	now := s.now()
	for g := range cat.groups {
		pr, ok := cat.activePrimary(g)
		if !ok {
			continue // no active primary at all: counted by the catalog already
		}
		key := pr.Host + ":" + strconv.Itoa(pr.Port)
		s.probeMu.Lock()
		cached, hit := s.probed[key]
		s.probeMu.Unlock()
		if hit && now.Sub(cached.at) < primaryProbeTTL {
			if cached.err != nil {
				down[g] = true
			}
			continue
		}
		first := !hit || cached.err == nil // a primary that stays down is logged once, not at every poll
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.probeInstance(ctx, pr.Host, pr.Port)
			if ctx.Err() != nil {
				return // the caller gave up: nothing is known, nothing is said
			}
			s.probeMu.Lock()
			if s.probed == nil {
				s.probed = map[string]probeAnswer{}
			}
			s.probed[key] = probeAnswer{at: now, err: err}
			s.probeMu.Unlock()
			if err != nil {
				if first {
					s.opts.Logger.Warn("the primary of a shard group does not accept connections", "group", g, "node_id", pr.ID, "host", pr.Host, "port", pr.Port, "error", err)
				}
				mu.Lock()
				down[g] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return down
}

// clusterHealth is the overall health of a summary whose servers and buckets are counted. unreachable is the number of groups whose active primary does not
// accept connections: with buckets in them the cluster is critical (those buckets are unavailable, counted by the caller), without them degraded.
func clusterHealth(sum store.ClusterSummary, unreachable int) string {
	switch {
	case sum.Buckets.Unavailable > 0 || !sum.MapGroupAvailable:
		return "critical"
	case unreachable > 0 || sum.Buckets.UnderReplicated > 0 || sum.Servers.Dead > 0 || sum.Servers.Suspect > 0 || sum.Servers.Draining > 0 || sum.Servers.PendingRebalance > 0:
		return "degraded"
	}
	return "healthy"
}
