<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0063: The alerts of a server whose system database is a standby are kept in a local file store

- Status: Accepted for 0.3.1 (decision of the implementing session, in the line of design decision 3 of `ha-phase5-part2.md` and of the owner's rule to act on the recommendation; the number 0063 is a placeholder, the coordinator numbers it at merge)
- Date: 2026-12-05
- Source: [../design/ha-phase5-part2.md](../design/ha-phase5-part2.md) (decision 3 of the items to verify, and decision 15 of the open questions), the known issue in [../guide/limitations.md](../guide/limitations.md), the work log entry of 2026-12-04 on the monitor of a server with a standby home instance

## Context

Every server keeps its own alerts in `kingres_cp.alert` of the system database that its `kingresd` reaches (the primary of the map group, or else the home instance, directory 1). `GET /alerts` asks every server for the alerts of its own table and merges them with the cluster-wide id `gather.AlertID(ordinal, localId)`; an acknowledgement goes to the server whose ordinal the id carries.

After a switchover or failover of the group that the home instance served, a server that runs no primary of the map group has a standby as its only system database. PostgreSQL refuses every write there (SQLSTATE 25006). The monitor of that server (disk, memory, certificates, leases, ledger, replication, the probes of standbys, extensions, the WAL move, transfer staging, and the record of an outage) could not store anything since 0.1.0. 0.3.0 stopped the error log from repeating every round and kept at most 16 ended outages in memory; it stored no alert.

The alerts that are lost are about that very server: they are the only place where the operator learns that the disk of a server that holds standbys is full.

## Decision

1. **A small file store in the data directory of `kingresd`** (`alerts-local.json`, mode 0600, written whole through a temporary file and a rename at every change) holds the alerts of the server while its table refuses writes. It is `monitor.LocalStore`.
2. **The store follows the rules of the table.** Raise once for each kind and subject, follow severity and message, resolve an evaluated kind that has no condition, record an outage that ended as a resolved `serverDown` with its own times, acknowledge once. Only scopes of one server (`server:<id>`, with its database and aspect parts) go to it; the alerts of the cluster scope are the leader's and are never stored here.
3. **The fallback is made where the write is refused.** `ReconcileLocal` and `RecordOutageLocal` call the usual write and, only when it fails with SQLSTATE 25006 and a store exists, make the same change in the store. The monitor loop uses them with its own store; `monitor.Reconcile` (used by the certificate renewal job) uses the store set for the process (`SetLocal`). With no store, or any other error, the behaviour is the one of 0.3.0.
4. **Ids.** A local id starts at `2^31` and grows from a counter that is saved in the file, so that it never names two alerts and never meets an id of the table (an identity column). The cluster-wide id is `gather.AlertID(ordinal, localId)` as before, so the merge, the cursor, the acknowledgement forwarding and the checks of `cleanPeerAlerts` need no change.
5. **The listing shows both.** `monitor.ListAfter` merges the alerts of the table with those of the store in the order of the listing and drops the alerts of the table that the store replaces (the same kind and subject: a copy from before the demotion). `Acknowledge` sends an id of `2^31` and above to the store. REST, the console and `kingres-cli` read `GET /alerts` and `PUT /alerts/{id}/acknowledgement`, so **there is no contract change, no migration and no console or command change**.
6. **When the table is writable again** the next monitor round moves the whole store into the table in one transaction before it reconciles (`Drain`): an open alert joins the open alert of the same kind and subject (the older raise time and the acknowledgement win), a resolved one is inserted with its times. Then the file is empty. A refusal leaves the store as it is.
7. **Bounds, ordering, duplicates.** At most 200 alerts (`MaxLocalAlerts`): the oldest resolved alerts go first, an open alert is the last to go, and the drop is logged once for each spell. An open alert exists once for a kind and subject, so a repeated condition never duplicates; a round that changes nothing writes nothing. Alerts are ordered by raise time and id, as everywhere. A damaged file is kept beside it as `alerts-local.json.bad` and the store starts empty, so it never stops the monitor. A file that cannot be written leaves the alerts in memory and says so once.
8. **While the instance is down nothing can be stored** (the monitor cannot read the instance either), as before: the outage is kept in memory (at most 16) and recorded, in the store or in the table, when the instance runs again.
9. **A test hook.** The fault file has `monitorDiskUsedPercent`; the monitor then reads that disk use instead of the measured one, so that a cluster test can make a server raise a known alert. It is inert unless a fault directory is given (tests only).

### Added after the independent review

10. **The store continues the alerts of the table.** At the first round on a standby, an open alert of the table for the scope (read on the standby connection) is copied into the store with its raise time and its acknowledgement, so it is the same alert and not a new one; if its condition is gone it is resolved in the store.
11. **What the listing hides.** Only OPEN alerts of the table whose kind and subject the store holds (open or resolved) are left out, in the query itself so that a page keeps its size. Resolved alerts of the table are history and are always shown. Because the store was seeded from the table, hiding never loses information, even if drains keep failing.
12. **The drain is idempotent.** An open alert joins by the unique index; a resolved alert is inserted only when no alert of the table has the same kind, subject, raise time and clear time, so a drain that runs again after a crash between the commit and the emptying of the file adds nothing (no migration).
13. **The file.** The temporary file is flushed to disk before the rename. A file is damaged (set aside as `alerts-local.json.bad-<UTC time>`, the rename error logged, the store starts empty) when a json error, an id below 2^31, a repeated id, a counter that is not past every id, or an alert without kind or raise time is found.
14. **Acknowledging an alert of the table while the database is a standby** answers 503 with `Retry-After` (the alert is replaced in the listing by the store's copy, which has its own id).

### Limits stated

- **Local ids change at the drain.** An alert has a local id (from 2^31) while it is in the store and the id of the table after the drain; a page cursor or an id held by a client across the drain can name nothing afterwards (acknowledge answers 404 for the old id; the next listing shows the new id).
- **One-response race.** A listing is made of a read of the table and a read of the store that are not one snapshot, so while a drain is running one response can show an alert twice or not at all; the next response is right.
- **Which scopes use the store.** The monitor round (its checks, probes and outages) and the certificate renewal job, for the scope of this server only. Not the leader's alerts of other servers or of the cluster, and not alerts raised by tasks (failover, standby bootstrap, upgrade); those run where the system database is writable.
- **Upgrade preflight.** The counts of the preflight (`upgradebackend/catalog.go`: critical alerts, `leaseLost`) read the table of the leader. The leader runs the map group primary, so its table is writable and its own alerts are in it; the local alerts of another server live in a file on that server, and including them would need a call to every server for a number that the preflight already checks in other ways (the lease and replication checks of each group). They are therefore not counted; this is a known gap, not a safety rule that depends on them.
## Consequences

- A server whose home instance is a standby stores, shows and resolves its alerts; the known issue "since 0.1.0" is closed in 0.3.1.
- The alerts of such a server are read through `GET /alerts` as long as its `kingresd` reads its system database; while the home instance is down the server's alerts are not listed (as before, for the table).
- A write of an alert outside the monitor and the renewal job (the standby bootstrap and the leader's own alerts) is not changed; those run where the system database is writable or have their own handling (decision 15 of `ha-phase5-part2.md`).
- Alerts are copied into the table when it becomes writable, which is one transaction of at most 200 rows.

## Alternatives considered

- **Route the write to the leader over the internal API.** Rejected: it needs the leader to be reachable at the moment of the alert, which is exactly when the alert matters (a partition, a failover in progress), so it needs its own buffer, retry and bound; the alert would then live in the leader's table with the leader's ordinal, away from the server that raised it, and the acknowledgement path, which finds the holder from the id, would point to the wrong server; and it adds an internal operation with its authorisation to review.
- **Write into the table of the home instance anyway.** Not possible: it is a standby; and the only writable system database on such a server is a copy of another server's, where the alerts would show in the wrong store (the reason 0.3.0 did not do it).
- **Keep the alerts in memory only.** Rejected: an alert about a full disk is lost with a restart of `kingresd`, which is the usual reaction to it.
- **A table in a writable database of the server (for example `postgres` on a primary).** Rejected: the server may have no primary at all, and a second schema for alerts is a second migration path.
