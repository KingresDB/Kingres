<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Phase 8 spike (P8-S): the snapshot swap, the report, the helper session

A scratch PostgreSQL extension, `av_spike`, that answers the questions of
[the phase 8 design](../../docs/design/phase8-atomic-visibility.md), section 11 item 4, on stock
PostgreSQL 18.7 and 19.0, **cassert builds**, with no change to the server and no change to
`contrib/kingres_shard`.

**Where and why.** It lives in `kingres/research/phase8-spike/`, outside `contrib/`, so that it
cannot be picked up by the product build and does not touch the files that the phase 15 and joins lines
change. Build by hand with PGXS against a private install:

```
make PG_CONFIG=<install>/bin/pg_config install
test/run.sh <install> <work dir> <port>      # one line per check: PASS / FAIL
```

Version differences are confined to `src/pg_compat.h`; the spike found none in the APIs it uses.

## What the hook does (and the first finding)

`ExecutorStart_hook` (chained) replaces the statement snapshot of a top-level `SELECT` by a **candidate**
snapshot that was captured earlier in the same transaction (`av_capture()`: `GetLatestSnapshot()`
registered with `TopTransactionResourceOwner`). Nesting level 0 is counted with `ExecutorRun_hook`;
`DECLARE CURSOR` is seen with `ProcessUtility_hook` and refused.

**Finding F-S1 (corrects 1.2 item 1 of the design and the review).** Replacing only
`queryDesc->snapshot` is **not enough**: `standard_ExecutorStart` asserts
`GetActiveSnapshot() == queryDesc->snapshot` (`execMain.c:151` PG18, `:153` PG19) and
`standard_ExecutorRun` asserts `GetActiveSnapshot() == estate->es_snapshot` (`:325`, `:336`). The first
version of the spike, which swapped only `queryDesc->snapshot`, died on the first assert (`TRAP: failed
Assert("GetActiveSnapshot() == queryDesc->snapshot")`). The working sequence is: register the candidate
for the query descriptor, **pop the active-stack entry the caller pushed, unregister the old snapshot, push
the candidate** (the stack stays balanced for the caller's own pop, in `PortalStart` and
`ExplainOnePlan`), then call the standard start. The candidate is registered, so `PushActiveSnapshot`
uses it without a copy, and `es_snapshot` and the active snapshot are one pointer (the assert of
`execParallel.c`). The hook checks `GetActiveSnapshot() == queryDesc->snapshot` first and does nothing
(counts a mismatch) otherwise.

**Finding F-S2 (the pending rule).** A prepared transaction can be invisible in a snapshot and **not in its
`xip`**: `xip` lists only the transactions in progress with an xid below the snapshot's `xmax`, and
`xmax` is the latest completed xid plus one, so a prepared transaction whose xid is above every completed
one has `xid >= xmax`. The check `prepared-not-in-xip-but-invisible` shows `xip` empty while the prepared
transaction is invisible. A report that takes pending transactions from `xip` (design 4.2) misses them.
The model (`../phase8-model`) shows the fracture; the repair is to take every prepared transaction that is
**invisible in the snapshot** (`pg_visible_in_snapshot`) and, for the gap case, every `dtx_member` row
that is visible with the latest snapshot and invisible in this one.

## Checks (all PASS on PG18.7 and PG19.0, cassert, no warning in the server log)

| Check | What it shows |
|---|---|
| `swap-seqscan` | the swapped statement reads the candidate's state; with `av_spike.swap = off` it reads the new state |
| `swap-parallel-query` | `Gather` plan, result of the candidate state, no assert (`execParallel.c`) |
| `parallel-workers-launched-under-swap` | `Workers Launched: 2` under the swapped snapshot, result of the candidate |
| `explain-analyze` | `EXPLAIN` and `EXPLAIN ANALYZE` run under the swapped snapshot (rows of the candidate, heap fetches count the invisible row) |
| `cursor-refused` | `DECLARE CURSOR` is not swapped, the next plain `SELECT` is |
| `no-snapshot-leak` | 300 nested queries by `DO`, commit, rollback, an aborted transaction, a second capture: no leak, no warning, no assert |
| `portal-chunked-run-swapped` | a portal run in pieces (psql 18 `FETCH_COUNT` uses the chunked rows mode of the extended protocol, not a cursor) uses the swapped snapshot |
| `helper-report-equals-snapshot` | a `REPEATABLE READ READ ONLY` helper: the report computed in the snapshot equals the content a later query in the same snapshot sees, after another session committed a row |
| `local-spi-under-candidate` | `SPI_execute(read_only = true)` under the pushed candidate sees the candidate's content (the local group's report) |
| `pending-prepared-and-gap-lookup` | a prepared transaction is listed by gid prefix without a row; after its commit the old snapshot lists nothing (so the gap lookup by xid with `GetLatestSnapshot()` is needed) and does not see the row |
| `prepared-not-in-xip-but-invisible` | finding F-S2 |

## Cost of one more round trip

`pgbench -n -c 1 -T 4`, three runs each, PG18 cassert build (so absolute numbers are pessimistic),
loopback on one machine, `fsync = off`:

| Script | Unix socket | TCP 127.0.0.1 |
|---|---|---|
| `SELECT 1` (one round trip, nothing else) | 0.06 to 0.09 ms | 0.11 to 0.15 ms |
| `BEGIN RR READ ONLY; SELECT * FROM av_report(); COMMIT` (one round trip, the spike's report on an empty table) | 0.86 to 1.03 ms | 0.61 to 0.76 ms |
| `SELECT count(*) FROM t WHERE id < 100` | 0.21 ms | 0.20 to 0.27 ms |
| same, with `BEGIN RR READ ONLY` and `COMMIT` around it, one round trip | 0.25 to 0.29 ms | 0.18 to 0.26 ms |
| report plus the same select, one round trip | 0.75 to 0.77 ms | 0.68 to 0.72 ms |
| report on a member table of 3 000 rows (the spike scans the whole table) | 2.4 to 2.5 ms | |

So the **round trip itself is 0.06 to 0.15 ms on loopback** and the extra latency of a covered statement on
a real network is one round trip plus the execution of `av_report`. The spike's `av_report` is a plain SQL
function that scans the whole member table and `pg_prepared_xacts`, so its 0.6 to 1 ms (2.4 ms at 3 000
rows) is an upper bound for what the product's report, an index range scan over the last `Wt`, will cost;
the product measurement of design section 6 replaces these figures.

## Not tested here

- `CLOCK_BOOTTIME` against `CLOCK_MONOTONIC` across a suspend: the host cannot be suspended by this run.
  Both clocks are readable and equal on this machine (difference 0.000 s after 411 852 s of uptime). The
  behaviour on suspend is the documented one of Linux (`CLOCK_MONOTONIC` does not count it,
  `CLOCK_BOOTTIME` does); the harness P8-T needs a VM-pause nemesis.
- The loopback helper session (the design's fallback): not needed, the swap works.
