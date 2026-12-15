// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import "testing"

// The leader gives a server that joins the file of the archive before the server has an instance, a catalog or a leader to name (design 9.3). The call is
// therefore one a joining server accepts: under the leader-only policy it answered 503 "waits for its group lease" for ever, and the join of a server to a
// cluster with backup on failed after five minutes.
func TestBackupStatePutIsAcceptedByAJoiningServer(t *testing.T) {
	if got := Calls["POST /backup/state/put"]; got != LeaderOrJoining {
		t.Fatalf("POST /backup/state/put has policy %v, want LeaderOrJoining", got)
	}
}
