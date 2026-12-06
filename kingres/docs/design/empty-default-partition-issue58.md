<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# An empty DEFAULT partition is accepted by the partition policy, and what the gaps of 0.3.1 left for the same extension version (issue 58, with the rest of issue 55)

Status: design, written 2026-12-06 after the owner's decision of the same day (a DEFAULT partition that is empty at run time is accepted; a run is refused when the default holds rows of the new range; this needs a new `kingres_timepart` version with an upgrade script, built and tested on PostgreSQL 18 and 19 from one source). **The release was set by the owner on 2026-12-06 (Q58-2): 0.4.0, with the issue 55 leftovers in the same version.** **Built on branch `040-i58-timepart-default` (2026-12-06; see the work log): the extension version 0.5 (a placeholder number), the control plane, the contract 0.46.0 (a placeholder number) and the console. Where the build differs from the text below, the work log says so: the pre-check is made in the step that picks each create action, and the test T58-8 is a shared corpus checked by a Go test and a TAP test.** It is one of four designs that come from GitHub issues (see [ADR 0069](../adr/0069-a-default-partition-that-is-empty-at-run-time-is-accepted-by-the-partition-policy.md)). the extension version and the contract revision are placeholders taken at the merge from [releases-0.3-0.4-integration.md](releases-0.3-0.4-integration.md) (sections 2.3 and 6.3). What is marked **[Needs verification]** was not settled by reading the tree (PostgreSQL's own behaviour included) and names the test that settles it.

## 1. What the issue asks, and what the owner decided

The report (issue 58, version 0.2.3): a range-partitioned table `rd` has an empty `DEFAULT` partition as a safety net, as all the reporter's monthly tables have; `PUT .../partition-policy` answers 409 `partition_policy_conflict: table public.rd has a default partition "rd_default"`. Request: accept a table whose default partition is empty, or offer an option to detach it, and document the rule. A default partition also cannot be converted to columnar storage (the reporter notes it; it stays so, section 8).

0.3.1 documents the rule and the workaround (detach or drop the default, use `createAhead`; [guide/limitations.md](../guide/limitations.md) on the branch `031-i57-62-docs`). The owner decided for 0.4.0-or-later: **accept a default partition that is empty at run time; refuse the run when the default holds rows of the new range.** The decision does not say what a default that holds rows **outside** the new range does (question Q58-1; the conservative default of this design refuses it) and does not set the release.

The same extension version also takes the part of issue 55 that 0.3.1 left (section 9), (decided by the owner on 2026-12-06 as question Q58-2, see the last section).

## 2. Facts of the tree (checked 2026-12-06 at `97ae5d9407`; line numbers are those of `contrib/kingres_timepart/kingres_timepart--0.4.sql`, the install script generated from 0.3 and the 0.3--0.4 upgrade script)

| # | Fact | Source |
|---|---|---|
| F1 | The extension is SQL and PL/pgSQL only: no C file, no `PG_VERSION_NUM`; the same script is installed on 18 and 19. Version 0.4 (`default_version = '0.4'`) | `contrib/kingres_timepart/kingres_timepart.control`; directory listing |
| F2 | Three entry points refuse a default partition with SQLSTATE `0A000` and the hint "ATTACH PARTITION scans the default partition under a strong lock, and DETACH ... CONCURRENTLY is refused": `timepart_set_policy` and `create_time_partitions` (their last definitions; only `timepart_set_policy` mentions `DETACH CONCURRENTLY` in its hint, the other says only "create partitions far enough ahead"; both hints are rewritten); `timepart__adopt` (called by `timepart_adopt`) refuses a policy of a table with a default when it adopts the history of a backup | `:6540-6571` and `:6640-6671` (last definitions; earlier `:1680-1705`, `:1340-1360`); `:1923-1924` (inside `timepart__adopt`, `:1878`) |
| F3 | (the lines are those of the first definitions; the functions are redefined later in the same install script at `:4961`, `:5039`, `:5078`, `:5100`, `:5505`, `:5561` and `:6756` with the same filter) The default partition is found by `timepart__key_info` (`r_default`, the name of the partition whose bound is `DEFAULT`); the partitions are listed by `timepart__children` with `is_default`; **the policy already ignores it** where it must: creation, retention, conversion and the misalignment check all filter `NOT c.is_default` | `:859-922` and `:4753-4838`; `:927-990`; `:1030`, `:1071`, `:1142`, `:1174`, `:1195`, `:1424`, `:2867` |
| F4 | A partition is created in two statements run together by `timepart__exec_as` (as the owner of the parent): `CREATE TABLE ... (LIKE parent INCLUDING ...)` and `ALTER TABLE parent ATTACH PARTITION ... FOR VALUES FROM ... TO ...`. The README: `PARTITION OF` would take `ACCESS EXCLUSIVE` on the parent, `LIKE` plus `ATTACH` does not | `:1226-1256`; `README.md:455-460` |
| F5 | **A default partition that is added after the policy was set is already tolerated at run time, and the result is PostgreSQL's:** where the default holds no row of a range to create the attach succeeds; where it holds such a row PostgreSQL refuses (`updated partition constraint for default partition ... would be violated by some row`), that action is recorded `failed`, the other partitions are created, the run ends `partial`, and the next run tries again; `timepart_check` reports `default_partition_present` | `contrib/kingres_timepart/README.md:702-715` |
| F6 | Retirement uses plain `DETACH PARTITION`, which takes `ACCESS EXCLUSIVE` on the parent; the extension never uses `DETACH ... CONCURRENTLY` because it cannot run inside a function or a procedure | `:1276-1305`, `:4142` |
| F7 | A conversion refuses a default partition as the partition to convert (`is the default partition`), and refuses to convert a partition of a parent whose default is larger than `kingres_timepart.convert_default_max_mb` (default 256, range 0 to 1048576), because the attach of the copy scans the default under `ACCESS EXCLUSIVE` on the table | `:3265-3266`, `:3430-3448`; `README.md:942-950` |
| F8 | `timepart_check` returns the problem `default_partition_present` for any table with a policy and a default, and measures `ahead_low` from the end of the **last** partition (`max(c.hi)` of the non-default partitions), not from the end of the unbroken run that holds "now" | `:2958-2975` |
| F9 | `timepart__begin_run` (the wrapper `timepart_begin_run` is at `:2104` and `:6788`) already fails a run **before any action** when a precondition does not hold: the check is made in a `BEGIN ... EXCEPTION` block, the error text is kept in `v_error`, and the run row is inserted in state `failed` with `finished_at` and the error (the pattern of `policy_unverified` and `owner_changed`) | `:2045-2100` |
| F10 | One action is one call of `timepart_run_action(run, phase)`: it takes the next row of the plan (`timepart__plan_rows`), prepares the statements, sets the `lock_timeout` of the phase, and runs them (`timepart__exec_direct` or `timepart__exec_as`); the lock timeouts and the number of attempts are settings (`kingres_timepart.create_lock_timeout_ms` default 5000, `lock_retries` 5); the whole call is one transaction of the caller | `:5120-5290`; `README.md:455-480` |
| F11 | The control plane: a default partition is `0A000`, which `policySQLError` turns into 409 `partition_policy_conflict`; the table listing shows whether a table has a default partition; the health problems `aheadLow`, `lastRunFailed`, `defaultPartitionPresent`, `misaligned` come from `timepart_check`; the alert `partitionsAheadLow` comes from the `ahead_low` finding | `control-plane/internal/ops/partition_policy.go:134-150`, `:319-320`; `store/pgstore/storage.go:140`; `partsched/partsched.go:36`, `:195-215`; `api/openapi.yaml:13173-13182` |
| F12 | The distributed tables are changed with the partition functions of `kingres_shard` (`create_partition`, `detach_partition`, `drop_partition`) on every node, not with the statements above | `:5170-5200` (the `v_dist` branch of `timepart_run_action`) |
| F13 | What release 0.3.1 does for issue 55 (branch `031-i55-timepart-gap`, not merged at the time of writing): in the control plane only, `ops/partition_gap.go` (`firstGap`, `coveredUntil`, `checkNoGap`, `checkStoredPolicyNoGap`, `partitionsAhead`) refuses a policy whose grid would leave a range uncovered (409 `partition_policy_conflict`, naming the range and the partitions off the grid) in the plan, in the `PUT` of an enabled policy and in the create phase of a run, and makes `health.partitionsAhead` count only the unbroken run that holds "now". It leaves three things (section 9) | handoff of the branch (`partition_gap.go:39`, `:57`, `:110`, `:173`, `:193`) |

## 3. The rule, in one table

For a table that has a policy (or is given one), and a default partition `D`:

| Situation | What happens |
|---|---|
| `D` is empty and no range to create has a row in it | The policy is accepted and runs; every partition is created as today |
| `D` holds a row whose key lies in a range that the run would create | That range is **refused** (`default_partition_has_rows`) and so are the ranges after it; the ranges before it are created; retention and conversion go on; the run is `partial`; the error names `D`, the range and the first key found (section 7) |
| `D` holds rows, none of them in a range to create | **Refused by default** (`default_partition_not_empty`) unless the setting `kingres_timepart.default_scan_max_mb` allows it (default 0: only an empty default); question Q58-1 |
| `D` cannot be locked in time | The action fails like any lock timeout (`lock_timeout: ...`), the run is `partial`, the next run tries again; nothing is half done |
| The table is a distributed table | The refusal of 0.4 stays (`0A000`, F12): the distributed path is not changed (section 8) |
| `D` is itself partitioned | Accepted under the same rules; its size is the sum of its leaves (as `convert_default_max_mb` does, `:3436-3441`) |

**What "empty at run time" means.** The policy is not refused or accepted by the content of `D` when it is **set** (the content changes after that, and an accepted policy that is refused later is the usual case). The decision is made when a run creates a partition (and is shown beforehand by the check and the plan, section 4). Setting a policy on a table with a default is therefore always accepted by the extension and by the control plane; the first run says whether the default is clear.

**The cases that are never silent.** A refused range is `failed` with the error text in the run history and the run is `partial`; the check reports it; the alert `partitionPolicyFailed` of the scheduler (already there) is raised; no rows are moved, dropped or changed by KingresDB (section 7).

## 4. The check

Three functions are added. The first two read the data; the third also locks.

**`kingres.timepart__default_state(p_parent oid, p_from timestamptz, p_to timestamptz)`** (internal, `STABLE`, `search_path` fixed as every function of the extension): for the default partition of the parent (none: returns `no_default`), reads it with `ACCESS SHARE` and returns one of `empty`, `clear` (rows, none with the key in `[p_from, p_to)` in the effective time of the key type, see `timepart__eff`), `has_rows` (at least one row in the range; the smallest key found), `not_empty` (rows, size above the setting, and no row in the range was looked for because the size forbids the scan), with the size of `D`. The two queries are `SELECT 1 FROM D LIMIT 1` and `SELECT min(key) FROM D WHERE key >= from AND key < to`. A row with a NULL key cannot exist in a range-partitioned table with a key column that is NOT NULL (the policy needs one); if the key allows NULL, such a row is in no range and the state is `not_empty`. The key column is the policy's, with the built-in operators of its type, so **no code of the owner of `D` runs**: no trigger fires on `SELECT`, an expression index is not evaluated by a scan on a plain column, and a view or a rule is not involved. **[Needs verification, test T58-6]:** a default with a hostile `SELECT` rule-like object (a row-level security policy that calls a function, a column with a function default, a generated column, an expression index on the key) runs nothing owned by its owner during the check, as a superuser caller (RLS is bypassed by a superuser) and as a role that owns the table.

**`kingres.timepart_default_check(rel regclass, as_of timestamptz DEFAULT now())`** (public, `STABLE`, the privilege of `timepart_plan`): for each partition the plan would create at `as_of`, the row `(partition_name, range_from, range_to, state, detail)` with the state of `timepart__default_state`. **The `detail` (the smallest key found, the size) is returned only to a superuser and to a role that can `SELECT` from the default**; any other caller with the plan privilege gets the state alone, so no key of a table it cannot read is disclosed (test in `timepart_default`). A pure read, no strong lock; it is what the plan, the check and the console use, and it says what a run would meet **at that moment**.

**`kingres.timepart__default_gate(p_parent oid, p_from timestamptz, p_to timestamptz)`** (internal, `VOLATILE`): `SECURITY DEFINER` with the fixed `search_path` of the extension (the lock and the read need rights that the owner, in the `direct` mode, may not have on the default), the locking one, called by `timepart_run_action` (and by `timepart_create_one`, the function behind `create_time_partitions`) **between the two statements of a create action: after `CREATE TABLE ... (LIKE ...)` and immediately before `ATTACH PARTITION`**, in the same transaction. `timepart__create_stmts` therefore returns two parts (the create and the attach), and `timepart_run_action` runs them with the gate between them in the same `timepart__exec_as` flow (or `direct`). The gate takes the locks of section 5, then asks `timepart__default_state`, then raises (section 6) for `has_rows` and `not_empty`. Because the locks are held to the end of the transaction, a row that a writer routes to the default between the check and the attach cannot appear: the writer waits. Taking the lock late keeps the strong lock off the default while the new table and its indexes are built.

**The setting** `kingres_timepart.default_scan_max_mb` (integer, default **0**, range 0 to 1048576): the size of a non-empty default (the sum of the leaves, table and TOAST) up to which the extension goes on to look for rows of the range, and attaches if there is none. Zero means "only an empty default". Read with `timepart__setting_int` like `convert_default_max_mb` (`:3444`), so it is a plain custom setting (per session, role, database or server) and needs no C code. The other settings of the extension are unchanged.

## 5. Locks

What the attach takes in PostgreSQL, **[Needs verification, test T58-1]** (the behaviour is documented for `ALTER TABLE ... ATTACH PARTITION` and is the basis of F2's hint and of the README text of F5; the tree does not contain PostgreSQL's documentation in the form of a test, so the test settles it on 18 and on 19, with `pg_locks` from a second session while the attach waits): the parent in `SHARE UPDATE EXCLUSIVE`, the new table in `ACCESS EXCLUSIVE`, and, **if the parent has a default partition**, the default in `ACCESS EXCLUSIVE` for the time it takes to check that it holds no row of the new range. `CREATE TABLE ... PARTITION OF` takes `ACCESS EXCLUSIVE` on the parent (F4, which is why the extension uses `LIKE` and `ATTACH`).

**Order, so that the gate cannot deadlock the attach.** The gate takes the locks in the order the attach does: (1) `LOCK TABLE parent IN SHARE UPDATE EXCLUSIVE MODE` (taken by the gate if the create statement has not taken it already), then (2) `LOCK TABLE D IN ACCESS EXCLUSIVE MODE` (or, for a partitioned `D`, the same on its root; the locks of the leaves follow the attach's own order, **[Needs verification, test T58-2]**), both under the `lock_timeout` the action has already set (F10), both held to the end of the transaction, so the attach that follows finds them. A session that holds the parent in `SHARE UPDATE EXCLUSIVE` (another attach, a `VACUUM` or `ANALYZE` of the parent) makes the first lock wait or fail exactly as the attach would have: the same `lock_not_available` path of F10, the same retries.

**Who waits, and for how long.**

| Session | Effect while the gate and the attach hold the lock on `D` | Duration |
|---|---|---|
| a writer whose row is routed to `D` (a stray row; the case the default exists for) | waits for the lock (its own `lock_timeout` applies) | the check and the attach: milliseconds for an empty `D`; the scan of `D` for a non-empty one allowed by the setting |
| a writer routed to another partition | not blocked (tuple routing opens the partitions it needs) **[Needs verification, T58-3]** | none |
| a reader of the parent that cannot prune `D` away (no condition on the key) | waits (it needs `ACCESS SHARE` on every partition) | as above |
| a reader that prunes `D` away | not blocked | none |
| another run of the same table | cannot exist: the row lock of `timepart_lock` is held (`timepart__claim`, `:2034`) | |

The gate sits between the create and the attach, so the lock on `D` is held for the gate's own queries and the attach, not for the build of the new table; the window is the attach's own plus one `EXISTS` query. The tables that the parent has a foreign key to take `SHARE ROW EXCLUSIVE` during the attach (README, "Locks"): the test T58-2 uses a parent with a foreign key and with two concurrent runs, because "the gate cannot deadlock the attach" is claimed only for the lock order tested there. The gain over the present refusal is not a smaller lock but the permission to take it, which is exactly what the owner decided.

**The scan of a non-empty default** (only when the setting allows it) is a sequential scan under `ACCESS EXCLUSIVE` and is bounded by the **action timeout** (`statement_timeout` that the driver sets, `timepart_action_timeout`, default 300000 ms) and by the size the setting allows. The README states the figure in megabytes and the rough time on the reporter's hardware only after the test T58-4 measures it.

**`DETACH PARTITION ... CONCURRENTLY`.** PostgreSQL refuses it for a parent that has a default partition **[Needs verification, test T58-5, on 18 and 19]**. The extension never uses it (F6), so retirement is unchanged: a plain `DETACH PARTITION` under `ACCESS EXCLUSIVE` on the parent for the time it waits and works, bounded by `retire_lock_timeout_ms`. What changes for a person: a table that has a policy **and** a default cannot have a partition detached concurrently **by hand** either, and the README and the guide say so next to the rule. Nothing in KingresDB is blocked by this (`retention_action = 'detach'` uses the plain form). A table that already has a half-detached partition (`pg_inherits.inhdetachpending`, left by a concurrent detach that was cancelled) and then gets a default is a case for the test T58-5 as well: PostgreSQL may refuse to add the default while the detach is pending, and the check must report what it finds.

## 6. The error

Both refusals are `RAISE EXCEPTION` with `ERRCODE = '55000'` (`object_not_in_prerequisite_state`), so that `policySQLError` of the control plane does not mistake them for the `0A000` of an unsupported table, and with the message beginning with a fixed prefix (the style of `conversion_refused:` and `owner_code_not_trusted:`):

```
default_partition_has_rows: the default partition "rd_default" of public.rd holds a row of the range
  [2027-01-01, 2027-02-01) (the smallest key found is 2027-01-03 10:12:00+00); the partition
  "rd_y2027m01" was not created
HINT: Move the rows to the partition they belong to: detach the default partition, create the
  partition, copy the rows into it, delete them from the default, attach the default again. Or create
  partitions earlier with a larger create_ahead so that no row reaches the default. See "Default
  partition" in the README of kingres_timepart.

default_partition_not_empty: the default partition "rd_default" of public.rd holds rows (12 MB) and
  kingres_timepart.default_scan_max_mb is 0; the attach of "rd_y2027m01" would scan it under ACCESS
  EXCLUSIVE
```

In a run the text is the `detail` of the action (`failed`). The console and `kingres-cli` show it as it is. **KingresDB does not move the rows.** A helper that does the recipe in one call would be a data-moving operation on a table of the user, with the locks of a detach and a copy, and is not part of this design (section 12): the owner's rule is no silent data loss, and a move is the kind of step a person decides.

## 7. In a run

**At the start of the run** (`timepart__begin_run`, in the `BEGIN ... EXCEPTION` block of F9): for the create rows of the plan, in order, `timepart__default_state`. The **first** range that is `has_rows` or `not_empty` is a **blocked range**. The create phase then creates the ranges **before** the blocked one, never one after it (a partition after a blocked range would leave a hole, the reason of the gap guard of 0.3.1), and records the blocked range as an action `failed` with the error of section 6 and the later ranges as `skipped` naming it. **Retention and conversion run as usual** (a stray row far in the future must not stop old partitions from being retired, which would fill the disk, nor let the table grow its default for want of the partitions that are not blocked). The run ends `partial`, the error is in the run history, the check and the alert report it. This is the owner's "refuse the run when the default holds rows of the new range", read as: **refuse to create the blocked range and everything after it, and nothing else**; the literal reading (nothing of the run is done) would stop retention and conversion for months because of one bad row, and is offered as question Q58-3 with this scoped reading as the default. The pre-check reads with `ACCESS SHARE` only and is bounded by the lock timeout of the phase.

**At each create action** (`timepart_run_action`): the gate of section 4. It covers the row that arrives in `D` after the start of the run. A refusal here fails **that** action (`failed`); the later ranges of the run are then recorded `skipped` as above.

**What is not done in either place:** no row is moved or deleted; the default partition is not detached, attached or changed; no partition is created "around" the rows.

**The scheduler.** A run that is `partial` for this reason is, for the scheduler, a failed run like any other: one alert `partitionPolicyFailed` per table (the existing alert, `AlertPolicyFailed` in `partsched.go:37`), cleared by the first run that succeeds; no new alert kind. The text of the alert is the first line of the error.

**The ordinary case stays cheap.** An empty `D` costs `LIMIT 1` on `D` plus two lock requests per created partition; a policy that creates one partition a month does this once a month. A table without a default partition does not call the gate at all (`r_default IS NULL`), so the code path of the tables that exist today is unchanged.

## 8. Interplay

- **Columnar conversion.** The default partition is never converted (F7 and F3: `NOT c.is_default` in the candidates, and the refusal `is the default partition`); this stays, and the issue's "a DEFAULT partition cannot be converted" is answered by the documentation, not by a change: a default is a catch-all for rows that belong nowhere and is not a candidate for compression by age. The conversion of an **ordinary partition** of a table with a default already attaches the copy under `ACCESS EXCLUSIVE` on the default and refuses when the default is larger than `convert_default_max_mb` (F7). The setting `default_scan_max_mb` does **not** apply to a conversion: the two settings are for two operations and stay separate (a conversion attaches a copy whose rows are the partition's own, and `convert_default_max_mb` keeps its meaning; a creation attaches an empty table). The README explains both side by side. A policy that converts old partitions on a table with a default therefore works when the default is empty or smaller than 256 MB, as it does today for a table with a policy added before a default.
- **Retention.** Unchanged (F6). Detaching or dropping an old partition does not move rows into the default; **new** writes with an old key then route to the default (the range has no partition any more), which is how a default fills up with late rows and why the gate matters: the next creation never meets old ranges (the policy does not create cells in the past), so late rows do not block it unless they carry a **future** key.
- **A future key in the default.** A row whose key is in the future and in no partition (a bad clock, a wrong year) goes to the default and blocks the creation of its range when the policy comes to it, months later. The refusal then names the row's key, which finds the cause. This is the case the owner's decision protects: nothing is attached over it and nothing is deleted.
- **Misaligned partitions.** Unchanged (`timepart__misaligned` ignores `D`, `:1030`).
- **Adoption of a policy from a backup** (`timepart_adopt`, F2): the refusal of a table with a default (`:1923-1924`) is removed; the adoption does not read the default's content.
- **`timepart_check`.** `default_partition_present` becomes two findings, `default_partition_has_rows` (a range inside the horizon has a row in `D`) and `default_partition_not_empty` (rows above the allowed size), both for ranges inside the next `create_ahead`; a default that is empty or clear is **not** a finding. The old code stays in the enum of the contract for databases whose extension is not yet updated.
- **Distributed tables.** The distributed path creates a partition on every node with `kingres.create_partition` of `kingres_shard` (F12), and the leaves are checked by that function, not by `ATTACH PARTITION` in this extension. Whether a default on a distributed table behaves the same on every node is not known and is not designed here: the refusal stays for them (message and hint updated to say so), and the question is left to a later change that tests it ([Needs verification, test T58-7]).
- **A default that is added after the policy** (F5) is the case this design makes first class: the run's own checks replace the accident of PostgreSQL's error.

## 9. What 0.3.1 left of issue 55, joined to the same version (decided, Q58-2)

0.3.1 closes the gap in the control plane only (F13). Three things need the extension and are proposed for the **same new version**, because they are in the same functions (`timepart_check`, `timepart_plan`, `timepart_begin_run`) and one upgrade script is cheaper and safer than two (**proposal**; question Q58-2 asks the owner):

1. **`kingres.timepart_check`** measures `ahead_low` from the end of the last partition (F8). New: from the end of the **unbroken run of partitions that holds the effective "now"** (`timepart__covered_until`), and a finding `gap_ahead` for a range inside `[now, now + create_ahead]` that no partition holds, naming the range and the partitions off the grid. **The alert `partitionsAheadLow`** (`partsched.go:36`, `:195-215`) reads the `ahead_low` finding, so it is corrected by the same change and needs no code of its own; its text names the gap.
2. **Runs started from SQL.** `timepart_begin_run` (and with it `CALL timepart_run`) gets the guard of 0.3.1: when the grid of the policy would leave a range uncovered (existing partitions with other bounds overlap a cell), the run is **failed before any action** with `partition_grid_conflict: ...` in the manner of F9; `timepart_plan` shows the hole as an informational row of kind `gap` (it is not an action and is not recorded in `timepart_run_action_data`, whose `kind` is constrained, `:200`). `create_time_partitions` gives a `WARNING` and goes on (it is a manual call that is told what to create, and refusing it would break callers).
3. **One implementation.** The rule is in SQL as `kingres.timepart__first_gap(p_parent oid, p_after timestamptz, p_before timestamptz)` and `timepart__covered_until(p_parent oid, p_at timestamptz)`; the control plane calls them when they exist (a capability check, `to_regprocedure`, not a version number) and keeps the Go code of 0.3.1 as the fallback for a database whose extension is older. A **differential test** (T58-8) generates random sets of partitions and grids and requires the Go and the SQL answers to be equal, so the two cannot drift.

A table with **both** a default and a hole is the worst case: the rows of the hole go to the default and then block the creation of the missing range. The gap guard refuses the run first, and the message names both.

## 10. Control plane, contract, console, CLI

- **Control plane.** `policySQLError` keeps `0A000` for distributed tables and a table that cannot have a policy, and no longer meets it for a default. The new refusals are `55000` with the two prefixes; a run's `error` and an action's `detail` carry them. `healthProblems` (`partition_policy.go:320`) gets `default_partition_has_rows` -> `defaultPartitionHasRows`, `default_partition_not_empty` -> `defaultPartitionNotEmpty`, `gap_ahead` -> `gapAhead`. The plan (`GET .../partition-policy/plan`) calls `timepart_default_check` and `timepart__first_gap` when they exist. Before the extension is updated in a database, the control plane answers as in 0.3.1 (the default is refused, the text says that the extension update allows it: the operation `updateDatabaseExtension` with its restore point).
- **Contract** (one revision, placeholder `0.x.0`; additive): `PartitionPolicyHealth.problems` gets the three members; `PartitionPolicy` gets `defaultPartition` (`{ name, state: none|empty|clear|hasRows|notEmpty|unknown, detail }`, `null` when there is none); the plan rows get `defaultPartition` (the state for that range) and a row kind `gap`. No new operation, no new problem code (`partition_policy_conflict` is returned for a distributed table and the gap as before). The description of `partition_policy_conflict` stops listing "a default partition".
- **Console.** The policy page shows "Default partition: `rd_default` (empty / holds rows of the range of March / holds rows)" and, for a blocked range, the message of section 6 with the recipe; the plan preview marks the blocked rows; the table list keeps its chip. The form no longer says that a default partition forbids a policy.
- **kingres-cli.** `table partition-policy show` and `plan` print the same fields (the commands exist for the policy; the golden files change), and `kingres-cli` has nothing else to add (no new operation).
- **Documents.** `contrib/kingres_timepart/README.md` ("Default partition", the settings table, `timepart_default_check`, `timepart_check`), [guide/limitations.md](../guide/limitations.md) and the operator guide (the 0.3.1 paragraphs are replaced), the CHANGELOG.

## 11. The extension version, the scripts and the tests

**Version.** `kingres_timepart` `0.<next>` (placeholder, expected **0.5**, taken at merge from the table of [releases-0.3-0.4-integration.md](releases-0.3-0.4-integration.md) 2.3). Files: `kingres_timepart--0.4--0.5.sql` (the upgrade, with the schema check block that every script starts with), `kingres_timepart--0.5.sql` (the install script, **generated** by `mk-install-script.sh` from the 0.4 install script and the upgrade, the existing mechanism: the generator and `t/012_install_script_current.pl` change from 0.4 to 0.5, and the 0.4 script is then released and not generated any more), `kingres_timepart.control` (`default_version`), the `DATA` lists of `Makefile` and `meson.build`, the new regression test in both build files. **One source for both majors** (the standing rule, [ADR 0023](../adr/0023-one-extension-source-for-several-majors.md)): the extension is SQL; the script is the same on 18 and 19, no `PG_VERSION_NUM` appears in it, and a difference between the majors in PostgreSQL's own messages is handled by the tests comparing the SQLSTATE and the prefix of our message, never PostgreSQL's text.

**Tests (built and run on PostgreSQL 18 and 19, private installs):**

| Test | What |
|---|---|
| `sql/timepart_default.sql` (pg_regress) | the policy is accepted with an empty default; a run creates; a default with a row in the range refuses the run at the start with the text of section 6, nothing created; a default with a row elsewhere refuses by default and passes with `default_scan_max_mb`; a partitioned default; `timepart_default_check` for each state; `timepart_check` findings; `timepart_adopt` with a default; a distributed table still refused (messages only, outputs compared with `VERBOSITY` set so that PostgreSQL's wording is not in the expected file) |
| `t/013_default_partition_locks.pl` (TAP) | T58-1 to T58-5 with `pg_locks` and concurrent sessions: the locks the attach and the gate take and their order; a writer routed to the default waits and one routed elsewhere does not; a reader that prunes does not wait; two runs and a `VACUUM` of the parent; `DETACH ... CONCURRENTLY` refused with a default and the half-detached case; the action timeout on a large default |
| `sql/upgrade.sql` | an upgrade from 0.1, 0.2, 0.3 and 0.4 to the new version gives the catalog the install script gives (the existing comparison), the policies and history kept, a default partition accepted after the upgrade |
| `t/012_install_script_current.pl` | the committed install script is what the generator writes |
| the differential test T58-8 | the SQL gap functions against the Go code of `partition_gap.go` on a generated corpus (a Go test with a private PostgreSQL) |
| control plane (Go) | the policy `PUT`, the plan and a run on both majors with the extension updated and with it not updated; the health problems; the alert |
| web and CLI | the policy page, the plan preview, the golden files |

**Rollout.** The package carries the new scripts; the extension is updated in a database by the existing operation (`updateDatabaseExtension`, which takes a restore point first) or by `ALTER EXTENSION ... UPDATE`; nothing happens by itself at the upgrade of the package (the standing rule). Until a database's extension is updated, its behaviour is that of 0.4 and the control plane says so.

## 12. Owner questions and what is not done

- **Q58-1**: a default that holds rows but none in the new range. The default of this design **refuses** (size limit 0); the alternatives are to accept it up to a size set by the administrator (recommended as the setting, with the default 0 kept), or to accept it always.
- **Q58-3**: whether a blocked range stops the whole run (the literal reading of the decision: nothing is created, retired or converted) or only the creation of that range and the ranges after it (**default of this design**, section 7).
- **Q58-2**: the release of the new extension version (**proposal 0.4.0**; the owner did not set it) and whether the leftovers of issue 55 join it (**proposal: yes**, one version, one upgrade script).
- **Not done:** no helper that moves the rows (section 6); no `retention_action` that touches the default; no conversion of a default; no change for distributed tables (section 8); no new alert kind; no automatic update of the extension.

## 13. Relies on, and affects

| Design | What |
|---|---|
| The integration plan | an extension-version row for `kingres_timepart` (one line, taken at merge in turn with the others; no other phase changes this extension), a contract revision, no migration, no exclusion row (the policy runs are existing `partition.maintain` tasks), build order in 6.3 |
| Phase 20 (warm-up) | none; its resolver already keeps the default partition ([`warmup/local/resolve.go:311`](../../control-plane/internal/warmup/local/resolve.go)) |
| Phase 22, 23 | a backup or a clone carries the extension's tables; the policy of a table with a default is restored as it was. No change |
| Issue 55 (0.3.1) | the Go guard stays as the fallback and as the second implementation of the differential test |

## Owner decisions of 2026-12-06 (Q58-1, Q58-2, Q58-3)

The owner answered the questions of this design on 2026-12-06, each as the design recommended. The ids are kept for traceability; where the text above says "default of this design", "proposal" or "question", the answer below is now the decision.

| Id | Decision |
|---|---|
| Q58-1 | **Decided: a default that holds rows but none in the new range is refused by default, and allowed by `kingres_timepart.default_scan_max_mb` (default 0).** |
| Q58-2 | **Decided: the new `kingres_timepart` version ships in release 0.4.0, and the leftovers of issue 55 (`timepart_check`, the `partitionsAheadLow` alert, runs started from SQL) are in the same version.** The release is the owner's decision, not a proposal. |
| Q58-3 | **Decided: a blocked range stops only the creation of that range and of the ranges after it;** retention and conversion go on; the run is `partial` (section 7). |
