// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"errors"
	"testing"
)

func TestSuperseded(t *testing.T) {
	for _, c := range []struct {
		name                       string
		newest, own, term, ownTerm int64
		anothers, proved           bool
	}{
		{"no epochs, newer term", 0, 0, 5, 4, false, true},
		{"no epochs, same term", 0, 0, 4, 4, false, false},
		{"a newer epoch, whatever the term says", 2, 1, 3, 9, false, true},
		{"a newer epoch than a directory from before the rule", 1, 0, 0, 9, false, true},
		{"the same epoch, a newer term", 2, 2, 9, 4, false, false},
		{"this server's records lag the directory", 0, 2, 9, 4, false, false},
		{"the same epoch of another server", 2, 2, 4, 4, true, true},
		{"no epoch, another server named", 0, 0, 4, 4, true, false},
	} {
		err := superseded(c.newest, c.own, c.anothers, c.term, c.ownTerm)
		if (err == nil) != c.proved || err != nil && !errors.Is(err, ErrNotFormerPrimary) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
