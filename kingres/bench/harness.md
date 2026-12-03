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
| Scripts of the rig, the Tier 0 budget file system and the nemeses | `rig/`, `chaos/` | written, checked with `bash -n` and `shellcheck` only; never run |
| The driver that runs loads, the monitors and the real nemeses | | not built |
| The scripts of the workloads and of the systems S1 to S5 | | not built |

## Building the tool

`kingres-bench` is not packaged. Build it where it is used:

```
cd kingres/control-plane
go build -o kingres-bench ./cmd/kingres-bench
```

## Commands

Exit codes: 0 success, 1 a finding (a violation, a refusal), 2 a usage error or an unreadable input, 3 a command that needs a rig and is not in this build.

| Command | What it does |
|---|---|
| `workloads` | Lists W1 to W13 with priority, runner, sizes and systems. |
| `budget` | Prints the itemised disk budget of a Tier 0 run and refuses it above 60 percent of 4 GiB. |
| `envcheck -root DIR` | Checks that `HOME`, `TMPDIR`, `XDG_CACHE_HOME`, `GOCACHE`, `GOTMPDIR` and `KINGRES_TEST_ROOT` are inside `DIR` and that `PSQL_HISTORY` is `/dev/null`. |
| `plan -campaign FILE` | Validates a campaign file and prints its runs in order, with the seed of each. |
| `schedule -seed N [-tier tier0\|tier1] [-hours H] [-groups G] [-nemeses N1,N9] [-triggered-percent P -move-phases a,b] [-compound-percent P]` | Writes a chaos schedule file. The seed is required. The same options give the same file. |
| `catalogue [-tier T]` | Lists the faults and what they do on the real rig and on Tier 0. |
| `check -history FILE [-clock-error-ms N]` | Checks a history file and prints the result as JSON. Exit 1 when there is a violation. |
| `compare A.json B.json [-vary build\|pg_major\|setting\|system] [-noise F]` | Compares two run descriptors. It prints `not comparable: <component>` and no figure when the setups differ. Without `-noise` the verdict is "not qualified". |
| `report -campaign FILE -runs DIR [-publish] [-out DIR]` | Writes `summary.json` and `summary.md` from the `run.json` files below `DIR`. With `-publish` it refuses a descriptor with a missing field, a Tier 0 run and a client-bound run. |
| `describe`, `gate`, `run`, `campaign`, `aa`, `selftest`, `clean`, `chaos-run`, `chaos-replay` | Need a rig. They exit with code 3. |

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

Everything a Tier 0 run writes lives in one size-limited file system of at most 4 GiB (`rig/budget-fs.sh`), the watcher stops a run at 65 and 75 percent of it, no process of a run may pass 2 GiB resident, every command runs under a timeout, and the harness never signals a process it did not start and never touches `wsl.exe`. The rules and their reasons are in section 5.3 of the design. Nothing in this directory runs a benchmark or a fault by itself.
