// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import "sync"

// The files of the access rules are written by several parts of kingresd at once (the rules that an administrator pushes, the switch-on of backup, the hold of a switchover,
// the copy of the rules to a standby, the check of the build at a start, the turn of the ldap rules into reject rules). Two locks keep them apart:
//
//   - the lock of a path (pathLock) is held by writeAtomic from the removal of an old temporary file to the rename, and by the removal of stale temporary files: the
//     temporary file has one name, so a second writer, or a removal of "stale" temporary files, would take the file of the first away between its creation and its rename
//     (found as "rename pg_hba.conf.tmp: no such file or directory" in the switch-on of backup on a standby);
//   - the lock of the rules of an instance directory (hbaLock) is held over a whole read, change and write of the rules, so that one change does not overwrite another.
//
// hbaLock is always taken before pathLock, never the other way round.
var (
	pathLocks sync.Map // path -> *sync.Mutex
	hbaLocks  sync.Map // data directory -> *sync.Mutex
)

func lockOf(m *sync.Map, key string) func() {
	v, _ := m.LoadOrStore(key, new(sync.Mutex))
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// pathLock locks the writes of one file.
func pathLock(path string) func() { return lockOf(&pathLocks, path) }

// hbaLock locks the changes of the access rules of the instance directory data.
func hbaLock(data string) func() { return lockOf(&hbaLocks, data) }
