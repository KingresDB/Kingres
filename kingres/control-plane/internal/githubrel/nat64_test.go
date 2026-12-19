// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package githubrel

import "testing"

// The local-use NAT64 prefix carries an IPv4 address like the well-known one does, and is not a public address.
func TestTheLocalUseNAT64PrefixIsNotPublic(t *testing.T) {
	for _, a := range []string{"[64:ff9b::a00:1]:443", "[64:ff9b:1::a00:1]:443", "[64:ff9b:1:ffff::1]:443"} {
		if err := CheckAddress(a); err == nil {
			t.Errorf("%s was accepted", a)
		}
	}
	if err := CheckAddress("[2606:50c0:8000::153]:443"); err != nil {
		t.Errorf("a public address was refused: %v", err)
	}
}
