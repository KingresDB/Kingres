<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Phase 8 gate: P8-M (model) and P8-S (spike)

Against the decision gate of [phase8-atomic-visibility.md](../../docs/design/phase8-atomic-visibility.md)
section 13 (design revision 07ec1c1338). The model is in this directory, the spike in
[../phase8-spike](../phase8-spike/README.md). Stock PostgreSQL 18.7 and 19.0, cassert builds, no server
patch, `contrib/kingres_shard` read only.

| Criterion of the gate | Result | Evidence |
|---|---|---|
| The snapshot swap works on PG18 and PG19 with cassert, no leak | **PASS, with a correction of the design** | the hook must also replace the top of the active-snapshot stack (F-S1); 11 checks PASS on both majors, no warning, no assert |
| The candidate is registered; parallel query under the swap | **PASS** | `swap-parallel-query`, `parallel-workers-launched-under-swap` (Gather, workers launched, candidate result) |
| `EXPLAIN` and `EXPLAIN ANALYZE` behave | **PASS** | `explain-analyze` |
| Cursors refused; portal run in pieces | **PASS** | `cursor-refused`, `portal-chunked-run-swapped` |
| The report equals the helper snapshot's own content | **PASS** | `helper-report-equals-snapshot`, `local-spi-under-candidate` |
| Pending transactions found by the report | **FAIL as written, repair verified** | a prepared transaction can be invisible and not in `xip` (F4 of the model, F-S2 of the spike); with the invisibility rule `prepared-not-in-xip-but-invisible` PASS |
| The sender registry is complete and the guard works | **PARTIAL** | the registry is listed below (read only); the runtime guard and the build-time registry test belong to P8-2 and are not built |
| The model passes with all mutants m1 to m26 caught | **PASS with a note** | the protocol has no violation in any scenario; 23 of 26 mutants are caught alone, m7, m11 and m16 are masked by a redundant rule and caught together with its removal; details in the README |
| The harness (P8-T) catches the broken builds | **NOT DONE** | out of this task |
| Level 3 | dropped from the release by the design; m18 caught | model |
| Cost of one more round trip | measured | 0.06 to 0.15 ms loopback for the round trip, 0.6 to 1 ms for the spike's unoptimised report (spike README) |
| `CLOCK_BOOTTIME` against `CLOCK_MONOTONIC` on suspend | **not testable here** | both readable and equal (0.000 s); needs a VM-pause nemesis in P8-T |
| The loopback helper fallback | not needed | the swap works |

## Findings that change the design

1. **F-S1 (spike).** The hook must pop the active-snapshot entry and push the candidate; swapping only
   `queryDesc->snapshot` trips `Assert(GetActiveSnapshot() == queryDesc->snapshot)` (`execMain.c:151`
   PG18, `:153` PG19) and the one in `ExecutorRun` (`:325`, `:336`). Design 1.2 item 1 and review say the
   active stack is not what matters: it is.
2. **F4 / F-S2.** Pending from `xip` is unsound: an xid at or above `xmax` is invisible and not in `xip`.
   Pending must be "invisible in the snapshot" (prepared now, or a row in the latest snapshot).
3. **F1.** Retention vs. open snapshots (delete only below every open snapshot's xmin).
4. **F2.** A group must be ready for more than `slop` before a round counts it.
5. **F3.** The report reads `ready` also at the call, and the row cap marks the cluster not ready before it
   removes.
6. **F5.** Where `parts` of a prepared transaction come from is not specified.
7. The masked mutants (m7, m11, m16) show which rules are redundant: the invisibility rule makes the
   fresh-visibility hazard (m7) and the level 3 age hazard (m18) harmless, and the promotion-not-ready rule
   makes the node-id hazard (m16) harmless; the design may keep both rules as defence in depth.

## Sender registry (read only, `contrib/kingres_shard/src` at this branch)

`kingres_shard_get_conn` (`node_conn.c:990`) has 31 call sites outside its definition, in 13 files.
`kingres_shard_begin_xact` (`node_conn.c:1430`) is called directly at two **read** sites:
`fragment_scan.c:521-522` (the remote fragments of the distributed scan and its pushdown; the
repartitioned join is called from this path) and `remote_scan.c:581-584` (the remote scan); and through
`kingres_shard_begin_write_xact` (`node_conn.c:2554`) at 21 **write** sites in 9 files (`batch_sender.c:666`,
`bucket_move.c:1348`, `copy_routed.c:216`, `dist_table.c:867,1019,1209`, `failover.c:648,704,823`,
`fanout.c:939,1124,1257`, `node_admin.c:374,409,472,1580,1760`, `rebuild.c:409,499,543`, `utility.c:2562`).
The remaining `get_conn` sites are administration, failover, recovery, term and DDL paths that run
statements outside a covered `SELECT`. So the covered statement's read senders are **two** (`fragment_scan.c`
and `remote_scan.c`), which is fewer than the design lists (`batch_sender.c`, `copy_routed.c`, `fanout.c`
write). The role argument and the guard of design 4.4 therefore touch two read call sites; the guard
that turns any read through a non-helper session into an error is still to build (P8-2).

## Recommendation

**P8-1 may start** once the design text takes the six findings above (F-S1, F4, F1, F2, F3, F5), because
each one changes what P8-1 writes: the report function (F4, F2, F3), the garbage collector (F1), the gid or
the row format (F5), and the hook of P8-2 (F-S1). The model and the spike are ready to re-run against the
revised text (`go run . -all`, `test/run.sh`). Not yet done and still gating P8-2 onward: the harness P8-T
with its negative controls and the runtime sender guard.
