// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package problem

import "testing"

// The codes of contract 0.36.0 (phase 8, atomic visibility; not released) are in the ProblemCode enum with their status.
func TestAtomicVisibilityCodes(t *testing.T) {
	for _, tc := range []struct {
		c      Code
		want   string
		status int
	}{
		{AVVersionUnsupported, "av_version_unsupported", 422},
		{AVNodeUnreachable, "av_node_unreachable", 409},
		{AVClusterNotReady, "av_cluster_not_ready", 409},
		{AVSettingsDiffer, "av_settings_differ", 409},
		{AVWindowAction, "av_window_action", 409},
		{AVOverrunRecent, "av_overrun_recent", 409},
		{AVPreparedTooOld, "av_prepared_too_old", 409},
		{AVInvalidTransition, "av_invalid_transition", 409},
		{AVAckTimeout, "av_ack_timeout", 409},
	} {
		p := New(tc.c, "d")
		if string(p.Code) != tc.want || p.Status != tc.status || p.Title == "" || p.Type != "https://kingresdb.dev/problems/"+slug(tc.want) {
			t.Errorf("%s: %+v", tc.want, p)
		}
	}
}
