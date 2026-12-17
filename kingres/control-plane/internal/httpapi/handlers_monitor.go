// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
)

func (s *Server) monitorHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"listAlerts":       s.listAlerts,
		"acknowledgeAlert": s.acknowledgeAlert,
		"queryMetrics":     s.queryMetrics,
	}
}

var metricUnits = map[string]struct {
	unit string
	sum  bool
}{
	"cpuUsagePercent": {"percent", false}, "memoryUsedBytes": {"bytes", true}, "diskUsedBytes": {"bytes", true},
	"connections": {"count", true}, "replicationLagBytes": {"bytes", false}, "replicationLagSeconds": {"seconds", false},
	"databaseSizeBytes": {"bytes", true}, "transactionsPerSecond": {"countPerSecond", true},
	"queriesPerSecond": {"countPerSecond", true}, "bucketsUnderReplicated": {"count", true},
	// The data transfer (contract 0.19.0): the room the staged files hold, what is free on their file system, and the transfers that run and that are kept.
	"transferStagingUsedBytes": {"bytes", true}, "transferStagingFreeBytes": {"bytes", true}, "transfersRunning": {"count", true}, "transfersStaged": {"count", true},
}

func init() {
	// The counters of the client entry points (contract 0.7.0), per server and summed over servers.
	for _, p := range []string{"client", "clientStandby"} {
		for _, n := range []string{"ConnectionsAccepted", "ConnectionsActive", "ConnectionsRefused", "ConnectFailures", "ConnectionsMoved", "ConnectionsIdleClosed"} {
			metricUnits[p+n] = struct {
				unit string
				sum  bool
			}{"count", true}
		}
		for _, n := range []string{"BytesIn", "BytesOut"} {
			metricUnits[p+n] = struct {
				unit string
				sum  bool
			}{"bytes", true}
		}
	}
}

// A request with the right scrape token from an address that is blocked is served after this delay, so that guessing
// the token from that address is slowed to one guess per delay and connection slot; at most metricsMaxWaiters wait at
// once, the others are answered 429.
const (
	metricsBlockedDelay = 2 * time.Second
	metricsMaxWaiters   = 16
)

var errUnavailable = errors.New("backing store unavailable")

// metricsEndpoint serves the Prometheus text format at /metrics (outside the
// REST contract). It requires authentication: a bearer token of a session with
// the kingres_stats role or better, or the scrape token configured with
// metrics-token. Without either the endpoint answers 401.
func (s *Server) metricsEndpoint(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// /metrics is outside the guard of the operations: the refused tokens are counted here, per client address. Only a
	// token that is neither the configured scrape token nor a valid session is counted; while the address is blocked a
	// wrong token is answered 429 at once (it is not compared again). The right scrape token is still served, so that
	// someone who shares the address (a NAT, a proxy that is not listed in trusted-proxies, a bastion) cannot lock
	// Prometheus out, but only after metricsBlockedDelay: a guesser from that address learns of a right guess only after
	// the delay, and a scraper (one request per 15 s) does not notice it. The attacker is the guesser; the protection of
	// the scrape token is its length (kingresd warns at start when it is shorter than 32 characters).
	key := auth.AddressKey(s.clientIP(r))
	unauth := func(count bool) {
		if count {
			s.metricsFails.Record(key)
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="kingresd-metrics"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
	}
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	token = strings.TrimSpace(token)
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		// No token was tried: nothing is guessed, so nothing is counted.
		unauth(false)
		return
	}
	allowed := s.deps.MetricsToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.deps.MetricsToken)) == 1
	if allowed {
		if blocked, _ := s.metricsFails.Blocked(key); blocked && !s.metricsDelay(r) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "too many requests from this address; try again later", http.StatusTooManyRequests)
			return
		}
	}
	if !allowed {
		if sess, err := s.deps.Sessions.Lookup(token); err == nil && sess.Kind == auth.KindToken {
			// A valid session: the roles are the current ones, not those of the sign-in (CP-02).
			cur, perr := s.currentRoles(r, sess.Username)
			switch {
			case perr != nil && perr.Status == http.StatusUnauthorized:
				// The role may no longer sign in or has no cluster role: a valid token that is not allowed, not a guess.
				unauth(false)
				return
			case perr != nil:
				// The leader or the role store cannot be reached: the same answer as the guard gives, and not counted
				// as a refused token (a leader outage must not lock out a scraper that signed in).
				problem.Write(w, r.URL.Path, stateOf(r).id, perr)
				return
			case auth.Allows(cur, auth.RoleStats):
				allowed = true
			default:
				unauth(false)
				return
			}
		}
	}
	if !allowed {
		// A token that is neither: counted, and refused with 429 while the address is blocked.
		if blocked, wait := s.metricsFails.Blocked(key); blocked {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			http.Error(w, "too many refused tokens; try again later", http.StatusTooManyRequests)
			return
		}
		unauth(true)
		return
	}
	if s.deps.Setup.State() == setup.Uninitialized || s.deps.Metrics == nil {
		http.Error(w, "no metrics", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	s.deps.Metrics.WritePrometheus(w)
	if s.deps.ExtraMetrics != nil {
		s.deps.ExtraMetrics(w)
	}
}

// metricsDelay waits metricsBlockedDelay for a request that holds the right scrape token from a blocked address. It
// reports false when too many requests already wait or the request ended during the wait.
func (s *Server) metricsDelay(r *http.Request) bool {
	select {
	case s.metricsWait <- struct{}{}:
		defer func() { <-s.metricsWait }()
	default:
		return false
	}
	if s.deps.Sleep != nil {
		s.deps.Sleep(r.Context(), metricsBlockedDelay)
	} else {
		t := time.NewTimer(metricsBlockedDelay)
		defer t.Stop()
		select {
		case <-t.C:
		case <-r.Context().Done():
		}
	}
	return r.Context().Err() == nil
}
