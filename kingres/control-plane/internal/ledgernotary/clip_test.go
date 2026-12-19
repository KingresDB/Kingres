// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// clip keeps the limit in bytes but never cuts a character in two.
func TestClipCutsOnARuneBoundary(t *testing.T) {
	s := strings.Repeat("é", 10) // 2 bytes each
	for n := 0; n <= 20; n++ {
		got := clip(s, n)
		if !utf8.ValidString(got) {
			t.Fatalf("clip(%d) is not valid UTF-8: %q", n, got)
		}
		if n < 20 && len(strings.TrimSuffix(got, "...")) > n {
			t.Fatalf("clip(%d) is longer than the limit: %q", n, got)
		}
	}
	if got := clip("abc", 5); got != "abc" {
		t.Errorf("a short string is kept: %q", got)
	}
}
