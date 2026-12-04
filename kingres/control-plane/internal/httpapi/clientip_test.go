// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"
	"net/netip"
	"testing"
)

func serverWithProxies(nets ...string) *Server {
	s := &Server{}
	for _, n := range nets {
		s.deps.TrustedProxies = append(s.deps.TrustedProxies, netip.MustParsePrefix(n))
	}
	return s
}

func xffReq(remote string, xff ...string) *http.Request {
	r, _ := http.NewRequest("GET", "/", nil)
	r.RemoteAddr = remote
	for _, v := range xff {
		r.Header.Add("X-Forwarded-For", v)
	}
	return r
}

// The unit tests of K21-C10: the right-most untrusted entry, a missing header, a
// listed peer with a forged left part, IPv6 and a malformed entry.
func TestClientIP(t *testing.T) {
	proxies := serverWithProxies("10.42.0.0/16", "fd00::/8")
	cases := []struct {
		name string
		s    *Server
		r    *http.Request
		want string
	}{
		{"no proxies configured: the header is never believed", serverWithProxies(), xffReq("10.42.0.5:1234", "203.0.113.7"), "10.42.0.5"},
		{"a peer that is not listed: the header is ignored", proxies, xffReq("198.51.100.9:1", "203.0.113.7"), "198.51.100.9"},
		{"a listed peer and one entry", proxies, xffReq("10.42.0.5:1", "203.0.113.7"), "203.0.113.7"},
		{"a listed peer and no header", proxies, xffReq("10.42.0.5:1"), "10.42.0.5"},
		{"the right-most entry that is not a proxy", proxies, xffReq("10.42.0.5:1", "203.0.113.7, 10.42.1.1"), "203.0.113.7"},
		{"a forged left part is not believed", proxies, xffReq("10.42.0.5:1", "1.2.3.4, 203.0.113.7"), "203.0.113.7"},
		{"a forged left part behind two proxies", proxies, xffReq("10.42.0.5:1", "1.2.3.4, 203.0.113.7, 10.42.9.9"), "203.0.113.7"},
		{"several header lines are one list", proxies, xffReq("10.42.0.5:1", "1.2.3.4", "203.0.113.7"), "203.0.113.7"},
		{"every entry is a proxy: the peer", proxies, xffReq("10.42.0.5:1", "10.42.7.7, 10.42.8.8"), "10.42.0.5"},
		{"a malformed entry that has to be read: the peer", proxies, xffReq("10.42.0.5:1", "203.0.113.7, not-an-address"), "10.42.0.5"},
		{"a malformed entry to the left of the first untrusted one is not read", proxies, xffReq("10.42.0.5:1", "garbage, 203.0.113.7"), "203.0.113.7"},
		{"an empty header", proxies, xffReq("10.42.0.5:1", " , "), "10.42.0.5"},
		{"IPv6 client behind a listed proxy", proxies, xffReq("10.42.0.5:1", "2001:db8::1"), "2001:db8::1"},
		{"IPv6 proxy and an IPv4 client", proxies, xffReq("[fd00::5]:1", "203.0.113.7"), "203.0.113.7"},
		{"bracketed IPv6 entry", proxies, xffReq("10.42.0.5:1", "[2001:db8::1]"), "2001:db8::1"},
		{"an IPv4 address in IPv6 form is the IPv4 address", proxies, xffReq("[::ffff:10.42.0.5]:1", "::ffff:203.0.113.7"), "203.0.113.7"},
		{"a peer without a port", proxies, xffReq("10.42.0.5", "203.0.113.7"), "203.0.113.7"},
		{"a peer that is not an address", proxies, xffReq("forwarded:0", "203.0.113.7"), "forwarded"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.s.clientIP(c.r); got != c.want {
				t.Errorf("clientIP = %q, want %q", got, c.want)
			}
		})
	}
}

// The loopback-only guard of the setup judges the TCP peer, not the forwarded address: a trusted
// proxy that passes on "127.0.0.1" (one that does not append its own view) does not make a request
// local (N-L7).
func TestLoopbackGuardUsesTheTCPPeerNotTheForwardedAddress(t *testing.T) {
	s := serverWithProxies("10.42.0.0/16")
	s.deps.LoopbackOnly = true
	r := xffReq("10.42.0.5:1234", "127.0.0.1")
	c := &call{ip: s.clientIP(r)}
	if c.ip != "127.0.0.1" {
		t.Fatalf("setup: clientIP %s", c.ip)
	}
	if s.setupAudience(c, r) {
		t.Errorf("a forwarded 127.0.0.1 opened the loopback-only setup")
	}
	if !s.setupAudience(&call{ip: "127.0.0.1"}, xffReq("127.0.0.1:5555")) {
		t.Errorf("a real loopback peer was refused")
	}
}
