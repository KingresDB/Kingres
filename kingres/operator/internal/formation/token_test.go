// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package formation

import (
	"strings"
	"testing"
)

// The vector is shared with the chart's test (deploy/test/chart/render_test.go,
// TestSetupTokenVector), which computes it with the init container's script.
func TestSetupTokenVector(t *testing.T) {
	key := strings.Repeat("k", 48)
	const id = "rel-1.kingres-hl.db.svc"
	const want = "f16eb6f3d0e3a88f22fa0a7312f535e996a067d4308f6c108075d77cdd7f919d"
	if got := SetupToken(key, id); got != want {
		t.Fatalf("SetupToken = %s, want %s", got, want)
	}
	if got := SetupToken(key+"\n", id); got != want {
		t.Errorf("a trailing newline changes the token: %s", got)
	}
}

func TestSetupTokenIsPerServerAndPerKey(t *testing.T) {
	a := SetupToken("key-one-"+strings.Repeat("x", 40), "s-0.kingres-hl.db.svc")
	b := SetupToken("key-one-"+strings.Repeat("x", 40), "s-1.kingres-hl.db.svc")
	c := SetupToken("key-two-"+strings.Repeat("x", 40), "s-0.kingres-hl.db.svc")
	if a == b || a == c || b == c {
		t.Fatal("tokens of different servers or keys are equal")
	}
	if len(a) != 64 {
		t.Fatalf("token length %d, want 64 (kingresd keeps a file of at least 32 characters)", len(a))
	}
	// The separators matter: moving a byte from the key to the id changes the token.
	if SetupToken("ab", "c") == SetupToken("a", "bc") {
		t.Fatal("the key and the server id are not separated")
	}
}
