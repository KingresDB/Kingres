// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
)

// The catalogue of backup and restore is in the leader's system database: every operation of the tag is answered by the leader, a new one too.
func TestEveryBackupOperationIsAnsweredByTheLeader(t *testing.T) {
	n := 0
	for _, op := range contract.Operations() {
		if op.Tag != "Backup" {
			continue
		}
		n++
		if !forwardsToLeader(op) {
			t.Errorf("%s is answered by the server that was asked, whose system database does not have the records", op.ID)
		}
	}
	if n == 0 {
		t.Fatal("no operation has the tag Backup")
	}
}
