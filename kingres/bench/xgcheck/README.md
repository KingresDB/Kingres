<!--
SPDX-License-Identifier: AGPL-3.0-only
Copyright (c) 2026, RooyeKhat Media Co
-->

# xgcheck: the independent checkers for SERIALIZABLE across shard groups (issue 99)

These tools test the design `kingres/docs/design/serializable-across-groups-issue99.md` (ADR 0085) from the design and the test plan
`serializable-across-groups-issue99-tests.md` only. They know nothing of the implementation. They run against any build that exposes the SQL surface of
section 9 of the design: the value `enforce` of `kingres_shard.serializable_across_groups`, the hint `SET LOCAL kingres_shard.cross_group = on`, and the error codes.

| Test | What | Where |
|---|---|---|
| T0 | exhaustive model of the mechanism with the 17 mutants | `kingres/control-plane/internal/xgmodel`, `kingres-xgcheck model` |
| T3 | randomized anomaly checker (Elle/Jepsen style) on a real cluster | `kingres/control-plane/internal/xgcheck`, `kingres-xgcheck run` |
| T4 | fault tooling (code only; the fault runs are paused until the owner allows them) | `faults.sh`, `faults/*.sh`, `kingres-xgcheck proxy` |
| T6 | the bound run against `enforce` (an owner or main-session step, after the implementation is merged) | this file, "The T6 bound run" |

T1 (the extension's own tests), T2 (single-node SSI summarisation checks) and T5 (the move run, but see `-move-every`) are not part of this tool set; T2 is not implemented here.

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
kingres-xgcheck model -enum -max-states 200000 -workers 4   # also the systematic enumeration (88578 programs; long)
```

The unmutated model must report 0 violations, 0 stuck states and 0 truncated explorations; every mutant must be killed (mutant 15 by the liveness counters).
A violation is a cycle in the union graph of the committed transactions (wr, ww, rw edges of every node, the counter rows included in the unmutated model) or
a transaction with a committed and an aborted branch. The model's SSI is a port of `OnConflict_CheckForSerializationFailure` and
`PreCommit_CheckForSerializationFailure` (prepared transactions and the read-only exemption, no summarisation).

## T3, the checker

`kingres-xgcheck run -dsn dsn1,dsn2,dsn3 ...` creates five tables (`xg_list` list-append, `xg_reg` registers, `xg_pred` predicate, `xg_pair` the issue-54 game, all distributed over 48
buckets), runs cross-group, single-group and read-only observer workers (list-append, register, bank guard, predicate scans), the issue-54 pair game, optionally
moves buckets, then reads the final state and infers the dependency graph of the history. It reports cycles by class (G0, G1c, G-single, G2-item, G2-predicate),
atomicity failures, lost writes, the pair game result and the bank-guard invariant. Indeterminate transactions are resolved from the final state.
`kingres-xgcheck selftest` checks the checker itself on an in-memory serial engine (no findings), an SI engine (G2 found, no G0/G1c) and eleven handmade histories.

`run-seed.sh SEED [flags]` makes a throwaway cluster (`cluster.sh`), runs one seed and removes the cluster. Claim a heavy slot first.

```
XG_PG=<install with the extension> XG_WORK=<dir> XG_BIN=<binary> XG_NODES=3 XG_MODE=warn XG_EXPECT=anomalies \
  run-seed.sh 1 -duration 40s -workers 24 -cross-target 0
```

Exit code: 0 as expected; 1 anomalies where none were expected (or none found when `XG_EXPECT=anomalies`); 2 a usage or environment problem.

### Sensitivity (the checker must be able to fail)

`XG_MODE=warn XG_EXPECT=anomalies` must find cycles and the pair game must show write skew. See `notes` of the run for the figures. A checker that is
silent in `warn` is broken.

## The T6 bound run (for the main session, after the implementation is merged)

Per the plan, T6 item 1/2: against the merged build with the value `enforce` (the hint on for the half of the runs that test the fresh path), on PG18 and on PG19:

1. 50 seeds. Each seed: `run-seed.sh SEED -set-mode enforce -hint auto ...` with `-cross-target 100000 -single-target 100000` (at least 100000 committed
   cross-group and 100000 single-group transactions), `XG_MODE=enforce`, `XG_EXPECT=clean`. Use 3 nodes for most seeds and `XG_NODES=5` for at least 10.
2. At least 10 seeds with `-move-every 5s` (bucket moves during the run).
3. At least 10 seeds with a fault mix, after the owner allows fault runs: `-faults "origin-kill:after_first_prepare:0.01,origin-kill:after_log:0.005,kill-node:2@20s,restart-all@40s"`
   (`kingres-xgcheck faults-plan` prints the grammar and the catalogue F1 to F10). Fault runs refuse without the go-ahead file (`~/.kingres-bench-go`).
4. One `warn` seed per 5 seeds with `XG_MODE=warn XG_EXPECT=anomalies` (the sensitivity run), so a silent checker is noticed.
5. The scripts `faults/f3-gate-after-failover.sh` (hard gate F3), `f9-async-promote.sh`, `f10-indoubt-unbounded.sh`; they guess some object names (the counter
   table, `create_distributed_table` arguments, `xg_status()`) and must be adapted to the built surface; `XG_DRY=1` prints their steps.
6. T0: `kingres-xgcheck model` (17 of 17 killed, unmutated clean) and `-enum`.
7. T2 (a single-node SSI check on plain PostgreSQL with low `max_pred_locks_per_transaction` and `max_pred_locks_per_relation`, to exercise summarisation) is not
   implemented in these tools.

Pass: every `enforce` seed reports `CLEAN` (no cycle, no atomicity failure, pair game with no write skew, bank guard with no negative sum); every `warn` seed reports anomalies.
Keep each seed's `seed-N.report.txt` and `seed-N.history.json` (a failing history is reproducible with `kingres-xgcheck check -history FILE`).

## Known limits

* The model abstracts the row lock of the counter row. In PostgreSQL a bump that waits on a prepared, uncommitted holder ends with `tuple concurrently updated` (XX000)
  rather than 40001, so mutants 4 and 5 are safe-but-error there. The implementation must map that error to 40001; the model cannot tell.
* The model has no summarisation of the SSI structures (T2's job), reads and writes of a statement are atomic, and mutant 10 is read as "a dangerous structure is checked only when its pivot commits".
* The checker's inference of the predicate workload covers the scans and key ranges it generates only.
* `cut`/`heal` need a proxy per node that the cluster is registered through (`kingres-xgcheck proxy -listen A -target B -ctl FILE`); `cluster.sh` does not set that up.
* The fault scripts were not run (fault runs are paused); only `bash -n` and the dry-run print were checked.
