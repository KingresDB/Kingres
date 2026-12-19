// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"fmt"
	"testing"
)

// The wrong tokens that the public setup state sees count against the same client key as those of the setup operations: an IPv6 client is one key by its /64 prefix
// (auth.AddressKey), so it cannot guess a token from ten addresses of its prefix at a time through the state of the node.
func TestSetupStateTokenGuessesAreLimitedPerPrefix(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.LoopbackOnly = false })
	tok := readToken(t, e)
	for i := 0; i < setupFailLimit; i++ {
		e.do(req{method: "GET", path: "/api/v1/setup/state", remote: fmt.Sprintf("[2001:db8:1:2::%x]:5000", i+1), header: map[string]string{"X-Setup-Token": "guess"}})
	}
	// Another address of the same /64 is held by those guesses, also on the operation that checks the token.
	w := e.do(req{method: "POST", path: "/api/v1/setup/token-check", remote: "[2001:db8:1:2::ffff]:5000", header: map[string]string{"X-Setup-Token": tok}})
	wantProblem(t, w, 429, "rate_limited")
	// Another prefix is not.
	if w := e.do(req{method: "POST", path: "/api/v1/setup/token-check", remote: "[2001:db8:9:9::1]:5000", header: map[string]string{"X-Setup-Token": tok}}); w.Code != 204 {
		t.Errorf("another prefix: %d %s", w.Code, w.Body.String())
	}
}
