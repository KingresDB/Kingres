// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package peerclient

import (
	"testing"
	"time"
)

// The dial of a call is bounded by default: without it a host that drops packets holds the call for the kernel's
// whole connect timeout (about two minutes), and a call that is repeated three times for a quarter of an hour.
func TestTheDialHasATimeoutByDefault(t *testing.T) {
	if c := New(Config{}); c.cfg.DialTimeout != DefaultDialTimeout || DefaultDialTimeout != 5*time.Second {
		t.Fatalf("dial timeout %s, default %s", c.cfg.DialTimeout, DefaultDialTimeout)
	}
	if c := New(Config{DialTimeout: time.Second}); c.cfg.DialTimeout != time.Second {
		t.Fatalf("a set dial timeout was changed to %s", c.cfg.DialTimeout)
	}
}
