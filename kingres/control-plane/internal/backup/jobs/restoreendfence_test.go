// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
)

// A restore of a cluster sets the term of the leader back (it is in the system database). The calls that end a later
// restore must not be refused by what the servers remember of an earlier one.
func TestTheEndOfALaterRestoreIsNotFencedByAnEarlierOne(t *testing.T) {
	journal := func(at time.Time) restorestate.Journal {
		var j restorestate.Journal
		j.Mark("fence", "", at)
		return j
	}
	servers := fence.NewRegistry()
	first, second := journal(time.Unix(1_800_000_000, 0)), journal(time.Unix(1_800_003_600, 0))
	if err := servers.Check(EndFence(first, 9)); err != nil {
		t.Fatal(err)
	}
	if err := servers.Check(EndFence(second, 4)); err != nil {
		t.Fatalf("a later restore under a lower term: %v", err)
	}
	if err := servers.Check(EndFence(second, 3)); err == nil {
		t.Fatal("an overtaken leader of the same restore was not refused")
	}
}
