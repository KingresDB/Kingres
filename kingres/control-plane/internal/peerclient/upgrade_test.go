// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package peerclient

import "testing"

// The calls that wait for the helper of a server are the ones that use the client without a time limit of its own; the status read and every other call keep the limit.
func TestOnlyTheCallsThatWaitForTheHelperAreLong(t *testing.T) {
	for path, want := range map[string]bool{
		"/upgrade/verify": true, "/upgrade/install": true, "/upgrade/status?key=k": false, "/upgrade/status": false,
		"/upgrade/keys": false, "/heartbeat": false, "/upgrade/verify/x": false,
	} {
		if got := isLong(path); got != want {
			t.Errorf("%s: long %v, want %v", path, got, want)
		}
	}
}
