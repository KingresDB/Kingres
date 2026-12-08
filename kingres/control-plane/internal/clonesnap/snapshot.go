// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap

import (
	"fmt"
	"sort"
)

// The limits of the snapshots of a database (design 12.4), as pure functions so that each is a row of a table test.

// CodeSnapshotLimit is the problem code of a limit that is reached (17.3).
const CodeSnapshotLimit = "snapshot_limit"

// CheckSnapshotCount is the count limit: a database that holds max snapshots (every state but failed) takes no more.
func CheckSnapshotCount(held, max int) *Note {
	if held >= max {
		return &Note{Code: CodeSnapshotLimit, Detail: fmt.Sprintf("the database holds %d snapshots and databaseSnapshots.maxPerDatabase is %d: delete one first", held, max)}
	}
	return nil
}

// CheckSnapshotShare is the share limit: on each instance of the plan, what the snapshots of every database of this group already hold plus the new snapshot (the size of
// the source on that instance, the worst case: where blocks are shared the share grows as the live database is written) must stay within percent of the file system of
// the instance. held is the bytes that the snapshots hold per group; an instance whose file system size is not known is not checked.
func CheckSnapshotShare(p Plan, held map[int32]int64, percent int) *Note {
	var worst *Note
	var worstOver int64
	for _, s := range p.Servers {
		for _, i := range s.Instances {
			if i.DataDirTotalBytes <= 0 {
				continue
			}
			limit := i.DataDirTotalBytes / 100 * int64(percent)
			used := held[i.GroupID] + i.DatabaseBytes
			if over := used - limit; over > 0 && over > worstOver {
				worstOver = over
				worst = &Note{Code: CodeSnapshotLimit, ServerID: s.ServerID, InstanceID: i.InstanceID,
					Detail: fmt.Sprintf("snapshots would hold %d bytes of the %d bytes of the file system of instance %d on server %s, more than databaseSnapshots.maxBytesPercent (%d percent): delete a snapshot first", used, i.DataDirTotalBytes, i.InstanceID, s.ServerID, percent)}
			}
		}
	}
	return worst
}

// SnapshotSpaceHigh says whether the snapshots of a group hold at least 80 percent of the share (the alert snapshotSpaceHigh, 22).
func SnapshotSpaceHigh(total, held int64, percent int) bool {
	if total <= 0 || percent <= 0 {
		return false
	}
	limit := total / 100 * int64(percent)
	return limit > 0 && held*100 >= limit*80
}

// SnapshotCanGoBack is what a list says of going back (13.2): the checks that are made on the row and on the topology. The checks that need the live database (the
// settings, the ledger, the slots) are the ones of the plan of the going back.
func SnapshotCanGoBack(state string, stored, now Fingerprint) (ok bool, because []string) {
	because = []string{}
	if state != SnapshotReady {
		because = append(because, "snapshot_not_ready")
	}
	if len(stored.Nodes) > 0 {
		if len(stored.Stored().Diff(now.Stored(), false)) > 0 {
			because = append(because, "topology_changed")
		}
	}
	sort.Strings(because)
	return len(because) == 0, because
}
