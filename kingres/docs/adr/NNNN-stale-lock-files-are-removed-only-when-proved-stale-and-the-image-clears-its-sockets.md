<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR NNNN: Stale lock files are removed only when proved stale, and the image clears its sockets

- Status: Proposed (the number is given at the merge)
- Date: 2026-12-06
- Source: [issue 65](https://github.com/KingresDB/Kingres/issues/65); `control-plane/internal/instance/stalelock.go`; the work log of 2026-12-06

## Context

PostgreSQL's `CreateLockFile` (`src/backend/utils/init/miscinit.c`) is used for the lock of the data directory (`postmaster.pid`) and of every Unix socket (`.s.PGSQL.<port>.lock`). When the file exists it reads the process id and refuses to start if `kill(pid, 0)` succeeds (or fails with an error other than ESRCH and EPERM), unless the id is the postmaster's own, its parent's or its grandparent's. Only when the process is dead does it go on (for the data directory it then also checks that the shared memory of the old postmaster is not in use) and remove the file. Nothing asks whether the live process is a postmaster, of which data directory, or whether it is older than the file.

Where process ids start again (a container restart: a new PID namespace, the volume stays; a reboot, where `/var/lib` stays) the id in a lock file that a hard stop left behind can belong to any new process, and the instance never starts (issue 65: id 48 was a PostgreSQL logger process of the new life). The data-directory lock has the same exposure, and is worse: `pg_ctl status`, which `Manager.Running` used, asks the same `kill(pid, 0)`, so an instance was taken for running and `Start` returned success without starting anything.

How 0.3.0 places the files: the Debian package and the RPMs set `socket-dir` to `/run/kingres` (`RuntimeDirectory=kingres`, preserved over a restart of the unit), which a reboot empties, so only `postmaster.pid` is exposed there; the image and the Helm chart use the default `<data-dir>/run`, on the volume, so both files are.

## Decision

1. **`kingresd` removes a stale lock itself, and only on proof** (`stalelock.go`). Before it starts an instance, and in `Running` before it believes `pg_ctl status`, it reads `postmaster.pid` and the `.s.PGSQL.*.lock` files of the instance. A file is a complete lock when its first three lines are a process id above 1, an absolute data directory and a start time. For a complete lock whose process is alive it removes the file only if one of these holds: the process is a zombie; it started later than the postmaster of the lock (the start time of the file's third line, or the modification time if that is earlier, plus 3 seconds; the start time of the process comes from `/proc/<pid>/stat` and the boot time); its command line names no PostgreSQL; its working directory is known and is not the data directory the lock names. Anything else is left to PostgreSQL: a dead process (PostgreSQL checks the shared memory), a live postmaster, an incomplete file, a system without `/proc`. The file is read again just before the removal and must be unchanged. Each removal is a warning in the log with the reason.
2. **The image removes the sockets and their locks when it starts** (`entrypoint.sh`): the entry point runs in a new PID namespace, where nothing of an earlier life can run, and the files are runtime files. `postmaster.pid` is left to point 1.
3. **No change of the socket directory.** Moving the default `socket-dir` of the image to a directory outside the volume (`/run/kingres`) is not done in 0.3.1.
4. **The health of the cluster looks at the instances** (the same issue): the overall status tries a connection to the active primary of every group, and a primary that does not answer makes the cluster `degraded`, or `critical` when its group holds buckets or is the map group (`pgstore/primaryprobe.go`). The contract is unchanged.

## Consequences

- A hard stop of a container or a host no longer needs a manual step. The lock of a live postmaster, of this or another data directory, is never touched, so a second instance on the same socket is still refused by PostgreSQL.
- `Running` reads one file and `/proc` more when the answer would be "running"; nothing when it is not.
- On a system without `/proc` the check proves nothing and removes nothing; the manual recovery in the guide still applies.
- A start time of a process is known to a second. The margin of 3 seconds is the price: a process that started within 3 seconds after a lock was written is not proved a stranger by its time; the other proofs (zombie, program, directory) can still prove it.
- The overview makes one short connection per group primary at most every 3 seconds.

## Alternatives considered

- **Only an ephemeral socket directory** (`/run/kingres` in the image, an `emptyDir` in the chart, as the packages have). It fixes the socket lock but not `postmaster.pid`, which is in the data directory and cannot move; the image and the chart run with a read-only root file system, so each would need a tmpfs or an `emptyDir` and a migration of `unix_socket_directories` in the managed configuration of every existing instance, which is more than a patch release should carry. Possible later, with this ADR's check as the second layer.
- **Remove `postmaster.pid` whenever the instance is not running.** It would throw away the check that stops two postmasters on one directory when `pg_ctl status` is wrong the other way; not chosen.
- **A patch to `CreateLockFile`.** Excluded by the rule that the core is not patched for this.
