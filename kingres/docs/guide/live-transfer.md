<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Live transfer of a database (release 0.4.0, in progress)

This page describes the live transfer of a database to another PostgreSQL server, the **outgoing push**, as it is built in the tree today, and says in each section what is **not built yet**. The design is [../design/live-transfer-phase24.md](../design/live-transfer-phase24.md) and the decision is [ADR 0055](../adr/0055-a-live-transfer-is-applied-by-kingresd-through-the-router-and-the-outgoing-direction-is-pushed-first.md). The REST operations are in the tag `LiveTransfer` of [../../api/openapi.yaml](../../api/openapi.yaml) (contract 0.44.0, a placeholder number that is taken at the merge).

**State of the build.** The settings, the connections to other servers and their test, the access rules, the REST operations of the transfers, `kingres-cli live-transfer` and the console panels exist. The steps of a push (prepare, observe, cut, compare, abandon, finish, recover) exist and are tested with fakes. **The service that runs them against real servers is not built, so a start answers 503 and no database can be transferred yet.** Nothing on this page is a promise that it works end to end; the cluster tests that would show it are not run yet.

## What a push is

A push pours a database of this cluster into another PostgreSQL server (16 to 19) that you saved as a connection of purpose `target`. The target pulls the changes: for every group of the cluster there is one logical replication stream, a publication and a slot on the group's primary and a subscription on the target. `kingresd` makes the role, the publications and the slots on the groups, makes the tables and the subscriptions on the target through the connection you saved, watches both sides, and at the end compares the number of rows of every table on both sides.

What it does **not** do, by design: it does not carry roles, grants, functions, triggers, views, `TRUNCATE` or large objects; it does not change anything on the target apart from the tables and subscriptions of the transfer; it never runs a statement that changes the replica identity of one of your tables (it prints it); it does not run the cutover by itself (you stop the writers, then ask for the cutover; **the operation that asks for it is not built**).

## Before you start

1. **Switch it on.** `kingres-cli live-transfer enable`. It needs every server that can lead to answer and to be able to open the key of the credential store (the logins are kept there, see [credential-store.md](credential-store.md)); without that the answer is 422 `credential_seal_unavailable` and names the servers. A login is stored for the address it was saved for: changing the host, the port, the database, the user, the TLS mode or the pinned certificate stores it again under the new address (a new password is asked for when the host, port or user changes), and a changed password is tried on the other server first and refused if the other server refuses it.
2. **Save the target.** `kingres-cli live-transfer connection create NAME --purpose target --host ... --port ... --database ... --user ... --sslmode verify-full --password-file -` and then `connection test ID`. Only `verify-full` and `verify-ca` are offered: the connection carries a password. The test answers with a code (`ok`, `address_refused`, `unreachable`, `tls_failed`, `auth_failed`, `no_database`, `version_unsupported`, `role_lacks_rights`) and never with a text of the other server. A role that is not a superuser is recommended; it needs `CONNECT` and `CREATE` on the database and membership of `pg_create_subscription`.
3. **Network.** The target must reach every instance of every group on its PostgreSQL port, and every server of this cluster that can become the leader must be admitted by the target's `pg_hba.conf`. The addresses are the servers of the catalog (**listing them in the console is not built**). The rules of the transfer's role are written into the cluster's `pg_hba.conf` after the node and service rules and before yours (**the REST operation that previews the rule is not built**).
4. **Every table needs a replica identity.** A leaf (a bucket partition or a plain table) without a primary key, a unique index over `NOT NULL` columns or `REPLICA IDENTITY FULL` blocks the start; the report prints the statement for you to decide. The transfer never runs it.
5. **WAL.** Every group holds the WAL that its slots have not been confirmed past. `liveTransfer.maxRetainedWalBytes` (20 GiB by default) is the cap for one slot: a warning at half, and at the cap the slot is dropped and the transfer is `broken`. The preflight refuses a group that cannot hold the cap for its slots.

## Starting a push

```
kingres-cli live-transfer start DATABASE --connection ID --acknowledge trusted_target
```

The preflight runs first. A blocker, or an acknowledgement that the request did not name, answers 422 `preflight_failed` with every open item (its id, the group or table, and a sentence). `--preflight-digest` makes the start fail with 409 `preflight_stale` if the facts changed since you read the report.

**`trusted_target` is always required.** The administrators of the target hold the replication login of this cluster: it is in the subscriptions that are made there (readable by their superusers, in their WAL and in their backups), and the text of the statement that makes a subscription can reach their log, which `kingresd` prevents only when the login of the target is a superuser: it then sets the session settings that keep the statement out of the log and the activity views, on a connection that it closes straight after. **When the login is not a superuser, `target_may_log_password` is required as well, at every start** (`--acknowledge trusted_target,target_may_log_password`): a failed `CREATE SUBSCRIPTION` writes the whole statement to the target log with the default settings, whatever they look like, and only the target administrator can change that. The password itself is made by the cluster, kept in the credential store and never shown to a person. PostgreSQL cannot narrow a replication role: it can read every table of the database and can drop, advance and create slots of the group. Push only to a server you trust. The console says this before the push is started and asks you to confirm it.

In the console: Settings, "Outgoing transfers", "Start a push".

A start refuses in this order: the connection must exist and be of purpose `target` (422 on `/connectionId`); a table that the cluster cannot place on the groups is named (422 `unsupported_operation`); the preflight (409 `preflight_stale`, then 422 `preflight_failed` with every blocker and open acknowledgement; a login that cannot be used at all is the blocker `target_not_ready` with the code of the connection test); `liveTransfer.maxActive` (409 `transfer_in_progress`); and one active transfer per database (409 `transfer_in_progress`). The start fixes the tables and the groups of the transfer, and the structure of every table and the instances of every group as they are then: a table made later is never taken in, and the first step of the task (`prepare.recheck`) ends the transfer as `failed` with the detail `preflight_stale` if the facts changed in between; nothing exists on any server at that moment, so there is nothing to remove. Start it again.

The target must let this cluster in: the access rules of the transfer role are **not** written by KingresDB (the start carries no target address), so the network rules of the target and of this cluster are yours.

**Not built:** `pull` (the statements for the target's administrator to run) is not offered: it is 422 with the field code `mode_not_available`.

## What the steps do

| Step | What it does | State |
|---|---|---|
| Prepare | On every group that publishes something: the role (a SCRAM verifier only, routing off, `SELECT` on the published tables, a connection limit and an end of life), the publication (insert, update and delete, no truncate, through the root), the slot. On the target: the tables with a marker comment, then one subscription per group with its OID recorded. Every object is recorded as planned before it is made | built, tested with fakes |
| Observe | Reads the slots and the tables of the subscriptions. The transfer is *copying* until every table of every subscription is ready, and only then *streaming*; the position of a slot alone is never the proof | built, tested with fakes |
| Cut and level | `create_restore_point` on the group of the map primary gives a position per group. The target is level when every group's slot has confirmed it and every table is ready | built, tested with fakes |
| Compare | Counts every table on both sides; a table that differs is named. There is no mode that skips it | counts built; checksums not built |
| Finish | Detaches the subscriptions, drops the slots, the publications and the role. Never drops a table of the target | built, tested with fakes; **the sequences are not carried yet** |
| Abandon | In the order that keeps the groups safe: the target is stopped from reconnecting, the role is made `NOLOGIN` and its sessions end, every slot of the transfer (the main slot and the tablesync slots of the recorded subscriptions) is dropped, the subscriptions on the target are detached and dropped, then the publications and the role. The tables on the target are kept unless `--remove-target-tables` is given, and then only a table whose comment is exactly this transfer's marker is dropped | built, tested with fakes |
| Recover | After a crash or a change of leader, compares the record with the servers: an object made before the crash is adopted, one that is gone is reported and not made again | built, tested with fakes |

**Sequences, enum types and domains are carried.** A `serial` or identity column, a default that calls `nextval`, an enum column and a domain column work: the push makes the sequence, the enum or the domain on the target before the table, marked as the tables are. **Sequence values are not replicated by PostgreSQL**, so the cluster sets every sequence of the target to the largest value that any group gave plus 1000 (never lower than the target already is) every 5 minutes while the transfer streams. The report says so in the note `sequence_values`. Before you switch the application over, stop it, wait for the next setting (5 minutes), then switch; a burst of more than 1000 values inside the last five minutes of the application's work is the one case that this does not cover. **A table with a composite or range type, a type of an extension, or an index with an extension's operator class still blocks the start** (`dependency_not_carried`, by table and reason).

**Not built:** the sequences, the freeze of the writers (you stop them; the cutover only checks and reports), the rules of the transfer role in `pg_hba.conf`, and the REST operations for the preflight on its own, the cutover and the finish (the steps exist; the contract does not offer them yet). The structure of the tables on the target (the tables with their primary keys, unique constraints, indexes and replica identity, taken from the schema dump), the reads and writes of the groups and of the target, the tasks and the keeper are built and tested with fakes; the runs on a real cluster are still owed.

## Rotating the replication password

```
kingres-cli live-transfer rotate-secret ID
```

The server rotates the password once by itself when the first copy is over. This gives a transfer a new one at another time: the role of the next generation is made on every group with the same rights, every subscription on the target is moved to it, and only then the old role is dropped, so a step that fails leaves every subscription on a role that still works, and the call can be made again. Only a transfer that is *copying* or *streaming* can be rotated (409 `conflict` otherwise); a target that does not answer refuses it with 409 `target_unreachable` and nothing is changed. The new password is never shown. The console has no button for it.

## Abandoning

```
kingres-cli live-transfer abandon ID [--remove-target-tables] [--drop-untracked-slots NAME,...]
```

A slot whose name has the form of a tablesync slot but that no record of this transfer claims is **listed and never dropped on a guess**; name it with `--drop-untracked-slots` if you know it is yours. A slot that cannot be dropped keeps the role and the publications in place and is tried again; the transfer ends only when no slot and no subscription is left.

## Alerts

The contract and the console know eight alerts of the push: `liveTransferBehind` (lag over `lagWarnSeconds`, critical at ten times), `liveTransferSlotBehind` (a slot holds half of `maxRetainedWalBytes`, critical at the whole, when the keeper drops it), `liveTransferBroken`, `liveTransferWaiting` (the target did not connect within half of `maxIdleSlotMinutes`), `liveTransferCleanupLeft` (an object is still left after three passes of the janitor), `liveTransferExpiring` (80 percent of the life of the transfer role; critical when it has expired), `liveTransferUnusedLogin` (a target connection unused for 30 days) and `liveTransferSecretUnsealed` (a server without a passphrase file). Their subject is `transfer:<id>` (with `group:<n>` for one group). Six more alerts watch the slots and the tables: `clusterSlotMissing` (a slot of a standby, a bucket move or another transfer is missing for longer than `slotGraceSeconds`; the role of a transfer can drop slots, so the cluster checks), `slotHeadroomLow`, `foreignSlotRetainsWal` (a slot of your own that holds more than `maxRetainedWalBytes`; it is never dropped), `transferSlotUntracked`, `liveTransferStructureChanged` and `liveTransferConnectionHint`. The keeper pass applies the caps of `maxRetainedWalBytes` and `maxIdleSlotMinutes` (it drops the slot and breaks the transfer with the code `retention_cap` or `target_never_connected`; a recorded slot that has disappeared breaks a live transfer with `slot_lost` and is never made again), counts the passes of the janitor, and then opens and closes the alerts. The keeper runs as a job of the manager leader (every 30 seconds, only while the switch is on or a transfer is active, and it ends with the leader's term). It reads the slots, the standbys and the primaries from the Replication topology, and opens a connection to a primary only for the free slots and senders, the lag of one slot and the drop of a slot. It writes the audit events `liveTransfer.slotDropped`, `liveTransfer.broken` and `liveTransfer.cleanup`, and the series `kingres_live_transfers`, `kingres_live_transfer_lag_seconds`, `kingres_live_transfer_retained_wal_bytes` and the counters of the passes, drops, breaks, janitor passes and errors. **Not built:** the comparison of the structure of the published tables (`liveTransferStructureChanged`) and of the instances of a group with the subscriptions (`liveTransferConnectionHint`) report nothing, because neither is recorded when a transfer starts; the slots of a running bucket move are not checked for existence; the credential store, so the steps of a push (the preflight, the access rules, the target) answer that they are not available.

## Limits

See [limitations.md](limitations.md), "Live transfer of a database". In short: a failover of a group ends the transfer (failover slots are not built); a rebalance is refused while a transfer of its database runs; a change of structure of a published table stalls the target until its administrator makes the same change; it does not work on a cluster that the Kubernetes chart or operator formed; the ledger history is not carried; a push target is PostgreSQL 16 to 19.

## The incoming direction

Reading from another PostgreSQL into this cluster is **not built**. Only its pure parts exist (the names, the replication commands, the rules of the applier, the preflight of a source), tested without a server. It waits for the proof that a session can write as the requesting role through the router (V4), and it is not part of any release until then.
