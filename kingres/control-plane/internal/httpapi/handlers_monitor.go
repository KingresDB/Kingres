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

// While an address is blocked, every request from it that carries a token that is not a valid session (the right
// scrape token or a wrong one) waits the same fixed metricsBlockedDelay before its answer, so a guesser gets at most a
// few guesses per second per address and the timing of the answer shows nothing. At most metricsMaxWaitersPerAddress
// requests of one address and metricsMaxWaiters requests in all wait at once; the others are answered 429 at once.
const (
	metricsBlockedDelay         = 2 * time.Second
	metricsMaxWaiters           = 64
	metricsMaxWaitersPerAddress = 4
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
	// token that is neither the configured scrape token nor a valid session is counted. While the address is blocked,
	// every request with a token that is not a valid session, the right scrape token or a wrong one, waits the same
	// metricsBlockedDelay under the caps of metricsDelay and is answered afterwards (the right token is served, a wrong
	// one gets 429 and is not counted again), so that someone who shares the address (a NAT, a proxy that is not listed
	// in trusted-proxies, a bastion) is not locked out of Prometheus (one scrape per 15 s does not notice the delay)
	// while a guesser gets at most a few guesses per second per address and learns nothing from the timing. The real
	// protection of the scrape token is a long random token (32 characters or more; kingresd warns at start when it is
	// shorter). A valid session is served at once.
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
		if blocked, _ := s.metricsFails.Blocked(key); blocked {
			if !s.metricsDelay(r, key) {
				w.Header().Set("Retry-After", "1")
				http.Error(w, "too many requests from this address; try again later", http.StatusTooManyRequests)
				return
			}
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
		// A token that is neither: while the address is blocked it waits the same delay as the right token and is
		// refused with 429 (over the caps at once); otherwise it is counted and refused with 401.
		if blocked, wait := s.metricsFails.Blocked(key); blocked {
			if !s.metricsDelay(r, key) {
				wait = time.Second
			}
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

// metricsDelay waits metricsBlockedDelay for a request with a token from a blocked address. It reports false at once
// when too many requests of the address (or in all) already wait, and when the request ended during the wait.
func (s *Server) metricsDelay(r *http.Request, key string) bool {
	select {
	case s.metricsWait <- struct{}{}:
		defer func() { <-s.metricsWait }()
	default:
		return false
	}
	s.metricsMu.Lock()
	if s.metricsWaitBy[key] >= metricsMaxWaitersPerAddress {
		s.metricsMu.Unlock()
		return false
	}
	s.metricsWaitBy[key]++
	s.metricsMu.Unlock()
	defer func() {
		s.metricsMu.Lock()
		if s.metricsWaitBy[key]--; s.metricsWaitBy[key] <= 0 {
			delete(s.metricsWaitBy, key)
		}
		s.metricsMu.Unlock()
	}()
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
