// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"sort"
	"testing"
)

// Retest of 0.5.1: giving a bootstrap of the map group up ends the alerts failoverBlocked (subject group:0 or of the old server) as well as the decision alerts.
func TestGivingTheMapBootstrapUpEndsItsFailoverBlockedAlerts(t *testing.T) {
	var ended []string
	alert := func(_ context.Context, kind, _, subject, _ string, raise bool) {
		if !raise {
			ended = append(ended, kind+"|"+subject)
		}
	}
	endBootstrapAlerts(context.Background(), alert, "s1")
	sort.Strings(ended)
	want := []string{"failoverBlocked|group:0", "failoverBlocked|server:s1|group:0", "failoverNeedsDecision|group:0", "failoverNeedsDecision|server:s1|group:0"}
	if len(ended) != len(want) {
		t.Fatalf("ended %v, want %v", ended, want)
	}
	for i := range want {
		if ended[i] != want[i] {
			t.Fatalf("ended %v, want %v", ended, want)
		}
	}
}
