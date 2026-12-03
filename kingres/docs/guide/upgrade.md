<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Upgrading

Three things change when you upgrade: the package (the programs, including `kingresd` and the console), the extensions in each database (SQL objects), and the cluster's own state in the system database. The package does the first and the third by itself. The second you do by hand.

Before you begin: back up ([operator-guide.md](operator-guide.md), section 7), and read the release notes and the [CHANGELOG](../../CHANGELOG.md) for the version. The first release was 0.1.0, and 0.1.1, 0.2.0, 0.2.1 and 0.2.2 followed: the paths below are the ones the code and the tests support for the steps between versions, including 0.1.x to 0.2.0 (see the `[0.2.0]` section "Upgrade" of the CHANGELOG) and [0.2.0 to 0.2.1](#from-020-to-021), [0.2.1 to 0.2.2](#from-021-to-022) and [0.2.2 to 0.2.3](#from-022-to-023).

## From 0.2.2 to 0.2.3

0.2.3 is a patch release: no extension has a new version (`kingres_shard` stays at 0.10; the fix is in its C library only), the REST contract is the same as in 0.2.2 (0.37.0), there is no new migration, and nothing has to be done by hand in a database. What the release changes is in the `[0.2.3]` section of the [CHANGELOG](../../CHANGELOG.md).

1. **Upgrade by package or by image, one server at a time.** Replace the package (or the image) of the same major on each server and wait for it to come back (Servers page) before the next one, as in "The package" below. A rolling upgrade is allowed: servers of 0.2.2 and of 0.2.3 work together while it lasts, and the alert `versionMismatch` shows the progress.
2. **Add a server, and rely on the failover fix, only after the leader runs 0.2.3.** The fix of the failure of adding a server after a failover (`KS001`) is in the session that the leader opens to the new server, so it takes effect when the leader runs 0.2.3. The separate polling loop for failover tasks (an orphaned failover no longer waits behind a long task) also runs on the leader of the manager, so it too takes effect when the leader runs 0.2.3.
3. **There is no rollback.** Back up first ([operator-guide.md](operator-guide.md), section 7).

When the last server runs 0.2.3, check the alert list (the Alerts page or `GET /api/v1/alerts`) and see that `versionMismatch` is gone.

## From 0.2.1 to 0.2.2

0.2.2 is a patch release: no extension has a new version, the REST contract is the same as in 0.2.1 (0.37.0), there is no new migration, and nothing has to be done by hand in a database. What the release changes is in the `[0.2.2]` section of the [CHANGELOG](../../CHANGELOG.md).

1. **Upgrade by package or by image, one server at a time.** Replace the package (or the image) of the same major on each server and wait for it to come back (Servers page) before the next one, as in "The package" below. A rolling upgrade is allowed: servers of 0.2.1 and of 0.2.2 work together while it lasts, and the alert `versionMismatch` shows the progress.
2. **The failover of a vanished server is fixed on the leader.** The automatic failover of a server whose host drops every packet now starts on time and does not wait for an operator (see the CHANGELOG). The tasks of a failover run on the leader of the cluster, so the fix is in force when the leader runs 0.2.2; during the rolling upgrade a server that is still on 0.2.1 gives up a connection that is not made only after the connect timeout of the system, so upgrade the servers one at a time without delay. Nothing is to be configured. In a cluster of two servers a vanished server still pauses the failover for an operator.
3. **There is no rollback.** Back up first ([operator-guide.md](operator-guide.md), section 7).

When the last server runs 0.2.2, check the alert list (the Alerts page or `GET /api/v1/alerts`) and see that `versionMismatch` is gone.

## From 0.2.0 to 0.2.1

0.2.1 is a patch release: no extension has a new version, the REST contract is additive, and nothing has to be done by hand in a database. What the release changes is in the `[0.2.1]` section of the [CHANGELOG](../../CHANGELOG.md).

1. **Upgrade by package or by image, one server at a time.** Replace the package (or the image) of the same major on each server and wait for it to come back (Servers page) before the next one, as in "The package" below. A rolling upgrade is allowed: servers of 0.2.0 and of 0.2.1 work together while it lasts, and the alert `versionMismatch` shows the progress. The system database migration 0047 (the checks of a ledger verification and the audit of the publication) is applied by the control plane.
2. **Send no change of the preload list until every server runs 0.2.1.** A change of the list (`PUT /api/v1/cluster/preload`, the Preload page, the switch-on of pgaudit or pg_cron) is decided by the leader of the cluster; a request sent to another server is forwarded to it. While the leader runs 0.2.1 and another server still runs 0.2.0, the change is refused with 409 `server_requirement_missing` ("finish the upgrade of every server first"), and a task that was already started fails at its first step with that code, before anything is written or restarted. While the leader itself still runs 0.2.0 there is no such check: the change is accepted and runs as in 0.2.0, with its known issue (a standby copied meanwhile can keep the old list). So send the change only after every server is upgraded.
3. **pg_cron is bundled again, and it is off.** 0.2.0 shipped without it. The package and the image of 0.2.1 carry it (with pgvector and pgaudit), and it does nothing until you switch it on with the steps of the operator guide, chapter 15: its library goes into the preload list with a restart, its three cluster-level settings (`cron.use_background_workers`, `cron.max_running_jobs`, `cron.database_name`) are set with a second restart, and it is then switched on in the one user database that `cron.database_name` names (sharding on, not `postgres` or a system database, no drop task; every other database is refused). The upgrade changes no setting, starts no job and adds nothing to the preload list.
4. **The contract is additive, 0.35.0 to 0.37.0.** New: the checks of a ledger verification (`anchors`) and the audit of the publication (0.36.0), `resumeTask` for a paused preload task and the `instances` of a server in the preload list (0.37.0). A client or a script written for 0.35.0 keeps working; use the console and `kingres-cli` of the same package as `kingresd`.
5. **Roles that 0.2.0 broke are not healed automatically.** A role that was made an administrator under 0.2.0 and later lost `kingres_admin` has no administration grant, and 0.2.1 does not change it: `kingresd` gives the grant back only for a role it took it from itself. For such a role a superuser runs the SQL of the operator guide, chapter 1 ("Giving the administration grant back to a role"), after the check that the guide shows.
6. **There is no rollback.** Back up first ([operator-guide.md](operator-guide.md), section 7).

When the last server runs 0.2.1, check the alert list (the Alerts page or `GET /api/v1/alerts`) and see that `versionMismatch` is gone, and run `SELECT * FROM kingres.check_cluster()` on the map group primary. If the preload list was changed under 0.2.0 while a standby was being copied, the standby can still have the old list: `GET /api/v1/cluster/preload` shows it (`differs`), and sending the list again with `restart` true repairs it.

## What cannot be done

- **Between PostgreSQL majors.** There is no procedure to move a cluster from 18 to 19 or back. The package refuses it: its `preinst` script stops before anything is unpacked when the other major is installed (or removed without purge), or when a data directory of the other major exists. The sharding extension refuses a node of another major. To go from 18 to 19, build a new cluster of 19 servers and move the data (the extension README, "Requirements and installation"). Do not leave nodes of two majors running side by side except for the short time of an upgrade of the whole cluster that has stopped the traffic. A rolling in-place upgrade and a standby of another major (impossible with physical replication) are not supported.
- **Downgrade and rollback.** There is no rollback of a package upgrade or of an `ALTER EXTENSION ... UPDATE`. Restore from a backup.

## The package

```
sudo apt install ./kingres_<new version>+pg<same major>-<revision>_amd64.deb
```

- Your changes to `/etc/kingres/kingresd.json` and `kingresd.env` are kept (conffiles). Data in `/var/lib/kingres` is untouched.
- The upgrade restarts the service, and with it the database: new server programs must not run under old processes. Upgrade one server at a time, and wait for it to come back (Servers page) before the next. A server of the new version next to servers of the old one raises the alert `versionMismatch` until the last one is upgraded; treat that as the progress of an upgrade, and finish it before you do anything else (no rebalance, no failover drill, no change of tables). In particular make no planned switchover and no restore of preferred primaries while the versions are mixed: a server of the older version does not honour the request to read the proof of a stop alone, and a repeated read can then release a lease that the switchover just took; the leader logs the warning "failover: the server of the old primary did not honour the request for the proof alone" when it happens; search the log for it.
- A package upgrade was tested for a revision bump of the same version (`+pg18-1` to `+pg18-2`). Upgrades between different KingresDB versions are exercised by the extension tests and the cluster tests, not by the package tests.
- Nothing in the package updates the extensions of your databases. Do that next. Phase 19 plans an upgrade of the whole cluster from the console ([../architecture.md](../architecture.md#phase-19-upgrade-of-a-cluster-from-the-console-added-2026-11-29)); until it is built the procedure below is manual.

## The extensions: `ALTER EXTENSION ... UPDATE`

A database keeps the SQL objects of the version it was created with. After the new library is loaded, update each database that uses the extension, on **every server**, with a superuser. The paths that exist:

| Extension | Default version of this release | Update paths | Notes |
|---|---|---|---|
| `kingres_shard` | 0.10 | 0.1 to 0.2 to 0.3 to 0.4 to 0.5 to 0.6 to 0.7 to 0.8 to 0.9 to 0.10, one `ALTER EXTENSION kingres_shard UPDATE` takes any of them to 0.10 | See the order below |
| `kingres_ledger` | 0.3 | 0.1 to 0.2, 0.2 to 0.3, and 0.1 to 0.3 in one step | See the note below |
| `kingres_columnar` | 0.2 | 0.1 to 0.2 | Update it before `kingres_timepart` converts an indexed partition |
| `kingres_timepart` | 0.4 | 0.1 to 0.2, 0.2 to 0.3, 0.3 to 0.4; one `ALTER EXTENSION kingres_timepart UPDATE` takes any of them to 0.4 | 0.4 honours the feature locks of extension management (`KE007`); 0.2 adds the conversion of old partitions to columnar storage; 0.3 adds policies on user-partitioned distributed tables, which need `kingres_shard` 0.9 |
| `kingres_sketch` | 1.0 | none (one version) | |

`kingres_shard` 0.8 is phases 10 and 11 (splitting a bucket, weights, plans by disk size, distributed schemas); 0.9 adds columnar tables, the refusal of ledger tables by `create_distributed_table`, approximate `count(DISTINCT)`, and schemas in the rebalance plan and in `check_cluster`. Repartitioned joins and `MERGE` on distributed tables add no SQL object. The version check of a bucket move asks for 0.9 on every active primary.

```
ALTER EXTENSION kingres_shard UPDATE;      -- in each database, on each server
```

**`kingres_shard`: the order matters.** A node whose library is new and whose SQL objects are not yet updated cannot answer the helper functions that the other nodes call; the library says so ("runs an older version of the kingres_shard SQL objects"). Distributed scans and fan-out writes of the whole cluster fail from the moment a node restarts with the new library until every node has run `ALTER EXTENSION kingres_shard UPDATE`; single-key reads and writes keep working. So:

1. Install the new package on every server, one after the other (each restarts).
2. Run `ALTER EXTENSION kingres_shard UPDATE` on every node, at once and soon after.
3. Do not start a bucket move before that is done: a move refuses unless every active primary reports the current extension version, and names the node that does not.

Until a node has been updated, `create_distributed_table` and `create_reference_table` refuse with "the kingres_shard objects of this database are older than the library". A statement that was pushed down can fail with `KS001` while versions differ; the client repeats it after the upgrade has reached every node. Nodes of the previous protocol and of the new one do not cooperate on the fragments that phase 2b sends: while the cluster is mixed, set `kingres_shard.enable_pushdown`, `enable_bulk_routing` and `enable_copy_routing` to `off`, and set them back to `on` when the last node is upgraded. The extension README ("Requirements and installation") has the full text.

**`kingres_ledger`.** After the library is new and before `ALTER EXTENSION kingres_ledger UPDATE` has run, the capture trigger keeps working and your applications keep working, but the block builder does not, and the ledger is not written until the update has run. Update soon. The console can do it for you: the Ledger page, or `POST /api/v1/databases/{db}/ledger/upgrade` (task `ledger.upgrade`, every server). Client keys and signature policies need 0.3 in every group.

**`kingres_columnar` and `kingres_timepart`.** Install the new library, then `ALTER EXTENSION kingres_columnar UPDATE`. `kingresd` preloads `kingres_columnar` (an instance made by an earlier package gets the new list when `kingresd` starts), but the list takes effect only at a restart of each instance, standbys of a group before its primary; a conversion to columnar storage is refused until every instance has loaded the library ([limitations.md](limitations.md)).

## `kingresd` and the cluster state

- The system database `kingres_system` is migrated by `kingresd` itself: its migrations run at every start and after a join, and a migration that was skipped is applied late. You do nothing.
- The contract (REST API) is additive between revisions. A client written for an older revision keeps working; the console and `kingresd` of one package belong together.
- Settings: a new version may add settings; unknown keys in `kingresd.json` stop the server at start, so remove a key that a newer or older version does not know.
- The failover journal and the tasks survive the restart of an upgrade; a task that was running is resumed by the leader after it restarts.

## An order for a whole cluster

1. Back up.
2. Upgrade one server at a time and wait for each to be healthy. A suggested order, which is a recommendation and not a tested procedure: servers that hold only standbys first, the manager leader last.
3. When every server runs the new package, update the extensions in every database on every server (the order above), and check the alert list: `versionMismatch` must be gone.
4. Run `SELECT * FROM kingres.check_cluster()` on the map group primary and look at the Dashboard.
5. Only then resume rebalance and table changes.
