// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import "testing"

// The report of a server for change data capture (phase 25) is read by the leader only, like the package state.
func TestHostCdcIsLeaderOnlyAndHandled(t *testing.T) {
	if Calls["POST /host/cdc"] != LeaderOnly || !handled["POST /host/cdc"] {
		t.Fatalf("POST /host/cdc must be LeaderOnly and dispatched: %v %v", Calls["POST /host/cdc"], handled["POST /host/cdc"])
	}
}
