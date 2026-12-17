// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"net/http"
	"net/netip"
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

// /metrics is outside the guard of the operations: refused tokens are counted per client address, and the address is
// answered 429 after ten in a minute.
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

// A refused-token count must never lock out the scraper that holds the right token: the address may be shared (a NAT,
// a proxy that is not in trusted-proxies, a bastion). The right scrape token is served from a blocked address, but
// only after a delay, so that guessing from that address is slowed; a wrong token costs the cheap 429.
// served: the test server has no sampler, so a served request is a 503 "no metrics"; refused is 401 or 429.
func served(code int) bool { return code != http.StatusUnauthorized && code != http.StatusTooManyRequests }

func TestMetricsGoodTokenIsServedAfterADelayWhileTheAddressIsBlocked(t *testing.T) {
	var slept []time.Duration
	e := newEnv(t, func(d *Deps) {
		d.MetricsToken = "the-scrape-token"
		d.Sleep = func(_ context.Context, dur time.Duration) { slept = append(slept, dur) }
	})
	e.initialize()
	session := e.token(auth.RoleStats)
	// An address that is not blocked is served at once.
	if w := e.do(req{method: "GET", path: "/metrics", bearer: "the-scrape-token"}); !served(w.Code) || len(slept) != 0 {
		t.Fatalf("unblocked: %d, slept %v", w.Code, slept)
	}
	for i := 0; i < setupFailLimit+2; i++ {
		e.do(req{method: "GET", path: "/metrics", bearer: "guess-" + strconv.Itoa(i)})
	}
	// The address is blocked: a bad token is refused with 429 and costs no delay ...
	if w := e.do(req{method: "GET", path: "/metrics", bearer: "another-guess"}); w.Code != http.StatusTooManyRequests || len(slept) != 0 {
		t.Fatalf("a bad token while blocked: %d, slept %v, want 429 at once", w.Code, slept)
	}
	// ... the right scrape token is served after the fixed delay ...
	if w := e.do(req{method: "GET", path: "/metrics", bearer: "the-scrape-token"}); !served(w.Code) {
		t.Fatalf("the scrape token while blocked: %d", w.Code)
	}
	if len(slept) != 1 || slept[0] != 2*time.Second {
		t.Fatalf("delays %v, want one of 2s", slept)
	}
	// ... and a valid session is served at once.
	if w := e.do(req{method: "GET", path: "/metrics", bearer: session}); !served(w.Code) || len(slept) != 1 {
		t.Fatalf("a session while blocked: %d, slept %v", w.Code, slept)
	}
}

// At most metricsMaxWaiters requests wait out the delay; the others are answered 429.
func TestMetricsBlockedDelayHasBoundedWaiters(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		d.MetricsToken = "the-scrape-token"
		d.Sleep = func(context.Context, time.Duration) { t.Error("must not sleep when the slots are taken") }
	})
	e.initialize()
	for i := 0; i < setupFailLimit+2; i++ {
		e.do(req{method: "GET", path: "/metrics", bearer: "guess-" + strconv.Itoa(i)})
	}
	for i := 0; i < metricsMaxWaiters; i++ {
		e.srv.metricsWait <- struct{}{}
	}
	if w := e.do(req{method: "GET", path: "/metrics", bearer: "the-scrape-token"}); w.Code != http.StatusTooManyRequests {
		t.Fatalf("all slots taken: %d, want 429", w.Code)
	}
}

// A request with no Authorization header tries no token, and a failure to read the roles (the leader is not
// reachable) says nothing about the token: neither is counted.
func TestMetricsNoHeaderAndRoleReadErrorsAreNotCounted(t *testing.T) {
	trusted := true
	e := newEnv(t, func(d *Deps) {
		d.MetricsToken = "the-scrape-token"
		d.LeaderTrusted = func() bool { return trusted }
	})
	e.initialize()
	session := e.token(auth.RoleStats)
	for i := 0; i < 3*setupFailLimit; i++ {
		if w := e.do(req{method: "GET", path: "/metrics"}); w.Code != http.StatusUnauthorized {
			t.Fatalf("no header, request %d: %d, want 401", i, w.Code)
		}
	}
	if w := e.do(req{method: "GET", path: "/metrics", bearer: "one-guess"}); w.Code != http.StatusUnauthorized {
		t.Fatalf("a first bad token after many requests with no header: %d, want 401 (they were not counted)", w.Code)
	}
	trusted = false
	for i := 0; i < 3*setupFailLimit; i++ {
		if w := e.do(req{method: "GET", path: "/metrics", bearer: session}); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("a valid session while the leader is not trusted, request %d: %d, want 503", i, w.Code)
		}
	}
	trusted = true
	if w := e.do(req{method: "GET", path: "/metrics", bearer: session}); w.Code == http.StatusUnauthorized || w.Code == http.StatusTooManyRequests {
		t.Fatalf("the session after the leader is back: %d", w.Code)
	}
}

// The key of the count is the address, an IPv6 address by its /64; with trusted proxies the client behind the proxy.
func TestMetricsLimiterKeysTheAddress(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.MetricsToken = "the-scrape-token" })
	e.initialize()
	for i := 0; i < setupFailLimit+1; i++ {
		e.do(req{method: "GET", path: "/metrics", bearer: "guess-" + strconv.Itoa(i), remote: "[2001:db8:1:2::1]:4000"})
	}
	// Another address of the same /64 is blocked too, a port does not matter ...
	if w := e.do(req{method: "GET", path: "/metrics", bearer: "x", remote: "[2001:db8:1:2:ffff::9]:5555"}); w.Code != http.StatusTooManyRequests {
		t.Errorf("the same /64: %d, want 429", w.Code)
	}
	// ... another /64 and an IPv4 address are not.
	for _, remote := range []string{"[2001:db8:1:3::1]:4000", "192.0.2.7:4000"} {
		if w := e.do(req{method: "GET", path: "/metrics", bearer: "x", remote: remote}); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", remote, w.Code)
		}
	}
}

// Behind a trusted proxy the key is the client the proxy names, not the proxy: one client's refused tokens do not block
// the others; without trusted proxies the header is ignored and the proxy address is the key.
func TestMetricsLimiterKeysTheClientBehindATrustedProxy(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		d.MetricsToken = "the-scrape-token"
		d.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	})
	e.initialize()
	for i := 0; i < setupFailLimit+1; i++ {
		e.do(req{method: "GET", path: "/metrics", bearer: "guess-" + strconv.Itoa(i), remote: "10.0.0.1:4000", header: map[string]string{"X-Forwarded-For": "198.51.100.5"}})
	}
	if w := e.do(req{method: "GET", path: "/metrics", bearer: "x", remote: "10.0.0.1:4000", header: map[string]string{"X-Forwarded-For": "198.51.100.5"}}); w.Code != http.StatusTooManyRequests {
		t.Errorf("the refused client: %d, want 429", w.Code)
	}
	if w := e.do(req{method: "GET", path: "/metrics", bearer: "x", remote: "10.0.0.1:4000", header: map[string]string{"X-Forwarded-For": "198.51.100.6"}}); w.Code != http.StatusUnauthorized {
		t.Errorf("another client behind the proxy: %d, want 401", w.Code)
	}
}
