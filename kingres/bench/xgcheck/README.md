<!--
SPDX-License-Identifier: AGPL-3.0-only
Copyright (c) 2026, RooyeKhat Media Co
-->

# xgcheck: the independent checkers for SERIALIZABLE across shard groups (issue 99)

**Release 0.6.0 does not include `enforce`** ([ADR 0085](../../docs/adr/0085-serializable-across-shard-groups-is-kept-by-group-gates-and-an-epoch-check-in-an-opt-in-mode.md)): the value does not exist. The model (T0), the single-node runs (T2) and runs with `warn` work against it; everything that says `enforce` here needs a build that has the mode.

These tools test the design `kingres/docs/design/serializable-across-groups-issue99.md` (ADR 0085) from the design and the test plan
`serializable-across-groups-issue99-tests.md` only. They know nothing of the implementation. They run against any build that exposes the SQL surface of
section 9 of the design: the value `enforce` of `kingres_shard.serializable_across_groups`, the hint `SET LOCAL kingres_shard.cross_group = on`, and the error codes.

| Test | What | Where |
|---|---|---|
| T0 | exhaustive model of the mechanism with the 17 mutants | `kingres/control-plane/internal/xgmodel`, `kingres-xgcheck model` |
| T3 | randomized anomaly checker (Elle/Jepsen style) on a real cluster | `kingres/control-plane/internal/xgcheck`, `kingres-xgcheck run` |
| T4 | fault tooling (code only; the fault runs are paused until the owner allows them) | `faults.sh`, `faults/*.sh`, `kingres-xgcheck proxy` |
| T6 | the bound run against `enforce` (an owner or main-session step, after the implementation is merged) | this file, "The T6 bound run" |

T1 (the extension's own tests) is not part of this tool set. T2 is `single-node.sh` (`kingres-xgcheck run -plain`); T5 is `-move-every`.

## Build

```
cd kingres/control-plane
go build -o "$BIN/kingres-xgcheck" ./cmd/kingres-xgcheck
go test ./internal/xgcheck ./internal/xgmodel      # the self-tests (no database)
```

## T0, the model

```
kingres-xgcheck model -list                         # scenarios and mutants
kingres-xgcheck model                               # unmutated model on the library, then every mutant (crash of the origin on)
kingres-xgcheck model -mutant 12 -trace             # one mutant with its counterexample
kingres-xgcheck model -enum -max-states 200000 -workers 4   # also the systematic enumeration (see below; long)
```

The unmutated model must report 0 violations, 0 stuck states and 0 truncated explorations; every mutant must be killed (mutant 15 by the liveness counters).
A violation is a cycle in the union graph of the committed transactions (wr, ww, rw edges of every node, the counter rows included in the unmutated model) or
a transaction with a committed and an aborted branch. The model's SSI is a port of `OnConflict_CheckForSerializationFailure` and
`PreCommit_CheckForSerializationFailure` (prepared transactions and the read-only exemption, no summarisation).

The default run covers: the 18 curated scenarios of the library; 340 random scenarios for the unmutated model (20 for each of the 17 flag mixes, 2 and 3 groups, 2 to 4
transactions; a truncated exploration is retried with a ten times larger bound and is a failure if it still truncates); then each mutant (library first, random discovery
after). The enumeration (`-enum`) adds all programs of 3 transactions of 1 or 2 statements on 2 groups (88560 scenarios) and all 4-transaction programs of two statements on 2 groups without the hint (3876); `-enum-wide` adds 3 transactions of two statements on 3 groups (about 64000 scenarios; not run to the end so far, expect hours). Measured: `-enum` 92794 scenarios, 851,008,928 states, 0 violations, 0 truncated, 17 of 17 mutants killed. The bound of everything else is the state bound printed in the report.

A transaction that is doomed (a rolled back savepoint, a failed gate caught by the application) can only abort: its COMMIT fails at the pre-commit check. The design says "40001 at the next statement"; this is the stricter reading, and the unmutated model needs it to stay clean on random scenarios (the doomed transaction otherwise commits the counter rows into a cycle). The product must fail COMMIT of a doomed transaction.

**Which mutant kills rely on behaviour the mutant adds.** M11 (counter bump not a write) is killed by the atomicity rule (a one-phase commit of one branch followed by the abort of another, after a crash of the origin), not by a data cycle. M12 (second session) is killed because the mutant gives the second session its own snapshot and no gate by construction (assumption A7 of the design, refused with 0A000 unmutated). M16 (a failed gate caught in a savepoint does not doom) is killed because the mutant also notes the new group and the cross-group state when the error is caught and drops the gate (an extension that records the group before it holds the gate); "no doom" alone is sound if the gate attempt is retried. The other 14 mutants are killed by data cycles (M15 by the liveness counters).

## T3, the checker

`kingres-xgcheck run -dsn dsn1,dsn2,dsn3 ...` creates five tables (`xg_list` list-append, `xg_reg` registers, `xg_pred` predicate, `xg_pair` the issue-54 game, all distributed over 48
buckets), runs cross-group, single-group and read-only observer workers (list-append, register, bank guard, predicate scans), the issue-54 pair game, optionally
moves buckets, then reads the final state and infers the dependency graph of the history. It reports cycles by class (G0, G1c, G-single, G2-item, G2-predicate),
atomicity failures, lost writes, the pair game result and the bank-guard invariant. Indeterminate transactions are resolved from the final state.
`kingres-xgcheck selftest` checks the checker itself on an in-memory serial engine (no findings), an SI engine (G2 found, no G0/G1c) and eleven handmade histories.

`run-seed.sh SEED [flags]` makes a throwaway cluster (`cluster.sh`), runs one seed and removes the cluster. It needs the go-ahead file (the cluster start asks for it). Claim a heavy slot first.

```
XG_PG=<install with the extension> XG_WORK=<dir> XG_BIN=<binary> XG_NODES=3 XG_MODE=warn XG_EXPECT=anomalies \
  run-seed.sh 1 -duration 40s -workers 24 -cross-target 0
```

Exit code: 0 as expected; 1 anomalies where none were expected (or none found when `XG_EXPECT=anomalies`); 2 a usage or environment problem.

### Sensitivity (the checker must be able to fail)

`XG_MODE=warn XG_EXPECT=anomalies` must find cycles and the pair game must show write skew. See `notes` of the run for the figures. A checker that is
silent in `warn` is broken.

## The T6 bound run (for the main session, after the implementation is merged)

Run it on both majors (PG18 and PG19), from the merged build with the value `enforce`. Every command below is one seed through `run-seed.sh` (claim a heavy slot
first; one seed at a time per slot). `$BIN` is the binary, `$PG` the installation with the extension, `$W` the work directory. All numbers are the plan's.

**A run is only as good as its verdict.** The tool now refuses to call a run clean when it did not prove its bound. `VERDICT: clean` (exit 0) needs all of:
no cycle, finding or violated invariant; at least `-min-cross` committed cross-group and `-min-single` committed single-group transactions (they default to
`-cross-target` and `-single-target`); at most 0.1 % of the attempts indeterminate (`-max-indeterminate-share 0.001`); no prepared transaction left in doubt; the mode
`-expect-mode` (default: `-set-mode`) read from **every node** at the end; and with `-hint mixed`, each of the hinted and the unhinted path made at least 20 % of the committed cross-group transactions. **The expected mode is mandatory:** a run with neither `-set-mode` nor `-expect-mode` is INCOMPLETE (a clean verdict says nothing about a mode nobody read), and `run-seed.sh` refuses to start with `XG_EXPECT=clean` and an empty `XG_MODE`.
Otherwise the verdict is `INCOMPLETE (...)` with the reasons and the exit code is 2. A seed that exits 2 is a failed seed. Anomalies exit 1.
A run with no bound given at all is INCOMPLETE too (`-no-bound` is for development).

The common part of every enforce seed (3 nodes unless said otherwise):

```
export XG_PG=$PG XG_WORK=$W XG_BIN=$BIN XG_MODE=enforce XG_EXPECT=clean
run-seed.sh $SEED -duration 3h -cross-target 100000 -single-target 100000 \
    -workers 24 -list-keys 400 -reg-keys 200 -pred-keys 200 -pairs 40 -pair-rounds 200 -max-indeterminate-share 0.001 <the seed's flags>
```

`-duration` is only a ceiling (three hours: the run ends when both targets are reached); a seed that hits the ceiling is INCOMPLETE. The key counts keep the
lists short (a list of tens of thousands of elements makes both the database and the history check slow); the check measured its own cost, printed as
"history check took ..." in the report. Cost of the check, measured on simulated histories: about 3 s for 20,000 transactions, linear-ish when clean; a failing
run with one huge component is capped (the search for a shorter cycle stops after 300,000 queue visits per search).
The predicate anti-dependency is encoded with per-key segment trees; there is no real-time pruning (a cross-group COMMIT can return before the remote branches commit, so real time does not order visibility).

**Memory of the check** (measured on this 32 GB machine with other work running, `GOMEMLIMIT=12GiB`, `/usr/bin/time -v`, `TestPerfBigHistory` with `XG_PERF=1`): a clean synthetic history of 177,590 committed transactions (200,000 attempts) took 35 s to check and peaked at **8.2 GB resident** (heap in use 7.6 GB after the check); a failing history of 58,659 committed transactions (60,000 attempts, 48 cycles) took 3 s. `run-seed.sh` therefore exports `GOMEMLIMIT=12GiB` unless it is set; plan for 9 GB per seed on top of the cluster and run one seed per slot. Do not use `ulimit -v`: the Go runtime reserves address space and dies under a low virtual limit. A real cluster seed of the full 100,000 + 100,000 size was **not** measured here (no free heavy slot for the hours it takes); the cost of the check does not depend on where the history comes from.

Seed plan per major (50 seeds; the plan's items 1 and 2, the late path, and 5 groups for every kind of run):

| seeds | hint | groups | what it covers |
|---|---|---|---|
| 1-12 | `-hint off` | 3 | the late path only: unhinted cross-group transactions (traps 1 and 2, issue 54 as users hit it, the late check) |
| 13-18 | `-hint off` | 5 (`XG_NODES=5`) | the late path on five groups |
| 19-30 | `-hint mixed` | 3 | hinted and unhinted transactions on the same keys (the fresh and the late gate meet); the issue-54 game and the bank guard alternate by round |
| 31-36 | `-hint mixed` | 5 | the same on five groups |
| 37-44 | `-hint on` | 3 | the fresh path |
| 45-50 | `-hint on` | 5 | the fresh path on five groups |

Extras on top of those flags: bucket moves (`-move-every 5s`, T5) on seeds 8, 9, 10, 16, 17, 25, 26, 33, 34, 45 (ten seeds: late, mixed and fresh, 3 and 5 groups);
faults (after the owner allows them, with `XG_PROXY=1`) on seeds 3, 4, 5, 14, 15, 22, 23, 24, 31, 32, 40 (eleven seeds: all three hint modes, 3 and 5 groups).
Seeds 1-36 (72 %) run the late path. With `-hint mixed` the run is INCOMPLETE unless each path has at least 20 % of the cross-group commits.

Fault schedule (spread over the whole run with the repeat syntax `T*P`; `r1`, `r2` are random nodes drawn once per repetition and shared by the actions that name them,
so `start-node:r1` restarts the node that `kill-node:r1` killed and `heal:r2` heals the one `cut:r2` cut; `XG_PROXY=1` is needed for `cut`):
`-faults "origin-kill:after_first_prepare:0.002,origin-kill:after_log:0.001,origin-kill:between_commit_prepared:0.001,kill-node:r1@60s*180s,start-node:r1@100s*180s,cut:r2@130s*300s,heal:r2@145s*300s,restart-all@900s*1800s"`.
The cluster runs `synchronous_commit = on` (the product's setting; `XG_SYNC_COMMIT=off` makes a killed node lose commits that clients saw, which would
show as false lost writes). A cluster start, `single-node.sh` and every fault run refuse without the go-ahead file (`~/.kingres-bench-go`, `rig/go-ahead.sh`).

Also:

1. **Warn sensitivity**: every fifth seed also run one `XG_MODE=warn XG_EXPECT=anomalies` seed (60 s, alternating `-hint off` and `-hint mixed`): at least one
   anomaly must be found per set of five. A silent checker fails the gate.
2. **Mutant sensitivity** (plan T3 (b), T6 item 5): with a test build of the extension that has the test-only mutation switch, every mutant of T0 must be caught
   within 5 seeds (the matching cycle class appears, `XG_EXPECT=anomalies`). The tool needs nothing special for it: set the switch with `XG_EXTRA` of `cluster.sh`.
3. **T2** (hard gate on both majors): `single-node.sh SEED -duration 25m -single-target 100000` (without `-duration` the run ends after 60 s) on plain PostgreSQL 18 and 19 (no extension; `max_connections = 24`,
   `max_pred_locks_per_transaction = 10`, `max_pred_locks_per_relation = 2`, `max_pred_locks_per_page = 1`; three long-running holders keep serializable
   transactions open so that committed transactions are retained). 10 seeds each, all clean (the pair game must show no write skew either). The tool cannot tell whether summarisation
   really happened (the server does not report it): keep the server log and, for a stricter run, lower the limits further with `XG_LOW`.
4. **F3** and the other fault scripts: `faults/f3-gate-after-failover.sh` (hard gate), `f9-async-promote.sh`, `f10-indoubt-unbounded.sh`; they use the objects of
   kingres_shard 0.15 (`kingres.xg_gate`, `kingres.xg_gate_lock`, `kingres.internal_xg_epoch()`, `kingres.xg_status()`), each on a fresh cluster of
   `cluster.sh`; `XG_DRY=1` prints their steps.
5. **T0**: `kingres-xgcheck model` (unmutated model clean on the library and on the random family, 17 of 17 mutants killed), and `-enum`.
6. T1 (the extension's own tests, three runs in a row on both majors) is outside these tools.

Pass: every enforce seed `VERDICT: clean`, every warn seed finds anomalies, T2 clean on both majors, F3 passes. Keep each seed's `seed-N.report.txt` and `seed-N.history.json`
(a failing history is reproducible with `kingres-xgcheck check -history FILE`).

## Known limits

* The model abstracts the row lock of the counter row. In PostgreSQL a bump that waits on a prepared, uncommitted holder ends with `tuple concurrently updated` (XX000)
  rather than 40001, so mutants 4 and 5 are safe-but-error there. The implementation must map that error to 40001; the model cannot tell.
* The model has no summarisation of the SSI structures (T2 is the check of that on plain PostgreSQL; it cannot tell whether summarisation happened), reads and writes of a statement are atomic, and mutant 10 is read as "a dangerous structure is checked only when its pivot commits". The rw edge of a committed reader and a later writer is dropped when the writer began after the reader committed, as in `CheckTargetForConflictsIn`.
* The checker's inference of the predicate workload covers the scans and key ranges it generates only.
* `cut`/`heal` need `XG_PROXY=1` (cluster.sh then puts a cut-able proxy in front of every node and registers the nodes through the proxy ports; a cut isolates the node from clients and from the other nodes).
* The inference drops the rw edge of a predicate scan to a row whose inserter began after the scan ended (it cannot be in the snapshot, and the edge would grow the graph without bound); an indeterminate read-only transaction is treated as committed (a possible false alarm, never a hidden anomaly).
* The bank workload checks the sum read by every committed bank transaction and the final sum; the even pairs get no deposits so a skew there stays visible.
* The fault scripts were not run (fault runs are paused). Checked: `bash -n`, the dry-run print, and by hand on a live cluster without any fault the SQL they use
  (the gate lock of a prepared transaction, the NOWAIT refusal, the key-of-group query, `xg_status()`).
