<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Measurement scripts


The scripts of the measurements of phase 20 (Warm-up, design section 24). Phase 17 extends this folder.

To compare KingresDB with PostgreSQL and PostgreSQL with Patroni on your own hardware, start at [comparison-119/README.md](comparison-119/README.md); the project has published no figures of that comparison.

Phase 17 adds `rig/`, `chaos/`, `workloads/` (W1, W2a and W6 so far) and `test/`; they are described in [harness.md](harness.md). The workload runners take a connection string and an output directory and need only `psql` and `pgbench`.

## `single.sh`

One PostgreSQL instance, no cluster. It runs the experiments that need nothing more:

| Experiment | What it measures |
|---|---|
| E1 | Point reads (4 clients, 10 s) and a full scan of tables of 0.25x, 0.5x and 1x of the pool, with the buffers cold and warm: tps, p50, p95, p99 |
| E2 | The read rate of `pg_prewarm` in `buffer` mode over a table of 0.8x of the pool, in chunks of 128, 1024 and 8192 blocks: MiB/s and the p50, p95, p99 of a chunk |
| E4 | The time of a grouped read of `pg_buffercache` at the sizes of `E4_POOLS_MB` |
| E8 | The dump (time, blocks, bytes) and the load (time from the start command to the log line of the library) of the automatic prewarm at the sizes of `E8_POOLS_MB` |

```
single.sh <pg install dir> <port> <work dir> [e1 e2 e4 e8]
```

Every figure is one tab-separated line. The first lines (`context`) record the load average, the number of processes of other work, the memory and the kernel, and the last line records the load average again: read a figure only together with them. The script cannot empty the page cache of the operating system (that needs root); it advises the kernel with `dd iflag=nocache`. "Cold" therefore means cold for the buffers of PostgreSQL, and the numbers are an upper bound of what a read from a real disk gives. They compare cold with warm and the sizes with each other; they do not set the defaults.

Not in this script (they need a cluster, a write load with standbys, a throttled device or the throttle of `kingresd`): E3, E5, E6, E7, E10, E11, E12. The figures that fix the defaults of the settings, and the decision M-d of the profile ratios, are made on dedicated hardware.
