<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Phase 8, part 1: the seams between `kingresd` and the sharding extension `kingres_shard` (atomic visibility)

Status: **draft, phase 8, not released**, written for increment P8-4 (the control plane) on branch `p8-cp` and brought up to date with the owner decision R-INT-1 on branch `p8-cp-int`, before the SQL side exists. **No version number of the extension appears in this contract:** phase 8 gave up its claim on `kingres_shard` 0.11 (phase 23 takes it) and takes the next free version at its own merge, so `kingresd` recognises the feature by the objects below (section 1.1), not by a version. It is the contract that the later
increment of `kingres_shard` (P8-1) implements and that `kingresd` already calls: the Go side is `kingres/control-plane/internal/atomicvis` (the interface `Ext` in
`seam.go`, its PostgreSQL implementation in `pgext.go`, a fake for tests in `fake.go`). The design is [phase8-atomic-visibility.md](phase8-atomic-visibility.md); this document
adds nothing to the protocol and takes nothing from it. Where it names a design section it means that file.

Terms: a **node** is one PostgreSQL instance of the cluster (a row of `kingres.node`); a **primary** is the writable node of its group; a **group** is a shard group; **the database**
is the user database whose mode is being changed (each database has its own `kingres` schema with `dtx_member`, `av_state` and `av_cluster`, so recording, readiness and the
cluster state are per database, and the instance settings below are not).

## 1. What `kingresd` needs, in one table

Every call is one SQL statement, made as the service role of `kingresd` (a superuser) on a connection with a fixed `search_path`, after `extguard.Verify` has found the extension
`kingres_shard` in the database, owned by a superuser, with nothing but extension members in its schema `kingres` (design 12, `internal/extguard`). Then the objects of section 1.1 are looked up in the catalogues of the node; a node whose extension is absent, or that lacks one of them, is not called into:
`Status` reports what is missing and nothing else, the other methods fail with `ErrUnsupported`. The SQL text is in `pgext.go` (`Statements()` lists it,
and a test keeps this table equal to it).

| Method of `Ext` | Statement | Made on | In database |
|---|---|---|---|
| `Status` | `SELECT version, mode, scope, recording, kill, window_action, dtx_window_ms, av_slop_ms, dtx_member_retention_ms, settings_hash, group_ready, ready_age_ms, group_note, cluster_ready, expected_hash, catalog_version, young, clock_anomaly, last_overrun_age_ms, oldest_prepared_age_ms, member_rows, decided_pending_age_ms, incident_rows FROM kingres.av_node_status()` | every node, standbys too | the database |
| `Metrics` | `SELECT name, labels, value FROM kingres.av_metrics()` | every node | the database |
| `Prepared` | `SELECT gid, age_ms FROM kingres.av_prepared($1::bigint)` | every primary | the database |
| `SetMode` | `SELECT kingres.av_set_mode($1::text, $2::text)` (mode, scope) | the primary of every group | the database |
| `SetWindowAction` | `SELECT kingres.av_set_window_action($1::text)` | every node, standbys too | a database that has the extension (the system database) |
| `SetKill` | `SELECT kingres.av_set_kill($1::boolean)` | every node, standbys too | the same |
| `SetGroupReady` | `SELECT kingres.av_set_ready($1::boolean, $2::text)` (ready, note) | the primary of the group | the database |
| `PushCluster` | `SELECT kingres.av_push_cluster($1::boolean, $2::text, $3::bigint, $4::text)` (ready, settings hash, catalog version, note) | the primary of every group | the database |

All functions are in the schema `kingres`, are `SECURITY DEFINER` (owned by the extension's owner), and are executable by the service role and superusers only (design 12.1); `PUBLIC` has
no `EXECUTE`. Calls that write run on primaries; a call that writes on a standby fails, and `kingresd` does not make one. Every function is **idempotent**: a repeat with the same arguments
changes nothing more (the task steps repeat them after an interruption).

### 1.1 The objects that make a node capable (owner decision R-INT-1)

Atomic visibility is gated on **the presence of these objects, never on a version number** (the decision of 2026-11-30: phase 8 gave up kingres_shard 0.11 and takes the next free version at its own merge, so no version is known now and none may be compared;
the version in `av_node_status().version` is shown to the operator and is not read by any rule, and it is not in the settings hash). Before each call, and in `Status`, `kingresd` asks the node, in the database, with one statement that reads
`pg_catalog` only and calls nothing of the schema `kingres` (`sqlCapability` in `capability.go`; `to_regprocedure` and `to_regclass` answer NULL for what does not exist, `pg_get_function_result` gives the result text, `has_function_privilege` the
right of the connection's role to execute):

| Object | Kind | What is checked |
|---|---|---|
| `kingres.av_node_status()` | function | exists; its result is exactly the table of section 2.1 (the names, their order and the types) |
| `kingres.av_metrics()` | function | exists; result `TABLE(name text, labels jsonb, value double precision)` |
| `kingres.av_prepared(bigint)` | function | exists; result `TABLE(gid text, age_ms bigint)` |
| `kingres.av_set_mode(text,text)` | function | exists |
| `kingres.av_set_window_action(text)` | function | exists |
| `kingres.av_set_kill(boolean)` | function | exists |
| `kingres.av_set_ready(boolean,text)` | function | exists |
| `kingres.av_push_cluster(boolean,text,bigint,text)` | function | exists |
| `kingres.av_state` | table | exists in the database |
| `kingres.av_cluster` | table | exists in the database |
| `kingres.dtx_member` | table | exists in the database |
| `kingres.dtx_incident` | table | exists in the database |

Every function must also be executable by the role of the connection (the service role); a function it may not execute counts as missing. A node is **capable** when nothing is missing.

- **Where it is checked.** On the primary of **every group** (every active primary), at the request, in the first step of the task, and each time the keeper reads the nodes. A standby is looked at too (its status lists what it lacks) but it does not decide: it has the
  catalogues of its primary through the write-ahead log, so a standby that lacks an object is a standby that has not replayed the update yet, and a promoted standby is a primary that the next look finds incomplete.
- **What a refusal says.** Every stage above `off`, and every lowering step, is refused with 422 `av_objects_missing` and one reason for each incomplete primary: `node 3 (primary of group 1, h2:5433) lacks what atomic visibility needs: function kingres.av_set_kill(boolean), table kingres.av_state.
  Every primary must have these objects before a stage above off.` (at most three objects are named, then a count); `getAtomicVisibility` answers `supported: false`, the first incomplete primary is the `blocking` entry with the reason `unsupported`, and the node's `detail` lists what it lacks.
- **A mixed cluster.** Two nodes at two versions of the extension that both have every object are both capable and run one protocol: the versions are not compared and do not enter the hash (section 3). A change of the protocol that is not visible in this list must add an
  object to it (a new function, a renamed column), so that a node that lacks it is refused until it is updated; a test keeps this list equal to the statements of section 1.

## 2. The functions

### 2.1 `kingres.av_node_status()` (read, any node, any role of the node)

One row. Columns, in this order and with these types:

| Column | Type | Meaning |
|---|---|---|
| `version` | `text` | the installed version of `kingres_shard`, the same text as `pg_extension.extversion`; **for display only**, no rule of `kingresd` compares it (section 1.1) |
| `mode` | `text` | the mode of the database on this node: `off`, `record`, `observe`, `enforce` (the setting `kingres_shard.atomic_visibility` of the database) |
| `scope` | `text` | `autocommit` or `statements` (`kingres_shard.atomic_visibility_scope`) |
| `recording` | `boolean` | whether member rows are written for this database (true for `record` and above) |
| `kill` | `boolean` | the instance's kill switch (`kingres_shard.atomic_visibility_kill`) |
| `window_action` | `text` | `count` or `rollback` (`kingres_shard.dtx_window_action`, an instance setting) |
| `dtx_window_ms` | `bigint` | `kingres_shard.dtx_window` in milliseconds |
| `av_slop_ms` | `bigint` | `kingres_shard.av_slop` in milliseconds (the window of the report is `2 * (dtx_window + av_slop)`, so a node with a larger slop has a larger `Wt`) |
| `dtx_member_retention_ms` | `bigint` | `kingres_shard.dtx_member_retention` in milliseconds |
| `settings_hash` | `text` | the hash of this node's own settings, section 3 |
| `group_ready` | `boolean` | the row of `kingres.av_state` of this node's group, read with the latest snapshot |
| `ready_age_ms` | `bigint` | how long the group has been ready, **measured on this node with `CLOCK_BOOTTIME`** (0 when not ready) |
| `group_note` | `text` | the note of `av_state` (`''` when none) |
| `cluster_ready` | `boolean` | `kingres.av_cluster.ready` as last pushed to this node (false when none was) |
| `expected_hash` | `text` | `kingres.av_cluster.settings_hash` as last pushed (`''` when none) |
| `catalog_version` | `bigint` | `kingres.av_cluster.catalog_version` as last pushed (0 when none) |
| `young` | `boolean` | design 4.2: the instance started, was promoted, or had a clock jump less than `Wt + dtx_window` ago |
| `clock_anomaly` | `boolean` | design 4.1 "Clock" |
| `last_overrun_age_ms` | `bigint` or `NULL` | how long ago this node, as origin, last counted a prepare phase longer than `dtx_window` (`NULL`: none since the start); `CLOCK_BOOTTIME` |
| `oldest_prepared_age_ms` | `bigint` or `NULL` | the age of the oldest prepared transaction whose gid the extension made (the tag verifies), `NULL` when none; the age is `now() - prepared` of `pg_prepared_xacts` |
| `member_rows` | `bigint` | rows of `kingres.dtx_member` |
| `decided_pending_age_ms` | `bigint` or `NULL` | the age of the oldest transaction that is visible at some group and still prepared here (the gap of design 4.2) |
| `incident_rows` | `bigint` | rows of `kingres.dtx_incident` |

On a standby the function works (it only reads); `ready_age_ms`, `young` and the ages are those of the standby. `kingresd` reads the cluster state and the group readiness from the primaries
only, and the settings, the mode, the version and the action from every node.

### 2.2 `kingres.av_metrics()` (read)

Rows `(name text, labels jsonb, value double precision)`. Names, without the prefix `kingres_` of the Prometheus names (design 8), with their labels:

| Name | Labels | Kind |
|---|---|---|
| `av_validations_total` | `result` (`ok`, `retaken`, `failed`) | counter; every covered statement that was validated, by outcome |
| `av_statements_not_covered_total` | `reason` (the reasons of 3.4: `transaction has written`, `single group`, `cursor`, `user function`, `repartitioned join`, `isolation level`, `kill switch`) | counter |
| `av_rounds_sum`, `av_rounds_count` | | counters; rounds per statement (sum and number of statements) |
| `av_wait_seconds_sum`, `av_wait_seconds_count` | | counters; time waited for decided transactions per statement |
| `av_errors_total` | `sqlstate` (the `KS` codes of design 7) | counter; statements that failed with an error of the protocol (a subset of `failed` validations) |
| `av_shadow_violations_total` | | counter; violations seen by the shadow in `observe` |
| `av_decided_pending_age_seconds` | | gauge |
| `dtx_member_rows` | | gauge |
| `dtx_window_overrun_total` | | counter; prepare phases longer than `dtx_window`, counted at the origin in every mode |

Counters count from the start of the instance. `kingresd` takes the change of a counter between two reads and counts a smaller value as a restart. Rows with other names are ignored, so
the extension may add metrics. There are at most a few hundred rows (label values come from closed sets).

### 2.3 `kingres.av_prepared(min_age_ms bigint)` (read)

Rows `(gid text, age_ms bigint)` for the prepared transactions whose gid the extension made (the keyed tag verifies, as recovery's check does) and whose age is **greater than** `min_age_ms`.
Used for the restore of readiness (design 4.1: no prepared transaction older than the gap) and for the switch to `enforce` (none older than `dtx_window`).

### 2.4 `kingres.av_set_mode(mode text, scope text)` (write, primary, in the database)

Sets `ALTER DATABASE <current> SET kingres_shard.atomic_visibility = mode` and `... atomic_visibility_scope = scope` (and the recording of the database with them): effective for new sessions at once
and carried to the standbys by the write-ahead log.  A session that is already open takes the new mode and scope at the start of its next transaction (issue 101, 0.5.6): a backend looks the two settings of its
database up again once in each transaction when the node bumped a shared epoch (a committed `ALTER DATABASE ... SET kingres_shard.atomic_visibility*` seen by the ProcessUtility hook) or a second has passed (a standby replays the
change and sees no statement), so pooled connections are covered without a reconnect; a transaction that is running keeps its mode, and a value the session set itself with `SET` is left alone. `mode` must be one of the four, `scope` one of the two, otherwise it raises `22023`. Turning recording **on or off** (a change between `off`
and any other mode) is a **gap**: in the same transaction the function writes `av_state.ready = false` with the note `recording changed` for this node's group, so that nothing can read the
database as ready until `kingresd` restores it. The refusal of `record = off` while the mode is `observe` or `enforce` (design 4.1) is the check hook of the setting; this function sets both
together and does not violate it. It never raises an error for a mode change inside the recording modes.

### 2.5 `kingres.av_set_window_action(action text)` (write, any node)

`ALTER SYSTEM SET kingres_shard.dtx_window_action` plus a reload (an instance setting; it does not travel with the write-ahead log, which is why `kingresd` sets it on every node, standbys
included). `action` is `count` or `rollback`, otherwise `22023`. Effective for the transactions that start after the reload; a transaction already prepared is decided under the value
that was in effect when it reached the decision (design 4.1: the rule is evaluated at the decision).

### 2.6 `kingres.av_set_kill(on boolean)` (write, any node)

`ALTER SYSTEM SET kingres_shard.atomic_visibility_kill` plus a reload. Statements that start after the reload run as without the mode (design 9.2). **Recording and readiness are not touched.**

### 2.7 `kingres.av_set_ready(ready boolean, note text)` (write, primary, in the database)

Writes the row of `kingres.av_state` of this node's group: `ready`, `note`, `changed_at`. `ready = true` after `ready = false` restarts `ready_age`; `ready = true` when it already is changes
nothing (the age keeps running). The function is the only writer of `av_state` besides `av_set_mode` (the gap above) and `av_reset_ready()` (a superuser's, audited by the extension).

### 2.8 `kingres.av_push_cluster(ready boolean, settings_hash text, catalog_version bigint, note text)` (write, primary, in the database)

Writes the single row of `kingres.av_cluster` (design 4.1) if `catalog_version` is **not lower** than the stored one; a lower version is ignored and the call still succeeds (the caller reads the
stored version back from `av_node_status` and sees that it was not taken). A node **acknowledges** a push by reporting `catalog_version` and `cluster_ready` equal to the pushed ones. The row
is an ordinary table row, so the write-ahead log carries it to the standbys; the report of the reader reads it under its snapshot (design 4.2, `cluster_ready`).

## 3. The settings hash

The expected settings of the nodes are named by a hash that the extension and `kingresd` compute the same way (design 4.1, N1: `record`, `dtx_window`, `av_slop`, `dtx_member_retention`, `dtx_window_action`; **no version**, see section 1.1):

```
text  = "kingres-av-settings/3\n"
      + "record=" + ("on" if the database records, else "off") + "\n"
      + "dtx_window_ms=" + decimal milliseconds + "\n"
      + "av_slop_ms=" + decimal milliseconds + "\n"
      + "dtx_member_retention_ms=" + decimal milliseconds + "\n"
      + "dtx_window_action=" + ("count" | "rollback") + "\n"
hash  = the first 32 hexadecimal digits (lower case) of SHA-256(text)
```

Test vector: record on, window 1000 ms, slop 500 ms, retention 60000 ms, action `rollback` gives `4879fdc24305a6d2f7caa9c135f9a371` (`printf 'kingres-av-settings/3\nrecord=on\ndtx_window_ms=1000\nav_slop_ms=500\ndtx_member_retention_ms=60000\ndtx_window_action=rollback\n' | sha256sum | cut -c1-32`).
`kingresd` tests it (`TestSettingsHashVector`); the extension's test must give the same value. A change of the rule changes the first line (`/4`). The line `version=` of `/2` is gone in `/3` (R-INT-1): a hash that held the version would make two capable nodes at two versions differ. Slop and retention are in the hash since `/2` (review M3): the manager does not read changed settings yet, so a node that reports other values than the defaults makes the settings differ and every stage above `record` is refused; for the waits it uses the largest value any node reports.

The rule for what an origin does with it is the design's (4.1): in `observe` and `enforce` an origin whose `settings_hash` differs from `expected_hash` of `av_cluster` **refuses to start a distributed
transaction**, and a report carries both hashes so that a covered statement fails as `evidence_missing` unless every node of the statement agrees.

Where `kingresd` deviates from the wording of the design: **the mode is not part of `av_cluster`.** The design lists the mode with the cluster state; the mode is a database setting (`ALTER DATABASE`),
and `av_cluster` holds what the nodes must agree on at the moment a statement is validated: `ready`, `settings_hash`, `catalog_version`, `note`. `kingresd` stores the mode of a database in its
own system database (`kingres_cp.av_database`) and reads it back from every node, and the tasks never rely on the stored value alone.

## 4. What `kingresd` relies on (the properties the extension must have)

1. **Gap before action.** `av_set_mode` between `off` and any other mode writes `ready = false` in its own transaction (2.4). `kingresd` additionally stores the not-ready cluster state, pushes it
   to every primary and waits until each reports it **before** it calls `av_set_mode` for such a change (the task step "Mark the cluster not ready and wait for every node to acknowledge"). The
   extension's own gap row is the second guard, not a replacement.
2. **Acknowledgement.** After `av_push_cluster` returns, `av_node_status` of the same node, on the next statement, reports the pushed `catalog_version` and `cluster_ready`. (A write that commits
   before the function returns is enough; the standbys follow with the log and are not asked.)
3. **Ready is strict.** `group_ready` is false from the moment of any gap until `av_set_ready(true)`, and `ready_age_ms` is measured by the node and restarts at every `false` to `true`. The
   precondition of the stage `observe` (recording has run for `dtx_member_retention + Wt` with every group ready) reads `ready_age_ms`; no wall clock is compared.
4. **`oldest_prepared_age_ms` and `av_prepared` cover every prepared transaction that the extension made**, from any boot (they come from `pg_prepared_xacts`, which survives restart), and only those.
5. **`last_overrun_age_ms`** is reset by a restart of the instance to `NULL` ("none since the start"); `kingresd` treats `NULL` as "no overrun", and the switch to `enforce` waits for `Wt + dtx_window`
   without one, so a node that restarted just before the switch gives an unsafe answer only if an overrun happened and was lost with the restart: the extension keeps the last overrun in shared
   memory only, and the recording gap that a restart is for the mode `enforce` (the node is `young`) covers it (design 5, H1).
6. **Instance settings** (`window_action`, `kill`) are the node's own: they are not replicated, and `kingresd` converges them node by node (the keeper repeats a call that failed).
7. **Promotion marks the group not ready (fail closed without kingresd).** When an instance is promoted from a standby (the worker of design 4.2 that watches the recovery state sees it leave recovery), the extension marks **its own group** not ready in `av_state` of **every** database that has the extension, with the note `promoted`, in the first transaction it can write, and **only `kingres.av_set_ready(true)` clears it**: nothing in the extension sets it ready again by itself. So a promotion that kingresd never hears of (the hook failed, kingresd stopped, the control plane is down) still leaves the group not ready, and covered statements that include it fail until kingresd has restored it. kingresd does the same on its side (the keeper notices a changed primary, and the failover runner stores not-ready before a promotion it cannot prove complete), and its restore path **expects** the group to be not ready after a promotion: it marks every group ready itself (`av_set_ready(true)`) only when its conditions hold. A promotion that the failover proved complete is cleared by kingresd at once.
8. **No call changes data of the user.** The functions touch only `kingres.av_state`, `kingres.av_cluster`, the settings and the caches of the extension.
9. **An update or a downgrade of the extension is a gap.** The settings hash no longer holds the version of the extension (section 3, R-INT-1), so a change of the version is no longer seen through it. The update script, and any downgrade script, of the extension therefore writes `av_state.ready = false` with the note `extension changed` for the group of the instance in the database it runs in (the same row `av_set_mode` writes for its gap), and only `kingres.av_set_ready(true)` clears it. Until then a node that was updated is still capable (it has the objects) but its group is not ready, so no covered statement reads it as ready.

## 5. What `kingresd` does with these calls (summary; the rules are in `internal/atomicvis` and its tests)

- **Mode task** (`atomicVisibility.setMode`, subject the database): one stage up at a time; `off` to `record` enters the gap, switches recording on, pushes the expected settings, waits until recording
  is continuous (Wt has passed since the gap and `av_prepared(now - gap)` is empty on every primary), then marks the groups and the cluster ready; `record` to `observe` needs every group ready
  for `dtx_member_retention + Wt`; `observe` to `enforce` sets `rollback` on every node, pushes the expected settings, waits for `Wt + dtx_window` without an overrun and without a prepared
  transaction older than `dtx_window`, checks everything again, and sets `enforce`; lowering sets the mode first and then the settings; going to `off` is a gap.
- **Keeper** (every 10 s, on the manager leader): pushes the stored cluster state to a primary that lacks it, sets `window_action` and `kill` on a node that disagrees, restores readiness when its
  conditions hold, reads `av_node_status` and `av_metrics`, and raises or clears the alerts of design 8.
- **Kill switch**: `av_set_kill` on every node; the wanted state is stored first and repeated until every node has it.
- **Keeper and promotions**: the keeper remembers the primary of every group and enters the same not-ready gap for a group whose primary changed without the hook having said so (the hook failed, or kingresd stopped between the promotion and the hook). Every gap has a number; a restore is decided and applied under the lock of the database after the number was compared, so a gap entered meanwhile is never erased.
- **Step before a promotion**: for a failover whose verdict is not `none` (a switchover and a verdict `none` skip it) the runner calls kingresd first; it stores not-ready (a new gap number) for every recording database, pushes it to the primaries that answer and waits up to 10 s for the acknowledgements, and the promotion goes on whatever the result (availability first; section 4 rule 7 and the keeper close the rest).
- **Failover hook**: after a promotion, unless the failover proved the new primary complete (a switchover, or a hard failover whose verdict is `none`), `av_set_ready(false)` on the new primary and a
  not-ready cluster state pushed and acknowledged; the keeper restores it by the rule above.

## 6. What the extension side must still build (P8-1 and later)

**Status (2026-12-03):** the objects, the settings, the clock, the settings hash, `av_node_status`, `av_metrics`, `av_prepared`, the setters, the readiness and cluster state and the gap of rule 9 are built as P8-1 part 1 (design section 20, placeholder version 0.90, `contrib/kingres_shard`); the mode is locked at `off` until the recording exists. What is below and not in that list is still to build.

The eight functions of section 2 with the columns, types and properties above (and the four tables of section 1.1: the control plane refuses a primary that lacks any of them, so what is not built is not guessed at by a version); the gap of rule 9 in the update and downgrade scripts; the tables `av_state` and `av_cluster` (the single-row `av_cluster` with the three columns and the note, and the
rule of the version); the settings `atomic_visibility`, `atomic_visibility_scope`, `atomic_visibility_kill`, `dtx_window`, `dtx_window_action`, `av_slop`, `av_wait_timeout`, `av_max_rounds`,
`av_young_wait`, `dtx_member_retention`, `dtx_member_max_rows`, `av_max_parts` with the defaults and bounds of `internal/atomicvis/settings.go` (the control plane refuses settings outside them);
the settings hash of section 3; a test that runs each statement of `Statements()` against the real extension; and the privilege rule (service role and superusers only). The protocol itself
(P8-1 to P8-3) is the design's and is not part of this contract.
