// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"
	"net/netip"
	"strings"
)

// clientIP is the address of the client of a request: the peer of the TCP
// connection, except when that peer is inside a trusted proxy network (setting
// trusted-proxies, K21-C10, only on Kubernetes). Then it is the right-most entry of
// X-Forwarded-For that is not itself inside a trusted network: the proxy appends
// the address it saw, so the right-most entry that no trusted proxy vouched for is
// the first one that is the client. The header is ignored when the peer is not
// trusted, when it is missing, and when any entry that has to be read is not an
// address (the peer is used then: a header that cannot be understood is not
// believed). Every limit, the audit log, the session and the lock-out check use
// this one function.
func (s *Server) clientIP(r *http.Request) string {
	peer := peerIP(r)
	if len(s.deps.TrustedProxies) == 0 {
		return peer
	}
	pa, err := netip.ParseAddr(peer)
	if err != nil || !inAny(s.deps.TrustedProxies, pa.Unmap()) {
		return peer
	}
	var entries []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, e := range strings.Split(v, ",") {
			if e = strings.TrimSpace(e); e != "" {
				entries = append(entries, e)
			}
		}
	}
	for i := len(entries) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.Trim(entries[i], "[]"))
		if err != nil {
			return peer
		}
		a = a.Unmap()
		if !inAny(s.deps.TrustedProxies, a) {
			return a.String()
		}
	}
	return peer
}

func inAny(nets []netip.Prefix, a netip.Addr) bool {
	for _, n := range nets {
		if n.Contains(a) {
			return true
		}
	}
	return false
}
