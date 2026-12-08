<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Phase 8 model (P8-M): atomic visibility of distributed transactions

An exhaustive state-space checker, in Go with no third-party module, of the protocol of
[phase8-atomic-visibility.md](../../docs/design/phase8-atomic-visibility.md) (revision c1e50090ef, which takes the findings below).
Java and TLC are not installed on the build machine, so this is the "checker written in Go" option of the
plan. It explores **every** interleaving of the bounded scenarios below, breadth first (so a counterexample
is a shortest one), and prints a counterexample as a trace.

```
go run . -scenario core                 # the protocol on one scenario
go run . -scenario core -mutant 7,4     # mutants (several at once with a comma)
go run . -scenario core -literal-xip -xmax-blind -trace    # the design as written, with a trace
go run . -all                           # every scenario, every mutant, the combinations
go test ./...                           # the quick part (about 10 s)
```

## What is modelled

- **Writers.** A distributed transaction `D` (participants, an origin among them) starts and the origin
  sends the first `PREPARE` (every participant has an xid); each non-origin participant prepares at any
  time and inserts its member row if recording is on; the origin decides (inserts its row, commits
  locally) only if its prepare phase is not longer than `dtx_window` (`enforce`), else it rolls back;
  `COMMIT PREPARED` reaches each participant at any time and in any order. Statuses per participant:
  none, running, prepared, committed, aborted. A rollback is allowed only when forced (window overrun, a
  participant lost its running part, a clock jump).
- **Readers.** Rounds of **parallel acquisition**: round start (first send), per group a snapshot and later
  a report (their instants are free), the last answer, then validation: the evidence checks (`ready`,
  `young`, `recording`, clock anomaly, and readiness of the groups **outside** the statement), the span
  against `slop`, seeds, pending, unresolved lookups, and **retake of all groups after any wait** (C1); at
  most three rounds. The statement **runs** when a round validates; the safety property is checked then.
- **Reports.** Candidates from rows visible **under the snapshot** with the current boot and age in the
  window (with the `last_prepare_mono` shortcut); pending (a) from prepared transactions, (b) from rows
  found with the latest snapshot; `ready` read under the snapshot and at the call; `young`;
  `clock_anomaly`.
- **Failover and restart** (boot id, `young`, a changed node id, running parts lost, promotion marks the
  group not ready), **recording gaps** (record off and on again, readiness back after `Wt` and when no
  transaction prepared before the gap is in doubt), **retention** with confirmation of all participants,
  the **row cap**, **clock jumps** (a suspend that `CLOCK_MONOTONIC` does not count), the **switch to
  `enforce`** (settings per group, the window rule evaluated at the decision, the task's guard), and level
  3 (only as a mutant: the design dropped it).
- **Safety property.** When the reader runs, for every `D` and every pair of participants of `D` in the
  statement's groups, `D` is visible at both snapshots or at neither. A lookup miss is read as "invisible"
  only where the group reported `ready`; the property shows when that is wrong.
- **Time.** An integer tick; every stored instant is kept as an age that saturates (and is dropped once
  no rule can tell it from "long ago"), so the state space is finite and independent of absolute time.
  Events of one tick happen in any order. One tick is the unit: `dtx_window = 1`, `slop = 1`, so `Wt = 4`,
  the seed age `Wt/2 = 2`, `young` = 5, retention 8. The protocol compares durations of one node only.

## Bounds and states

| Scenario | Groups | Transactions | Faults | Reader groups | States (R) |
|---|---|---|---|---|---|
| `core` | 2 | 1 | none | both | 39 316 |
| `c1` (C1; m8, m12, m14) | 2 | 2 | none | both | 11 561 402 |
| `ng3` | 3 | 1 (any participants, any origin) | none | g0, g1 (g2 outside) | 515 490 |
| `failover` | 2 | 1 | one failover or restart of any group | both | 3 027 960 |
| `recgap` | 2 | 1 | one recording gap | both | 2 242 008 |
| `retention` | 2 | 1 | none; retention 8 ticks | both | 61 310 |
| `freeze` | 2 | 1 | one clock jump of 3 ticks (origin or reader) | both | 707 030 |
| `quiesce` | 2 | 1 | one failover, reader after everything ended | both | 276 728 |
| `anomaly` | 2 | 1 | one clock jump of a group, reader after | both | 57 582 |
| `cap` | 2 | 1 | one row removed by the cap | both | 994 930 |
| `promo` | 2 | 1 (origin g0) | one failover and one gap of g0 | both | 11 956 796 |
| `switch` | 3 | 1 (all groups, origin g2) | g2 starts in count mode | g0, g1 | 2 815 615 |
| `switch2` | 2 | 1 | both groups start in count mode | both | 8 505 172 |
| `l3` | 2 | 1 | none; local snapshot at statement start (variant L) | both | 23 584 |

R is the variant with the repairs below. L (`-literal-xip`) uses the pending rule as the design text says
it. Every scenario ends without a violation and without truncation in both variants. **Not covered:** more
than three groups, more than two transactions, more than one fault per run, real recovery times, the
`dtx_incident` exception (a failover that loses a whole transaction part is outside the model, as in the
design), and the choice of tick: a proof for other values of `dtx_window` and `slop` is by the argument of
4.6, the model checks one set of values.

## Results for the protocol

No violation in any scenario, in R and in L. The statement can run in the scenarios that check it
(`quiesce`, `anomaly`: after a failover or a clock jump the reader gets a run).

## Mutants m1 to m30

"Caught" is a counterexample trace of a fractured read (m24: the statement can no longer run, because the
anomaly never recovers).

| Mutant | Scenario | R | L |
|---|---|---|---|
| m1 one direction of the pair | core | caught | caught |
| m2 `Wt/2 < dtx_window + slop` | core | caught | caught |
| m3 no pending rule | core | caught | caught |
| m4 pending from `pg_prepared_xacts` only | core | caught | caught |
| m5 origin does not enforce `dtx_window` | core | caught | caught |
| m6 span not checked | core | caught | caught |
| m7 report reads fresh visibility | core | masked, caught with m4 | caught |
| m8 retake only violators, no re-validation | c1 | caught | caught |
| m9 origin writes no row | core | caught | caught |
| m10 no recording checks | recgap | caught | caught |
| m11 rows of a previous boot mixed | quiesce | masked, caught with m15 | masked, caught with m15 |
| m12 stale `last_prepare_mono` (set once, not refreshed) | c1 | caught | caught |
| m13 unresolved lookups skipped | core | caught | caught |
| m14 retake keeping other groups' snapshots (C1) | c1 | caught | caught |
| m15 failover in the prepare window, rows of the earlier boot excluded (H1) | failover | caught | caught |
| m16 node ids in `parts` (H2) | failover | masked, caught with m26 | masked, caught with m26 |
| m17 recording gap, only the current setting checked (H3) | recgap | caught | caught |
| m18 level 3 snapshot older than the statement (H4) | l3 | caught (scenario runs L) | caught |
| m19 retention while in doubt elsewhere (M1) | retention | caught | caught |
| m20 `CLOCK_MONOTONIC` across a suspend (M6) | freeze | caught | caught |
| m21 origin does not update `last_prepare_mono` (M7) | core | caught | caught |
| m22 readiness per group only (N1) | switch | caught | caught |
| m23 window rule judged at the first prepare, no guard on the switch (N2) | switch | caught | caught |
| m24 sticky clock anomaly (N3) | anomaly | caught (the statement never runs) | caught |
| m25 row cap without making the cluster not ready (N4) | cap | caught | caught |
| m26 promotion does not mark the group not ready (N5) | promo | caught | caught |
| m27 retention deletes while an open snapshot has the transaction in progress (F1) | retention | caught | caught |
| m28 a group counted ready for exactly `slop` or less (F2) | recgap | caught | caught |
| m29 `ready` only under the snapshot, cap removes before marking not ready (F3) | cap | caught | caught |
| m30 pending taken from `xip`, xid at or above `xmax` (F4) | core | caught | caught |

**Masked** means the protocol has two rules that both stop the fracture and the mutant breaks only one:
m7 is hidden in R by the invisibility rule of F4 (a transaction that committed between snapshot and report
is pending anyway); m11 only excludes rows or adds false violations once `young` covers the window; m16 is
hidden by readiness after a promotion. Each is caught together with the removal of the other rule (the rows
`m7+m4`, `m11+m15`, `m16+m26` of `-all`), so the mutant is a real hazard once the second rule fails. m26
is caught with the caveat that a standby cannot hold the transaction's data and not its `av_state` (they
share the WAL): the rule is defence in depth. m18 needs the pending rule of L to be a hazard; R finds the
transaction by invisibility.

## Findings of the model about the design as written

Each fails in the model with the design's text and passes with the repair (flags make the model behave as
the text says; `go test` runs them).

| # | Finding | Flag | Scenario | Repair |
|---|---|---|---|---|
| F1 | Retention deletes the member row (old, complete, confirmed) while a reader's snapshot still has the transaction in progress; the report's lookup by xid then misses it and the pending entry is lost | `-no-horizon` | retention | delete only rows whose xid is below every open snapshot's xmin |
| F2 | `ready` is set again by `kingresd` while a round that began before is running: one snapshot before the flip, one after, and a transaction that decided during the gap without a row | `-no-ready-age` | recgap | a group counts as ready only when it has been ready for **more than** `slop` at the snapshot (`ready_since` in the report) |
| F3 | The row cap removes a row after a snapshot was taken; `ready` read under the snapshot is still true | `-no-live-ready` | cap | the report reads `ready` also at the call; the cap sets not-ready before it removes |
| F4 | The pending rule takes transactions from `xip`; a prepared transaction whose xid is at or above the snapshot's `xmax` is invisible and **not in xip** (the spike shows it on PG18 and PG19) | `-literal-xip -xmax-blind` | core | pending = every prepared transaction invisible in the snapshot (`pg_visible_in_snapshot`) and every row visible with the latest snapshot and invisible in this one |
| F5 | The design does not say where `parts` of a prepared, not yet committed, transaction comes from: its member row is invisible to every other session and the gid has no participants. The model assumes the node knows them | (open question) | | put the participants in the gid, or read the row with a dirty snapshot in C |

F2 needs "more than", not "at least": two events of one tick happen in any order, so a rule that is true
at an age of exactly `slop` leaves a round that began in the same tick as the flip.

## Text and model agree (design revision c1e50090ef)

The repaired protocol (variant R) is the text of the design: pending by invisibility (1.2, 4.2), retention
below the oldest open snapshot, `ready_age` strictly more than `slop`, `ready` under the snapshot and at the
call, the hook with pop and push, the participants in the gid. The model's retention rule is slightly
stricter than the text (it blocks deletion while an open reader snapshot has the transaction invisible, the
text says xid below the oldest xmin), and it takes the participants of a prepared transaction as known (the
gid component of F5; `av_max_parts` has no effect in the model). Mutants m27 to m30 are the findings F1 to
F4 as mutants of the repaired text. `go run . -all`: 14 scenarios without violation in R and in L; 30
mutants, 27 caught alone in R and 28 in L (R: m7, m11, m16 masked; L: m11, m16 masked), the masked ones
caught in their combinations.

## Retention exactly as the text says (variant `-text-horizon`)

The text deletes a row when its xid is below the oldest xmin of the open snapshots **of its node**
(`GetOldestNonRemovableTransactionId`) and all participants confirm no prepared transaction. The model
with that rule **fails** on `retention` (shortest trace, 19 steps): D decides at g0 and its row at g0
ages; a reader takes its snapshot at g1 while D is prepared there; `COMMIT PREPARED` reaches g1; the row
at g0 is deleted (no snapshot at g0 holds it, g1 has committed); the reader's snapshot at g0 now sees D
without its row, and the pending entry of g1 finds a miss at g0, which is read as "invisible". `failover`,
`cap` and `c1` pass with the text's rule (they do not reach this case). Repair: the horizon must hold across
the participants (delete only when D's xid is below the oldest xmin of the open snapshots at **every**
participant group, which is the stricter rule of the model), or keep the row for longer than the longest
statement after the last participant committed.
