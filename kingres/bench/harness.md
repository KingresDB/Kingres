<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# The benchmark and chaos harness of phase 17

This file describes the harness of phase 17 ([design](../docs/design/benchmark-chaos-phase17.md), [ADR 0056](../docs/adr/0056-benchmarks-are-published-only-from-rented-dedicated-machines-and-chaos-runs-under-a-hard-disk-budget-on-the-laptop.md)). It holds no result. A figure exists only when a person runs the harness on a rig, and a figure of the developer machine (Tier 0) is never published.

What is built so far, and what is not:

| Part | Where | State |
|---|---|---|
| Workload definitions, run descriptor, statistics, comparison, report | `control-plane/internal/bench` | built, unit-tested on synthetic inputs |
| Safety limits of a Tier 0 run, the watcher, the real sampler of `/proc` | `control-plane/internal/bench` | built, unit-tested on fixture files and fakes |
| Fault catalogue, schedule generator, live budget class, scheduler | `control-plane/internal/chaos` | built, unit-tested with fakes |
| History reader and the checker for C1 to C5 and H-mono | `control-plane/internal/chaos` | built, tested with model-generated controls |
| `kingres-bench` (the commands below that read and print) | `control-plane/cmd/kingres-bench` | built |
| Scripts of the rig, the Tier 0 budget file system and the nemeses | `rig/`, `chaos/`, `test/` | written; clean under `shellcheck` (checked by `test/scripts-test.sh`, which also compares the dry runs with a golden file); never run for real |
| The entry script of the correctness campaign of 0.4.0 (design section 22) | `campaign.sh` | built: `plan`, `preflight`, `offline`, `trial`, `selftest`, `chaos` and `finish`; the rig steps need `KINGRESD_BIN` and `KINGRES_PG18` or `KINGRES_PG19`, and exit 3 without them |
| The simulated chain, `chaos-run -dry-run` and `selftest -dry-run` | `control-plane/internal/chaos/dryrun.go`, `cmd/kingres-bench` | built and tested on any platform; starts nothing |
| The Go client driver (register workload), H-mono | `control-plane/internal/chaos/driver.go` | built |
| The other chaos workloads, their final reads, the simulated store with one mutant each | `control-plane/internal/chaos/workloads.go`, `simstore.go` | built and tested without a cluster (G2) |
| One chaos run on a `World`: the three workloads at once, the schedule, the budget watcher, the class pass / fail / inconclusive; a simulated world | `control-plane/internal/chaos/execute.go`, `simworld.go` | built and tested without a cluster (G3, G4) |
| The real forms of `chaos-run`, `selftest` and `selftest -trial`, the order of the trial, `rig/systems.sh` | `cmd/kingres-bench/real.go`, `internal/bench/trial.go`, `rig/systems.sh` | built; `worldFor` and `trialFor` are set by `wire.go` from `main` (the tests of the commands keep them unset) |
| The real `World` and `Live` on the cluster of the phase 8 harness: the monitor and selectors, the mechanism signals, `Settle`, the real store, the register dialer, the nemesis adapter (N1, N2, N4, N9 over the faults of the harness; N7 and N8 on the chaos side), `FromAvEvents`, the real trial machine, `SmokeSystems` | `control-plane/internal/chaos/avworld` | built; unit-tested on a fake feed, a fake connection and fake faults, and on golden histories; the cluster test `TestChaosOnAvWorld` has not been run yet (G1) |
| W4 (the joins in each path) | `workloads/w04-joins` | built: seven scripts, each with the EXPLAIN assertion of its path and the switch that turns it off; validated on S4 at small scale |
| The owner's go-ahead | `rig/go-ahead.sh` | built: every script that starts a system, a cluster, a load or a fault refuses (exit 2): `campaign-run.sh`, `failover.sh`, `w7-move.sh`, the steps `trial`, `selftest`, `chaos`, `single.sh`, the `up`, `add-server` and `rebalance` commands of `systems/`, the workload runners, `rig/launch.sh`, `rig/systems.sh` and the `apply` of `chaos/` (not in a dry run, and never a `heal`; `down`, `status`, `connstr`, `clean.sh` need none), all without a non-empty file at `KINGRES_BENCH_GO_FILE` (default `~/.kingres-bench-go`), which the owner makes; it guards against accidents only (any non-empty file is accepted), and `test/scripts-test.sh` fails if a starting script lacks the call |
| The scripts of the systems S1 to S5 and of the workloads other than W1, W2a and W6 | | not built |

## Building the tool

`kingres-bench` is not packaged. Build it where it is used:

```
cd kingres/control-plane
go build -o kingres-bench ./cmd/kingres-bench
```

## Commands

Exit codes: 0 success, 1 a finding (a violation, a refusal), 2 a usage error or an unreadable input, 3 a command that cannot run here: the real chaos and self-test commands need `KINGRESD_BIN` and the PostgreSQL installation of the major (`KINGRES_PG18` or `KINGRES_PG19`), and `describe`, `run`, `campaign`, `aa`, `clean` and `chaos-replay` need a rig that this build does not have.

| Command | What it does |
|---|---|
| `workloads` | Lists W1 to W13 with priority, runner, sizes and systems. |
| `budget` | Prints the itemised disk budget of a Tier 0 run and refuses it above 60 percent of 4 GiB. |
| `envcheck -root DIR` | Checks that `HOME`, `TMPDIR`, `XDG_CACHE_HOME`, `GOCACHE`, `GOTMPDIR` and `KINGRES_TEST_ROOT` are inside `DIR` and that `PSQL_HISTORY` is `/dev/null`. |
| `plan -campaign FILE` | Validates a campaign file and prints its runs in order, with the seed of each. |
| `schedule -seed N [-tier tier0\|tier1] [-hours H] [-groups G] [-nemeses N1,N9] [-triggered-percent P -move-phases a,b] [-compound-percent P]` | Writes a chaos schedule file. The seed is required. The same options give the same file. |
| `catalogue [-tier T]` | Lists the faults and what they do on the real rig and on Tier 0. |
| `check -history FILE [-clock-error-ms N] [-linearizable]` | Checks a history file and prints the result as JSON. `-linearizable` adds the per-key linearizability check of H-mono (design 13.2). Exit 1 when there is a violation. |
| `compare A.json B.json [-vary build\|pg_major\|setting\|system] [-noise F]` | Compares two run descriptors. It prints `not comparable: <component>` and no figure when the setups differ. Without `-noise` the verdict is "not qualified". |
| `report -campaign FILE -runs DIR [-publish] [-out DIR]` | Writes `summary.json` and `summary.md` from the `run.json` files below `DIR`. With `-publish` it refuses a descriptor with a missing field, a Tier 0 run and a client-bound run. |
| `gate -common pg-common.conf -instances FILE.json [-allow FILE.json] [-clients N]` | The settings gate (H4), judged offline from what the collector read. Exit 1 when a difference is not allowed with a reason. Without arguments it needs a rig. |
| `chaos-run -dry-run -seed N [-minutes M] [-scale S] [-mutant] [-history F] [-schedule F]` | Runs the whole chain (schedule generator, scheduler, open-loop clients, history, checker) against a simulated store with a fast clock; starts nothing. Prints one JSON line; exit 1 when the checker reports a violation. `-mutant` makes the store serve old values, which the checker must report. |
| `selftest -dry-run [-seed N]` | One clean and one mutant dry run; exit 0 only if the clean one has no violation and the mutant is reported. |
| `chaos-run -major 18|19 -root DIR -seed N [-minutes M] [-mutant drop_acked_append|stale_read] [-history F] [-schedule F]`, `selftest -major 18|19 -root DIR [-seed N] [-minutes M] [-mutant-minutes M]`, `selftest -trial -root DIR` | The real forms; they are started through `rig/launch.sh` (the environment is checked) and need a cluster. Exit 0 pass, 1 a finding, 2 refused or a bad call, 3 not available here (`KINGRESD_BIN` or the installation of the major is not set), 4 inconclusive (listed, not a pass). |
| `describe`, `run`, `campaign`, `aa`, `clean`, `chaos-replay` | Need a rig of Tier 1 and are not built yet. They exit with code 3. (The real forms of `chaos-run` and `selftest` above are built; without `KINGRESD_BIN` or the installation of the major they also exit with 3.) |

### The campaign file

JSON, created before the first run of a campaign. Example:

```
{
  "ID": "2027-01-first",
  "Rig": "R1",
  "Tier": "tier1",
  "Commit": "<the commit that is measured>",
  "Systems": ["S1", "S3", "S4"],
  "Cells": [{"Workload": "W1", "Size": "fits", "Variant": "90/10"}],
  "Repetitions": 5,
  "SeedBase": 1,
  "Limits": "What this campaign does not show: one rig, one client, these sizes.",
  "FirstCampaign": true
}
```

`Limits` is required (H11). `S5` is refused while `FirstCampaign` is true. A Tier 0 rig runs only the size `tier0`.

### The history file

JSON lines. A line is an operation (`rec: "op"`, with `workload`, `op`, `key`, `value`, `invoke_ns`, `complete_ns`, `type` of `ok`, `fail` or `info`, `host`, `group`) or an observation (`rec: "obs"`, with `kind`, `at_ms` and `data`). The observation kinds and their payloads are the types in `internal/chaos/check.go`. The checker reads nothing else, so a history from a rig can be checked on a laptop.

## Safety on the developer machine

Everything a Tier 0 run writes lives in one size-limited file system of at most 4 GiB (`rig/budget-fs.sh`), the watcher stops a run at 65 and 75 percent of it, no process of a run may pass 2 GiB resident, every command runs under a timeout, and the harness never signals a process it did not start and never touches `wsl.exe`. The rules and their reasons are in section 5.3 of the design. Nothing in this directory runs a benchmark or a fault by itself. A fall of the free space outside the budget stops a run only when the run's own processes wrote it (write_bytes of the driver and its descendants, less what reached the budget device), or at once when it passes 16 GiB, whoever wrote it (design 5.3 rule 2, decision P17-W1); the self-test proves it with the outside_write mutant, in which the driver writes 512 MB beside the budget root.

## The scripts

All scripts have `set -euo pipefail` and the licence header. The scripts that change the machine have `--dry-run`, which prints the commands and runs none of them.

| Script | Tier | What it does |
|---|---|---|
| `rig/budget-fs.sh` | 0 | Creates once, mounts, unmounts and reports the size-limited file system of at most 4 GiB. Refuses a larger size, an existing file (never re-created or grown), a root of `/`, and low free space on `/` and C:. |
| `rig/launch.sh` | 0 | Starts a command with an empty environment plus the paths inside the budget, a hard core limit of zero, `nice`, `ionice`, a CPU set of at most half the CPUs, `GOMAXPROCS` 2, a timeout (required) and, where systemd exists, a memory limit. Refuses a root without the marker file. |
| `rig/clean.sh` | 0 | Removes what a run left below the root. A dry run unless `--yes`; refuses a root without the marker and `/`. |
| `rig/describe.sh` | both | Prints the machine as `key=value` lines, read-only; the output is hashed into the run descriptor. |
| `rig/common.sh` | both | Sourced: `run` (dry-run aware), the guard, the dead-man timer. |
| `chaos/partition.sh`, `netem.sh`, `ballast.sh`, `clock.sh`, `power.sh` | 1 only | The nemeses N4, N5, N7, N8 and N3 on the real rig. Each calls the guard (host listed in `rig.env`, marker present, not a WSL machine; any one refusal is enough), arms a dead-man timer, and carries the marker comment `kingres-chaos`. `netem.sh` refuses `lo`; `clock.sh` refuses a step above 600 seconds. |

The Tier 0 scripts hold none of the host-wide commands (`iptables`, `nft`, `tc`, `dmsetup`, `sysrq`, `date -s`, `fallocate`); `test/scripts-test.sh` checks that, compares the dry-run output with `test/golden-dryrun.txt`, and checks the refusals. The commands of the nemesis scripts are those of design 12.4 and are to be verified on the image of the rented rig before the first chaos run.

## The workload runners

| Script | Tier | What it does |
|---|---|---|
| `workloads/common/lib.sh` | both | Sourced by the runners: the pgbench flags every run shares (failures by class, progress every 10 s, the per-transaction log, open loop with `--rate`), the script hash, the figures from pgbench's output, the percentiles from the log, and the rows-affected check of design 8.0. |
| `workloads/w01-single-key/run.sh`, `w02a-routed-tpcb/run.sh`, `w06-bulk-load/run.sh` | both | W1 (kv reads and writes, mix `--mix 90/10`), W2a (the routed tpcb-like script with the branch drawn first) and W6 (COPY in one and in N streams, multi-row INSERT, INSERT ... SELECT, with the WAL bytes per row). Each takes `--connstr` and `--out`, loads its data, runs, writes `summary.tsv` (name, value, unit) and `run.env` (command and script hash) under `--out`. `--distributed` makes the tables distributed (S3 and S4; not yet tried on a cluster, see the design's progress notes). The write runners stop a run in which a statement did not touch the rows it should (the statistics are compared with pgbench's count of transactions; surplus up to the number of clients is the transactions in flight at the end of the time). |
| `test/workloads-smoke.sh` | both | A few seconds of W1, W2a and W6 against one private instance, and the mutant check: the teller drawn independently of the branch (the first draft of W2a) must be refused by the rows-affected check. |

## The Go driver of the failover and chaos workloads (decision B2)

`internal/chaos/driver.go` holds the clients that pgbench cannot be (design 12.2): goroutines, one connection each, issuing operations on a fixed open-loop schedule per client, at most one reconnect per operation, every operation recorded at its invocation and its completion with the monotonic clock and classified `ok`, `fail` (the server said it did not happen, or nothing was sent) or `info` (a lost connection, a timeout, a server shutting down; never read as fail). It writes the history file that `check` reads and the per-second counts of M2 (attempts always beside the completions). The connection is an interface; `pgxconn.go` is the PostgreSQL one (a register table, several hosts and `target_session_attrs` in the connection string). Its register workload is H-mono and the single-key mix of W8; the checks `HM` (stale read) and, with `-linearizable`, `HL` (per-key linearizability, Wing and Gong search with Lowe's memoisation, no library) run on its history. A short smoke run against a real server: set `KINGRES_BENCH_PG_DSN` and run `go test ./internal/chaos -run TestRegisterOnARealServer`.
