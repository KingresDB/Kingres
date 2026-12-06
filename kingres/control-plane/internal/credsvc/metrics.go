// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The metrics of the store (design 9.4): kingres_secret_state{kind,state} (the number of secret and server pairs in each state at the last pass of the reconcile of
// the leader), kingres_secret_uses_total{kind} (the successful opens on this server) and kingres_secret_push_seconds (the sum and the count of the time of the
// calls of the leader that write a slot). Labels are kinds and states: no id, no server, no value.

type metrics struct {
	mu        sync.Mutex
	states    map[secretstore.Kind]map[string]int
	pushNanos int64
	pushCount int64
}

func (m *metrics) observePush(d time.Duration) {
	m.mu.Lock()
	m.pushNanos += int64(d)
	m.pushCount++
	m.mu.Unlock()
}

func (m *metrics) setStates(s map[secretstore.Kind]map[string]int) {
	m.mu.Lock()
	m.states = s
	m.mu.Unlock()
}

// Metrics writes the lines in the Prometheus text format.
func (s *Service) Metrics(w io.Writer) {
	s.met.mu.Lock()
	states := s.met.states
	nanos, count := s.met.pushNanos, s.met.pushCount
	s.met.mu.Unlock()
	fmt.Fprintln(w, "# TYPE kingres_secret_state gauge")
	for _, k := range secretstore.Kinds() {
		var names []string
		for st := range states[k] {
			names = append(names, st)
		}
		sort.Strings(names)
		for _, st := range names {
			fmt.Fprintf(w, "kingres_secret_state{kind=%q,state=%q} %d\n", string(k), st, states[k][st])
		}
	}
	fmt.Fprintln(w, "# TYPE kingres_secret_uses_total counter")
	if s.Local != nil {
		uses := s.Local.Uses()
		for _, k := range secretstore.Kinds() {
			fmt.Fprintf(w, "kingres_secret_uses_total{kind=%q} %d\n", string(k), uses[k])
		}
	}
	fmt.Fprintln(w, "# TYPE kingres_secret_push_seconds summary")
	fmt.Fprintf(w, "kingres_secret_push_seconds_sum %g\n", float64(nanos)/1e9)
	fmt.Fprintf(w, "kingres_secret_push_seconds_count %d\n", count)
}
