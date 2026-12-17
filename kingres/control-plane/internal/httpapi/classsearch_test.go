// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
)

// Class search of 2026-11-14 (CP-02 leftovers): the metrics scrape decided a
// role's privilege from the cached session. A role that lost its cluster
// roles, or was dropped, must lose the scrape right too.
func TestMetricsScrapeFollowsTheCurrentStateOfTheRole(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(e *env)
	}{
		{"loses every cluster role", func(e *env) { e.setUser("alice", &fakeUser{"s3cret", nil}) }},
		{"dropped", func(e *env) { e.setUser("alice", nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.initialize()
			tok := loginToken(t, e, "alice", "s3cret")
			if w := e.do(req{method: "GET", path: "/metrics", bearer: tok}); w.Code == http.StatusUnauthorized {
				t.Fatalf("before the change the scrape is refused: %d", w.Code)
			}
			tc.change(e)
			e.clock.Advance(auth.DefaultRevalidateTTL + time.Second)
			if w := e.do(req{method: "GET", path: "/metrics", bearer: tok}); w.Code != http.StatusUnauthorized {
				t.Fatalf("after the change the scrape still works: %d", w.Code)
			}
		})
	}
}

// /metrics is outside the guard of the operations: refused tokens are counted per client address, so that a weak
// scrape token cannot be guessed at the speed of the network.
func TestMetricsRefusedTokensAreLimited(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.MetricsToken = "the-scrape-token" })
	e.initialize()
	last := 0
	for i := 0; i < setupFailLimit+2; i++ {
		last = e.do(req{method: "GET", path: "/metrics", bearer: "guess-" + strconv.Itoa(i)}).Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("after %d refused tokens: %d, want 429", setupFailLimit+2, last)
	}
	e.clock.Advance(2 * time.Minute)
	if w := e.do(req{method: "GET", path: "/metrics", bearer: "the-scrape-token"}); w.Code == http.StatusUnauthorized || w.Code == http.StatusTooManyRequests {
		t.Fatalf("the right token after the window: %d", w.Code)
	}
}
