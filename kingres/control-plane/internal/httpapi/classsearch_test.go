// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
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

// A refused-token count must never lock out the scraper that holds the right token: the address may be shared (a NAT,
// a proxy that is not in trusted-proxies, a bastion), and ten refused tokens from a neighbour must not stop it.
func TestMetricsGoodTokenIsServedWhileTheAddressIsBlocked(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.MetricsToken = "the-scrape-token" })
	e.initialize()
	session := e.token(auth.RoleStats)
	for i := 0; i < setupFailLimit+2; i++ {
		e.do(req{method: "GET", path: "/metrics", bearer: "guess-" + strconv.Itoa(i)})
	}
	// The address is blocked: a bad token is refused with 429 ...
	if w := e.do(req{method: "GET", path: "/metrics", bearer: "another-guess"}); w.Code != http.StatusTooManyRequests {
		t.Fatalf("a bad token while blocked: %d, want 429", w.Code)
	}
	// ... and the right scrape token, and a valid session, are served all the same (no 401, no 429).
	for _, tok := range []string{"the-scrape-token", session} {
		if w := e.do(req{method: "GET", path: "/metrics", bearer: tok}); w.Code == http.StatusUnauthorized || w.Code == http.StatusTooManyRequests {
			t.Fatalf("a valid credential while the address is blocked: %d", w.Code)
		}
	}
	// A good scrape is not counted and does not delay the next one.
	for i := 0; i < 3*setupFailLimit; i++ {
		if w := e.do(req{method: "HEAD", path: "/metrics", bearer: "the-scrape-token"}); w.Code == http.StatusTooManyRequests {
			t.Fatalf("scrape %d: 429", i)
		}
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
