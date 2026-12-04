// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task

import "testing"

// Every code of the class KX is an exclusion code (a refusal of the system database is a 409, never a 500); nothing else is.
func TestIsExclusionCodeAcceptsTheWholeClass(t *testing.T) {
	for _, c := range []string{"KX001", "KX005", "KX009", "KX010", "KX012", "KX021", "KX029"} {
		if !IsExclusionCode(c) {
			t.Errorf("%s is not accepted", c)
		}
	}
	for _, c := range []string{"", "KX", "KX00", "KX0012", "KX-P20-A", "KE001", "23505", "kx001", "KX00a", "KX000"} {
		if IsExclusionCode(c) {
			t.Errorf("%q is accepted", c)
		}
	}
}
