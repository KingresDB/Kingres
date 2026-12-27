// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import "testing"

// A server of the official image, or a pod of Kubernetes, shows itself where there is no upgrade service; a server from packages does not.
func TestImageServer(t *testing.T) {
	if got := imageServer("s1", "0.6.0", "none", false); got != nil {
		t.Errorf("packages: %+v", got)
	}
	for _, c := range []struct {
		orchestrator string
		official     bool
	}{{"none", true}, {"kubernetes", false}} {
		got := imageServer("s1", "0.6.0", c.orchestrator, c.official)
		if got == nil || got.ServerID != "s1" || got.Version != "0.6.0" || !got.FromImage || got.Orchestrator != c.orchestrator || got.Packages == nil {
			t.Errorf("%+v: %+v", c, got)
		}
	}
}
