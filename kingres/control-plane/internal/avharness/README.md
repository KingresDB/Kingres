<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# avharness: the test harness of phase 8, part 1 (atomic visibility)

A Jepsen-style harness for KingresDB clusters: a workload of distributed transactions and cross-group reads, a
checker of the recorded history, faults (nemeses) that run beside the workload, and negative controls that prove
the harness can see the anomaly it exists for. Design: `docs/design/phase8-atomic-visibility.md` (sections 9.1 and 11).

## What it detects

The anomaly of the phase is the **fractured read**: one read statement sees a distributed (two-phase commit)
transaction at some of its participant groups and not at others.

Every write is one distributed transaction that inserts rows with **unique keys** into the distributed table
`av_rows (k, tx, part)`, one or more rows in each of two to four groups (the keys are chosen from the catalog's bucket
map, so the groups are known). Some writes are followed by a **retire**: a distributed delete of every row of an
earlier write (this tests that a delete appears atomically too). A read returns, per transaction value, the keys it
saw. A transaction seen with only some of its planned rows is a fracture. Statement shapes: reads `window`
(aggregate), `scan` (plain rows), `ordered` (a sort under the aggregate), `keys` (point reads of the keys of recent,
including in-flight, transactions); writes `multirow`, `statements` (one INSERT per row), `autocommit` (no BEGIN),
`unnest`. Every client uses one node's entry point; clients are spread over all nodes, so every node is an origin
and a coordinator.

### The checker (`checker.go`), exactly

Violations (the history is invalid):

| Kind | Meaning |
|---|---|
| `FRACTURED_READ` | one read saw a transaction at some of its groups and not at others (also for a retire: a delete visible at some groups only) |
| `TORN_GROUP_READ` | one read saw some but not all rows of a transaction at one group (a group is one PostgreSQL instance: a bug below the protocol) |
| `ABORTED_READ` | a read saw a transaction that certainly did not commit |
| `UNKNOWN_VALUE`, `FUTURE_READ`, `DUPLICATE_VALUE` | a read saw a value the history never wrote, a write before it was invoked, or a key twice |
| `STALE_READ`, `REGRESSED_READ`, `RESURRECTED_ROWS` | a read that began after a write (retire) was acknowledged missed it (saw the deleted rows); a transaction seen in full by an earlier read is gone. `StaleAsInfo` makes the first two information (runs with asynchronous standbys) |
| `LOST_WRITE`, `LOST_DELETE`, `PARTIAL_FINAL_STATE` | after the faults are healed and recovery ran, an acknowledged write is missing (wholly or partly), a retire did not stay, or an indeterminate write has only some of its rows (the design's stated exception, a lost part after an asynchronous failover, is exactly this) |
| `HARNESS_ERROR` | a transaction value or a key was planned twice: the run proves nothing |

Information only (never makes a history invalid):

| Kind | Meaning |
|---|---|
| `CAUSAL_INVERSION` | a read saw transaction B and not A, though A was acknowledged before B began (and after the read began). **Causal order across groups is not promised** (design 3.3, anomaly B); it is counted so that nobody mistakes it for a defect |
| `INDETERMINATE_WRITE_SEEN` | a read saw a write whose outcome is unknown (an error at COMMIT, a lost connection) |

An operation is **ok** (the commit was acknowledged), **fail** (it certainly did not commit: an error before COMMIT was
sent, rolled back) or **info** (unknown: an error of COMMIT or of an autocommit statement, a lost connection, a timeout).

**Not checked:** serializability, snapshot isolation, write skew and other anomalies of the isolation levels,
phantoms, the order of two transactions that overlap in time, the effects of indeterminate writes beyond their
atomicity in the final state, reads on standbys. Elle-style list-append was not used: it checks serializability
dependency cycles, which the design does not promise; unique-key inserts give the exact atomicity check at lower cost.

The report (`Check` returns it; `String()` prints it) has the counts per kind (exact), a few examples per kind, and
the statistics: operations by outcome, `ReadsWithFracture`, `FracturedTxs`, **`FractureRate`** (fractured reads / ok
reads), and `MultiGroupWritesOK`.

## Negative controls (the harness must be able to fail)

1. `checker_test.go`: seeded synthetic histories with a known fracture (every direction, a retire, a torn group),
   every classic violation, and the causal case that must stay information.
2. `workload_test.go`: a fake in-memory store (`MemStore`) whose commits become visible group by group must be reported
   for every statement shape; the same workload on its atomic mode must be clean; each switchable bug (lost write,
   aborted read, duplicate row, lost part) has its detector.
3. `cluster_test.go` `TestNegativeControlConcurrency` and `TestNegativeControlHeldInDoubt`: against a build **without
   atomic visibility** (kingres-18 today, ADR 0009) the harness must report fractures on the real cluster, by plain
   concurrency and, deterministically, by holding a transaction between the local commit and the others' COMMIT PREPARED.
   `KINGRES_AV_EXPECT=fractures` (default) makes a run with none a failure; `KINGRES_AV_EXPECT=none` is for a build with
   the protocol switched on and makes any fracture a failure. The design's broken-build controls (one mutant of the
   protocol per precondition, 11.3) are added by P8-1 and later on top of this.

## Running

Unit tests (no cluster, any platform): `go test ./internal/avharness`.

Cluster tests, in WSL, from `kingres\control-plane` in PowerShell, with your own installation of the five extensions
(`cp -a` of a PostgreSQL installation, then `kingres/dev/ext.sh <ext> sync clean build install` with `KINGRES_PG`):

```
.\scripts\run-integration.ps1 -Lane pt1 -Install ~/kw-p8t/pg18 -Packages ./internal/avharness [-Run 'NegativeControl']
.\scripts\run-integration.ps1 -Lane pt2 -Install ~/kw-p8t/pg19 -Packages ./internal/avharness
```

`-TestEnv 'KINGRES_AV_SECONDS=60'` sets the length of the main workload; `KINGRES_AV_HISTORY_DIR` keeps the history
files (JSON lines; otherwise they are inside the cluster directory and removed with it). Check one afterwards with
`go run ./internal/avharness/cmd/avcheck history.jsonl`. The cluster tests wait while a `bin-rg*` or `bin-p15*` release
gate runs on the machine.

## The nemeses (`nemeses.go`) and what works here

Run by a `Schedule` (random or sequential, each fault held for a time, healed, and healed at the end of the run); each
start and stop is an event of the history.

| Nemesis | What it does | Environment |
|---|---|---|
| `KillKingresd(i)` | kill -9 of kingresd, restart when healed (the instance keeps running) | works |
| `KillInstance(i)` | kill -9 of the postmaster; waits for the instance to return, bounces kingresd after 40 s | works |
| `PauseInstance(i)` | SIGSTOP of every process of the instance (cuts the data plane of that node), SIGCONT | works |
| `PauseKingresd(i)` | SIGSTOP of kingresd | works |
| `VMPause(i)` | `PauseInstance`, then the instance's wall and boot clocks jump forward by the pause and the monotonic clock does not: what a suspended virtual machine does to `CLOCK_BOOTTIME` and `CLOCK_MONOTONIC` | works with `Spec.TimeShim` |
| `ClockStep(i, d)` | the wall clock of the instance steps by `d` (either sign), undone when healed | works with `Spec.TimeShim` |
| `ControlPartition(side...)` | kingresd's own network faults: its internal API is blocked both ways (leases, catalog push, tasks) | works; **the PostgreSQL sessions between nodes are not cut** |
| `HoldInDoubt(p, point)` | the writer `p` holds each transaction at a commit fault point (`kingres_shard.fault_injection = '<point>:wait:<gate>'`) until healed | works |
| `KillAtPoint(p, point)` | the origin backend is SIGKILLed at the fault point once; crash recovery and kingres_shard's recovery decide the prepared transactions | works |
| `Failover(i)` | node `i` is killed and its groups fail over to their standbys through kingresd | works with `Spec.Standby` |

Fault points: `before_prepare`, `after_first_prepare`, `after_prepare`, `after_log`, `after_commit`,
`between_commit_prepared` (`contrib/kingres_shard/src/fault.c`).

**Clock shim.** `timeshim/kgtimeshim.c` is an `LD_PRELOAD` library that adds offsets, read from a mapped 24-byte file
that the harness rewrites at run time, to `CLOCK_REALTIME`/`gettimeofday`/`time`, `CLOCK_BOOTTIME` and
`CLOCK_MONOTONIC`. The instance manager starts PostgreSQL with a clean environment, so the cluster is formed with a
per-node program directory (`-pg-bin-dir`) in which `pg_ctl` is a script that loads the library and runs the real one.
No root and no change to the host. It moves the clocks of the instances only, not of kingresd (which uses the
monotonic clock for decisions, and is not under test here).

**Not possible without root:** an iptables or tc cut between PostgreSQL ports, a step of the host's real clock, a freeze
of the whole machine. `PauseInstance` is the data-plane cut available.

After a scenario `Quiesce` heals everything, runs `kingres.recover_prepared_transactions()` on every node and waits until
no prepared transaction is left; the final read then judges losses.

## What P8-1 and later need from the harness

* Set `KINGRES_AV_EXPECT=none` and have the scenario switch the database to `enforce` first (the harness has no setting
  calls yet: add them to `Form` or a `Scenario.Before` hook once the SQL/REST of P8-1/P8-4 exists).
* Add the **gap nemeses** (record off and on, restore, node added, old extension version, rows deleted by hand) and the
  readiness assertions; add **mutant builds** of the protocol as build flags with expectation "must fail".
* Add scenarios for `young` after promotion (Failover with `Spec.Standby`, already available), the retention row cap,
  and statements that must **fail** with the atomic-visibility SQLSTATEs (the harness counts a failed read as `fail`; an
  expectation on the error code needs the error text kept per class).
* `av_report` equality checks and the sender guard are not harness matters (TAP and the model).
